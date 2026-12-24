package internal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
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

// discordGone and slackGone are the bodies of a deleted webhook's answer.
const (
	discordGone = `{"message": "Unknown Webhook", "code": 10015}`
	slackGone   = "no_service"
)

// answer builds service's failed answer with status and body.
func answer(service string, status int, body string) error {
	resp := &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
	return fmt.Errorf("wrapped: %w", newWebhookStatusError(service, resp))
}

func TestClassifyWebhookFailure(t *testing.T) {
	urlErr := func(err error) error { return &url.Error{Op: "Post", URL: "https://h/x", Err: err} }
	cases := map[string]struct {
		err        error
		wantStatus int // 0: none
		permanent  bool
	}{
		"discord unknown webhook":  {answer("discord", 404, discordGone), 404, true},
		"discord invalid token":    {answer("discord", 401, `{"message": "Invalid Webhook Token", "code": 50027}`), 401, true},
		"discord bare 404":         {answer("discord", 404, "<html>not found</html>"), 404, false},
		"discord 404 other code":   {answer("discord", 404, `{"code": 10003}`), 404, false},
		"discord 10015 wrong code": {answer("discord", 400, discordGone), 400, false},
		"cloudflare 403 ip block":  {answer("discord", 403, "<html>error 1015</html>"), 403, false},
		"discord 401 no body":      {answer("discord", 401, ""), 401, false},
		"discord 429":              {answer("discord", 429, `{"code": 0, "retry_after": 1}`), 429, false},
		"discord 500":              {answer("discord", 500, ""), 500, false},
		"slack no_service":         {answer("slack", 404, slackGone), 404, true},
		"slack channel archived":   {answer("slack", 410, "channel_is_archived\n"), 410, true},
		"slack invalid token":      {answer("slack", 403, "invalid_token"), 403, true},
		"slack team disabled":      {answer("slack", 410, "team_disabled"), 410, true},
		"slack bare 403":           {answer("slack", 403, "<html>forbidden</html>"), 403, false},
		"slack action_prohibited":  {answer("slack", 403, "action_prohibited"), 403, false},
		"slack no_service on 500":  {answer("slack", 500, slackGone), 500, false},
		"slack invalid_payload":    {answer("slack", 400, "invalid_payload"), 400, false},
		"guard refusal":            {urlErr(fmt.Errorf("refusing: %w", errRefusedAddress)), 0, false},
		"nxdomain":                 {urlErr(&net.DNSError{Err: "no such host", Name: "h", IsNotFound: true}), 0, false},
		"dns timeout":              {urlErr(&net.DNSError{Err: "i/o timeout", Name: "h", IsTimeout: true}), 0, false},
		"connection refused":       {urlErr(&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}), 0, false},
		"deadline":                 {urlErr(context.DeadlineExceeded), 0, false},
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

// The reason read from the body stays out of the error text, and a body
// is read up to maxErrorBodyBytes only.
func TestNewWebhookStatusError_ReadsBoundedBody(t *testing.T) {
	err := answer("slack", 404, slackGone)
	assert.EqualError(t, errors.Unwrap(err), "slack webhook HTTP status: 404")
	long := answer("slack", 404, strings.Repeat("x", 2*maxErrorBodyBytes))
	var se *webhookStatusError
	require.ErrorAs(t, long, &se)
	assert.Len(t, se.reason, maxErrorBodyBytes)
}

// answerServer answers every request with answer(path) and counts the
// requests per path; sends go to it through a client with the production
// redirect policy and no dial guard.
func answerServer(t *testing.T, answer func(path string) (int, string)) (*httptest.Server, func(path string) int) {
	t.Helper()
	var mu sync.Mutex
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		code, body := answer(r.URL.Path)
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	orig := alertHTTPClient
	alertHTTPClient = &http.Client{Timeout: 10 * time.Second, CheckRedirect: orig.CheckRedirect}
	t.Cleanup(func() { alertHTTPClient = orig })
	return srv, func(path string) int {
		mu.Lock()
		defer mu.Unlock()
		return hits[path]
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

// A webhook deleted on Discord (404 "Unknown Webhook") is disabled after
// three fan-outs and skipped from then on; one that answers 500, or a bare
// 403 as a block of the server's IP would, never is.
func TestFanOut_DisablesOnlyPermanentFailures(t *testing.T) {
	db := testoutils.NewTestDB(t)
	srv, hits := answerServer(t, func(path string) (int, string) {
		switch {
		case strings.HasPrefix(path, "/gone"):
			return http.StatusNotFound, discordGone
		case strings.HasPrefix(path, "/blocked"):
			return http.StatusForbidden, "<html>error 1015</html>"
		}
		return http.StatusInternalServerError, ""
	})
	chain := "chainA"
	gone := database.WebhookValidator{UserID: "u", URL: srv.URL + "/gone", Type: "discord", ChainID: &chain}
	down := database.WebhookValidator{UserID: "u", URL: srv.URL + "/down", Type: "slack", ChainID: &chain}
	blocked := database.WebhookValidator{UserID: "u", URL: srv.URL + "/blocked", Type: "discord", ChainID: &chain}
	require.NoError(t, db.Create(&gone).Error)
	require.NoError(t, db.Create(&down).Error)
	require.NoError(t, db.Create(&blocked).Error)
	before := testutil.ToFloat64(WebhooksAutoDisabled.WithLabelValues(string(WebhookKindValidator)))
	logs := captureLog(t)

	for i := 0; i < 5; i++ {
		require.NoError(t, SendResolveValidator(chain, "g1addr", "val", 10, db))
	}

	assert.Equal(t, webhookDisableThreshold, hits("/gone"), "skipped once disabled")
	assert.Equal(t, 5, hits("/down"), "a 5xx never disables")
	assert.Equal(t, 5, hits("/blocked"), "a bare 403 never disables")
	assert.Nil(t, validatorState(t, db, blocked.ID).DisabledAt)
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
}

// A panic in one send fails that target only; the others are sent and the
// process keeps running (the callers' recover does not reach FanOut's
// goroutines).
func TestFanOut_RecoversPanic(t *testing.T) {
	logs := captureLog(t)
	errs := FanOut(nil, "test", targetsN(3), func(wh WebhookTarget) error {
		if wh.ID == 2 {
			panic("boom")
		}
		return nil
	})
	assert.NoError(t, errs[0])
	assert.ErrorIs(t, errs[1], errSendPanicked)
	assert.NoError(t, errs[2])
	assert.Contains(t, logs.String(), "validator webhook 2 panicked: boom")
	select {
	case webhookSendSlots <- struct{}{}:
		<-webhookSendSlots
	default:
		t.Fatal("the panicked send gave its slot back")
	}
	assert.Len(t, webhookSendSlots, 0, "every slot given back")
}

// The webhook client follows no redirect: a 3xx is a failed, transient send.
func TestAlertHTTPClient_NoRedirect(t *testing.T) {
	var followed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			followed.Store(true)
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	orig := alertHTTPClient
	alertHTTPClient = &http.Client{Timeout: 5 * time.Second, CheckRedirect: orig.CheckRedirect}
	t.Cleanup(func() { alertHTTPClient = orig })

	err := SendDiscordAlert("m", srv.URL+"/api/webhooks/1/"+secretToken)
	require.Error(t, err)
	assert.False(t, followed.Load())
	st, permanent := classifyWebhookFailure(err)
	require.NotNil(t, st)
	assert.Equal(t, http.StatusTemporaryRedirect, *st)
	assert.False(t, permanent)
}

// A PUT during a fan-out to the old URL: the old URL's failure does not
// count against the edited webhook.
func TestFanOut_ResultOfOldURLIgnoredAfterEdit(t *testing.T) {
	db := testoutils.NewTestDB(t)
	chain := "chainA"
	var wh database.WebhookValidator
	srv, _ := answerServer(t, func(string) (int, string) {
		// The owner edits the webhook while the send to the old URL runs.
		assert.NoError(t, database.UpdateMonitoringWebhook(db, wh.ID, "u", "d", "https://discord.com/api/webhooks/2/new", "discord", &chain, database.TableWebhookValidator))
		return http.StatusNotFound, discordGone
	})
	wh = database.WebhookValidator{UserID: "u", URL: srv.URL + "/old", Type: "discord", ChainID: &chain}
	require.NoError(t, db.Create(&wh).Error)

	require.NoError(t, SendResolveValidator(chain, "g1a", "m", 1, db))

	st := validatorState(t, db, wh.ID)
	assert.Equal(t, 0, st.ConsecutiveFailures)
	assert.Nil(t, st.LastFailureAt)
}

// A success between permanent failures starts the count again.
func TestFanOut_SuccessResetsFailures(t *testing.T) {
	db := testoutils.NewTestDB(t)
	var code atomic.Int32
	code.Store(http.StatusNotFound)
	srv, _ := answerServer(t, func(string) (int, string) { return int(code.Load()), discordGone })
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

// A success resets the count another fan-out raised after this one loaded its
// targets: failures with a success between them are not "in a row".
func TestFanOut_SuccessResetsFailureRecordedSinceLoad(t *testing.T) {
	db := testoutils.NewTestDB(t)
	wh := database.WebhookGovDAO{UserID: "u", URL: "https://discord.com/api/webhooks/1/" + secretToken, Type: "discord"}
	require.NoError(t, db.Create(&wh).Error)
	targets, err := LoadWebhookTargets(db, WebhookKindGovDAO, "user_id = ?", "u")
	require.NoError(t, err)
	require.Len(t, targets, 1)

	_, err = database.RecordWebhookDelivery(db, database.TableWebhookGovDAO, wh.ID, wh.URL, database.DeliveryResult{Permanent: true}, webhookDisableThreshold)
	require.NoError(t, err)
	for _, err := range FanOut(db, "test", targets, func(WebhookTarget) error { return nil }) {
		require.NoError(t, err)
	}

	var got database.WebhookGovDAO
	require.NoError(t, db.First(&got, wh.ID).Error)
	assert.Equal(t, 0, got.ConsecutiveFailures)
}

// Sends do not always start in target order: a fan-out cut short by its
// deadline must not always skip the same webhooks.
func TestFanOut_StartOrderVaries(t *testing.T) {
	orig := webhookSendSlots
	webhookSendSlots = make(chan struct{}, 1) // one at a time: calls follow start order
	t.Cleanup(func() { webhookSendSlots = orig })

	inOrder := 0
	const runs = 5
	for range runs {
		var ids []int
		FanOut(nil, "test", targetsN(20), func(wt WebhookTarget) error {
			ids = append(ids, wt.ID) // one slot: never concurrent
			return nil
		})
		require.Len(t, ids, 20)
		if slices.IsSorted(ids) {
			inOrder++
		}
	}
	assert.Less(t, inOrder, runs)
}
