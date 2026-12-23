package internal

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
)

// targetsN returns n validator targets with ids 1..n.
func targetsN(n int) []WebhookTarget {
	ts := make([]WebhookTarget, n)
	for i := range ts {
		ts[i] = WebhookTarget{ID: i + 1, Kind: WebhookKindValidator, Type: "discord"}
	}
	return ts
}

// Sends run in parallel, never above the process-wide limit, and each error
// comes back at its target's index.
func TestFanOut_BoundedConcurrencyAndOrder(t *testing.T) {
	var running, peak atomic.Int32
	targets := targetsN(3 * maxConcurrentWebhookSends)
	errs := FanOut(nil, "test", targets, func(wh WebhookTarget) error {
		n := running.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		running.Add(-1)
		if wh.ID%2 == 0 {
			return fmt.Errorf("even %d", wh.ID)
		}
		return nil
	})
	require.Len(t, errs, len(targets))
	for i, err := range errs {
		if targets[i].ID%2 == 0 {
			assert.EqualError(t, err, fmt.Sprintf("even %d", targets[i].ID))
		} else {
			assert.NoError(t, err)
		}
	}
	assert.LessOrEqual(t, peak.Load(), int32(maxConcurrentWebhookSends))
	assert.Greater(t, peak.Load(), int32(1), "sends run in parallel")
}

// Twenty targets of which five hang: the fan-out still ends near the
// slowest send, not after five times its duration.
func TestFanOut_SlowTargetsDoNotSerialise(t *testing.T) {
	targets := targetsN(20)
	start := time.Now()
	FanOut(nil, "test", targets, func(wh WebhookTarget) error {
		if wh.ID <= 5 {
			time.Sleep(300 * time.Millisecond)
		}
		return nil
	})
	assert.Less(t, time.Since(start), 900*time.Millisecond)
}

// Past the deadline the targets still waiting are not sent: they get
// errFanOutDeadline, are counted and logged once. The started sends end.
func TestFanOut_DeadlineSkipsTheRest(t *testing.T) {
	origSlots, origDeadline := webhookSendSlots, fanOutDeadline
	webhookSendSlots = make(chan struct{}, 2)
	fanOutDeadline = 100 * time.Millisecond
	t.Cleanup(func() { webhookSendSlots, fanOutDeadline = origSlots, origDeadline })
	before := testutil.ToFloat64(WebhookSendsUnsent.WithLabelValues(string(WebhookKindValidator)))
	logs := captureLog(t)

	var sent atomic.Int32
	targets := targetsN(10)
	errs := FanOut(nil, "test fan-out", targets, func(WebhookTarget) error {
		time.Sleep(80 * time.Millisecond)
		sent.Add(1)
		return nil
	})

	var skipped int
	for _, err := range errs {
		if IsFanOutDeadline(err) {
			skipped++
		} else {
			assert.NoError(t, err)
		}
	}
	assert.Equal(t, 10, skipped+int(sent.Load()), "every target is either sent or skipped")
	assert.GreaterOrEqual(t, skipped, 4)
	assert.Equal(t, float64(skipped), testutil.ToFloat64(WebhookSendsUnsent.WithLabelValues(string(WebhookKindValidator)))-before)
	assert.Equal(t, 1, strings.Count(logs.String(), "fan-out deadline"), logs.String())
	assert.Contains(t, logs.String(), fmt.Sprintf("%d of 10 webhooks not sent", skipped))
}

func TestClassifyWebhookFailure(t *testing.T) {
	status := func(code int) error {
		return fmt.Errorf("wrapped: %w", &webhookStatusError{service: "discord", status: code})
	}
	urlErr := func(err error) error { return &url.Error{Op: "Post", URL: "https://h/x", Err: err} }
	cases := map[string]struct {
		err        error
		wantStatus int // 0: none
		permanent  bool
	}{
		"401":                {status(401), 401, true},
		"403":                {status(403), 403, true},
		"404 unknown hook":   {status(404), 404, true},
		"410":                {status(410), 410, true},
		"400":                {status(400), 400, false},
		"429":                {status(429), 429, false},
		"500":                {status(500), 500, false},
		"503":                {status(503), 503, false},
		"guard refusal":      {urlErr(fmt.Errorf("refusing: %w", errRefusedAddress)), 0, true},
		"nxdomain":           {urlErr(&net.DNSError{Err: "no such host", Name: "h", IsNotFound: true}), 0, true},
		"dns timeout":        {urlErr(&net.DNSError{Err: "i/o timeout", Name: "h", IsTimeout: true}), 0, false},
		"connection refused": {urlErr(&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}), 0, false},
		"deadline":           {urlErr(context.DeadlineExceeded), 0, false},
	}
	for name, c := range cases {
		st, perm := classifyWebhookFailure(c.err)
		assert.Equal(t, c.permanent, perm, name)
		if c.wantStatus == 0 {
			assert.Nil(t, st, name)
		} else if assert.NotNil(t, st, name) {
			assert.Equal(t, c.wantStatus, *st, name)
		}
	}
}

// The status error keeps the text the senders returned before it existed.
func TestWebhookStatusError_Text(t *testing.T) {
	assert.EqualError(t, &webhookStatusError{service: "slack", status: 500}, "slack webhook HTTP status: 500")
}

// validatorState reloads the delivery state of validator webhook id.
func validatorState(t *testing.T, db *gorm.DB, id int) database.WebhookDeliveryState {
	t.Helper()
	var wh database.WebhookValidator
	require.NoError(t, db.First(&wh, id).Error)
	return wh.WebhookDeliveryState
}

// A webhook that answers 404 (deleted on Discord) is disabled after three
// fan-outs and skipped from then on; one that answers 500 never is.
func TestFanOut_DisablesOnlyPermanentFailures(t *testing.T) {
	db := testoutils.NewTestDB(t)
	srv, hits := statusServer(t, func(path string) int {
		if strings.HasPrefix(path, "/gone") {
			return http.StatusNotFound
		}
		return http.StatusInternalServerError
	})
	chain := "chainA"
	gone := database.WebhookValidator{UserID: "u", URL: srv.URL + "/gone", Type: "discord", ChainID: &chain}
	down := database.WebhookValidator{UserID: "u", URL: srv.URL + "/down", Type: "slack", ChainID: &chain}
	require.NoError(t, db.Create(&gone).Error)
	require.NoError(t, db.Create(&down).Error)
	before := testutil.ToFloat64(WebhooksAutoDisabled.WithLabelValues(string(WebhookKindValidator)))
	logs := captureLog(t)

	for i := 0; i < 5; i++ {
		require.NoError(t, SendResolveValidator(chain, "g1addr", "val", 10, db))
	}

	assert.Equal(t, webhookDisableThreshold, hits("/gone"), "skipped once disabled")
	assert.Equal(t, 5, hits("/down"), "a 5xx never disables")
	st := validatorState(t, db, gone.ID)
	assert.NotNil(t, st.DisabledAt)
	assert.Equal(t, webhookDisableThreshold, st.ConsecutiveFailures)
	require.NotNil(t, st.LastStatus)
	assert.Equal(t, http.StatusNotFound, *st.LastStatus)
	assert.NotNil(t, st.LastFailureAt)
	st = validatorState(t, db, down.ID)
	assert.Nil(t, st.DisabledAt)
	assert.Equal(t, 0, st.ConsecutiveFailures)
	require.NotNil(t, st.LastStatus)
	assert.Equal(t, http.StatusInternalServerError, *st.LastStatus)
	assert.Equal(t, 1.0, testutil.ToFloat64(WebhooksAutoDisabled.WithLabelValues(string(WebhookKindValidator)))-before)
	assert.Contains(t, logs.String(), fmt.Sprintf("validator webhook %d disabled after 3 permanent failures", gone.ID))
	assert.NotContains(t, logs.String(), srv.URL+"/gone", "the disable log line has no URL")
}

// A success between permanent failures starts the count again.
func TestFanOut_SuccessResetsFailures(t *testing.T) {
	db := testoutils.NewTestDB(t)
	var code atomic.Int32
	code.Store(http.StatusNotFound)
	srv, _ := statusServer(t, func(string) int { return int(code.Load()) })
	chain := "chainA"
	wh := database.WebhookGovDAO{UserID: "u", URL: srv.URL + "/api/webhooks/1/" + secretToken, Type: "discord", ChainID: &chain}
	require.NoError(t, db.Create(&wh).Error)
	state := func() database.WebhookDeliveryState {
		var got database.WebhookGovDAO
		require.NoError(t, db.First(&got, wh.ID).Error)
		return got.WebhookDeliveryState
	}

	for i := 0; i < webhookDisableThreshold-1; i++ {
		require.NoError(t, SendInfoGovdao(chain, "n", db))
	}
	assert.Equal(t, webhookDisableThreshold-1, state().ConsecutiveFailures)
	code.Store(http.StatusNoContent)
	require.NoError(t, SendInfoGovdao(chain, "n", db))
	st := state()
	assert.Equal(t, 0, st.ConsecutiveFailures)
	assert.NotNil(t, st.LastStatus, "the last failure stays on record")
	code.Store(http.StatusNotFound)
	require.NoError(t, SendInfoGovdao(chain, "n", db))
	st = state()
	assert.Equal(t, 1, st.ConsecutiveFailures)
	assert.Nil(t, st.DisabledAt)
}

// Every fan-out query skips disabled rows.
func TestFanOuts_SkipDisabledWebhooks(t *testing.T) {
	db := testoutils.NewTestDB(t)
	srv, hits := statusServer(t, func(string) int { return http.StatusOK })
	chain := "chainA"
	now := time.Now()
	disabled := database.WebhookDeliveryState{DisabledAt: &now}
	require.NoError(t, db.Create(&database.WebhookValidator{UserID: "u", URL: srv.URL + "/on", Type: "slack", ChainID: &chain}).Error)
	require.NoError(t, db.Create(&database.WebhookValidator{UserID: "u", URL: srv.URL + "/off", Type: "slack", ChainID: &chain, WebhookDeliveryState: disabled}).Error)
	require.NoError(t, db.Create(&database.WebhookGovDAO{UserID: "u", URL: srv.URL + "/on", Type: "slack", ChainID: &chain}).Error)
	require.NoError(t, db.Create(&database.WebhookGovDAO{UserID: "u", URL: srv.URL + "/off", Type: "slack", ChainID: &chain, WebhookDeliveryState: disabled}).Error)

	data := AlertData{ChainID: chain, Level: AlertWarning, Title: "t"}
	require.NoError(t, SendAllValidatorAlerts(chain, 5, "d", "WARNING", "g1a", "m", 1, 5, db))
	require.NoError(t, SendResolveValidator(chain, "g1a", "m", 6, db))
	require.NoError(t, SendLatencyValidator(chain, "g1a", data, db))
	require.NoError(t, SendInfoValidator(chain, data, db))
	require.NoError(t, SendChainAlertWithMentions(chain, data, db))
	require.NoError(t, SendUserReportAlert("u", chain, "r", db))
	require.NoError(t, SendInfoGovdao(chain, "n", db))
	require.NoError(t, MultiSendReportGovdao(chain, 1, "t", "u", "x", db))

	assert.Equal(t, 8, hits("/on"))
	assert.Equal(t, 0, hits("/off"))
}

// A new proposal of one chain goes only to the GovDAO webhooks of that
// chain and to those with no chain, not to every GovDAO webhook.
func TestMultiSendReportGovdao_FiltersByChain(t *testing.T) {
	db := testoutils.NewTestDB(t)
	srv, hits := statusServer(t, func(string) int { return http.StatusOK })
	a, b := "chainA", "chainB"
	for _, wh := range []database.WebhookGovDAO{
		{UserID: "u", URL: srv.URL + "/a", Type: "slack", ChainID: &a},
		{UserID: "u", URL: srv.URL + "/b", Type: "slack", ChainID: &b},
		{UserID: "u", URL: srv.URL + "/all", Type: "slack"},
	} {
		require.NoError(t, db.Create(&wh).Error)
	}

	require.NoError(t, MultiSendReportGovdao(a, 7, "t", "u", "x", db))

	assert.Equal(t, 1, hits("/a"))
	assert.Equal(t, 0, hits("/b"))
	assert.Equal(t, 1, hits("/all"))
}
