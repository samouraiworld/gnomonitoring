package internal

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
)

// secretToken stands for the token part of a webhook URL; no log line or
// returned error may contain it.
const secretToken = "tOkEn-SeCrEt_123"

func TestRedactWebhookURL(t *testing.T) {
	cases := []struct{ in, want string }{
		{"https://discord.com/api/webhooks/123/" + secretToken, "https://discord.com/api/webhooks/123/<redacted>"},
		{"https://discord.com/api/v10/webhooks/123/" + secretToken + "/slack", "https://discord.com/api/v10/webhooks/123/<redacted>"},
		{"https://discord.com/api/webhooks/123/" + secretToken + "?thread_id=9", "https://discord.com/api/webhooks/123/<redacted>"},
		{"https://hooks.slack.com/services/T0001/B0002/" + secretToken, "https://hooks.slack.com/services/T0001/B0002/<redacted>"},
		{"https://hooks.slack.com/services/" + secretToken, "https://hooks.slack.com/<redacted>"},
		{"https://hooks.slack.com/services/t1/b1/" + secretToken, "https://hooks.slack.com/<redacted>"},
		{"https://discord.com/x/" + secretToken + "/webhooks/1/y", "https://discord.com/<redacted>"},
		{"https://discord.com/api/webhooks/123%2F" + secretToken + "/x", "https://discord.com/<redacted>"},
		{"https://discord.com/api/webhooks/" + secretToken + "/x", "https://discord.com/<redacted>"},
		{"https://discord.com/api/" + secretToken + "/webhooks/1/x", "https://discord.com/<redacted>"},
		{"https://example.com/hook/" + secretToken, "https://example.com/<redacted>"},
		{"https://user:" + secretToken + "@example.com/x", "https://example.com/<redacted>"},
		{"https://discord.com/api/webhooks/" + secretToken, "https://discord.com/<redacted>"},
		{"https://discord.com/api/webhooks/123", "https://discord.com/api/webhooks/<redacted>"},
		{"https://example.com", "https://example.com/<redacted>"},
		{"https://example.com/?key=" + secretToken, "https://example.com/<redacted>"},
		{"not a url " + secretToken, "<redacted>"},
		{"%zz" + secretToken, "<redacted>"},
		{"", "<redacted>"},
	}
	for _, tc := range cases {
		got := RedactWebhookURL(tc.in)
		assert.Equal(t, tc.want, got, tc.in)
		assert.NotContains(t, got, secretToken, tc.in)
	}
}

// Every low-level sender returns transport errors with the URL redacted
// (the *url.Error message quotes the URL). The SSRF guard refuses the
// loopback target, which is such a transport error.
func TestSenders_TransportErrorHidesToken(t *testing.T) {
	target := "http://127.0.0.1:1/api/webhooks/123/" + secretToken
	sends := map[string]func() error{
		"SendDiscordEmbed": func() error { return SendDiscordEmbed(DiscordEmbed{}, target) },
		"SendDiscordAlertEmbed": func() error {
			return SendDiscordAlertEmbed("", DiscordAllowedMentions{}, DiscordEmbed{}, target)
		},
		"SendDiscordAlert":       func() error { return SendDiscordAlert("m", target) },
		"SendSlackAlert":         func() error { return SendSlackAlert("m", target) },
		"SendSlackBlocks":        func() error { return SendSlackBlocks(nil, target) },
		"SendReportGovdao/slack": func() error { return SendReportGovdao("c", 1, "t", "u", "x", "slack", target) },
		"SendReportGovdao/discord": func() error {
			return SendReportGovdao("c", 1, "t", "u", "x", "discord", target)
		},
	}
	for name, send := range sends {
		t.Run(name, func(t *testing.T) {
			err := send()
			require.Error(t, err)
			assert.NotContains(t, err.Error(), secretToken)
			assert.Contains(t, err.Error(), "<redacted>")
		})
	}
}

// A url.Error keeps only network and timeout causes as text: any other
// cause, such as a bad redirect Location quoted whole, becomes its type.
func TestScrubURLError_Cause(t *testing.T) {
	target := "https://discord.com/api/webhooks/1/" + secretToken
	bad := &url.Error{Op: "Post", URL: target, Err: fmt.Errorf("failed to parse Location header %q: %w", target, errors.New("bad"))}
	// Scrubbed before it is wrapped: fmt.Errorf copies the message.
	got := fmt.Errorf("send: %w", scrubURLError(bad)).Error()
	assert.NotContains(t, got, secretToken)
	assert.Equal(t, `send: Post "https://discord.com/api/webhooks/1/<redacted>": *fmt.wrapError`, got)

	dial := &url.Error{Op: "Post", URL: target, Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}}
	assert.Equal(t, `Post "https://discord.com/api/webhooks/1/<redacted>": dial tcp: connection refused`, scrubURLError(dial).Error())

	refused := &url.Error{Op: "Post", URL: target, Err: fmt.Errorf("refusing to dial non-public address 10.0.0.1 (resolved from h): %w", errRefusedAddress)}
	assert.Contains(t, scrubURLError(refused).Error(), "refusing to dial non-public address 10.0.0.1")
}

// statusServer answers every request with status and counts the requests
// per path.
func statusServer(t *testing.T, status func(path string) int) (*httptest.Server, func(path string) int) {
	t.Helper()
	var mu sync.Mutex
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		w.WriteHeader(status(r.URL.Path))
	}))
	t.Cleanup(srv.Close)
	orig := alertHTTPClient
	alertHTTPClient = &http.Client{Timeout: 10 * time.Second}
	t.Cleanup(func() { alertHTTPClient = orig })
	return srv, func(path string) int {
		mu.Lock()
		defer mu.Unlock()
		return hits[path]
	}
}

// captureLog sends the standard logger to a buffer for the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(prevFlags) })
	return &buf
}

// SendSlackAlert and SendReportGovdao used to log a failure and return nil.
func TestSendSlackAlertAndReportGovdao_ReturnStatusErrors(t *testing.T) {
	srv, _ := statusServer(t, func(string) int { return http.StatusInternalServerError })
	target := srv.URL + "/services/T1/B1/" + secretToken

	err := SendSlackAlert("m", target)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "500")

	for _, typ := range []string{"discord", "slack"} {
		err = SendReportGovdao("c", 1, "t", "u", "x", typ, target)
		require.Error(t, err, typ)
		assert.NotContains(t, err.Error(), secretToken, typ)
	}

	ok, _ := statusServer(t, func(string) int { return http.StatusOK })
	assert.NoError(t, SendSlackAlert("m", ok.URL+"/services/T1/B1/x"))
}

// A fan-out logs a failed webhook with its URL redacted.
func TestSendInfoGovdao_FailureLogHidesToken(t *testing.T) {
	db := testoutils.NewTestDB(t)
	srv, _ := statusServer(t, func(string) int { return http.StatusNotFound })
	chain := "chainA"
	for _, typ := range []string{"discord", "slack"} {
		wh := database.WebhookGovDAO{UserID: "u", URL: srv.URL + "/api/webhooks/1/" + secretToken, Type: typ, ChainID: &chain}
		require.NoError(t, db.Create(&wh).Error)
	}
	logs := captureLog(t)

	require.NoError(t, SendInfoGovdao(chain, "notice", db))
	assert.Equal(t, 2, strings.Count(logs.String(), "Failed to send alert"), logs.String())
	assert.NotContains(t, logs.String(), secretToken)
	assert.Contains(t, logs.String(), "/api/webhooks/1/<redacted>")
}

// A failing webhook no longer stops the report to the user's other webhooks.
func TestSendUserReportAlert_TriesEveryWebhook(t *testing.T) {
	db := testoutils.NewTestDB(t)
	srv, hits := statusServer(t, func(path string) int {
		if strings.HasPrefix(path, "/bad") {
			return http.StatusInternalServerError
		}
		return http.StatusOK
	})
	chain := "chainA"
	for _, wh := range []database.WebhookValidator{
		{UserID: "u", URL: srv.URL + "/bad/" + secretToken, Type: "discord", ChainID: &chain},
		{UserID: "u", URL: srv.URL + "/bad2/" + secretToken, Type: "slack", ChainID: &chain},
		{UserID: "u", URL: srv.URL + "/good", Type: "discord", ChainID: &chain},
	} {
		require.NoError(t, db.Create(&wh).Error)
	}

	err := SendUserReportAlert("u", chain, "report", db)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), secretToken)
	assert.Equal(t, 1, hits("/good"), "the healthy webhook still gets the report")
	assert.Equal(t, 1, hits("/bad/"+secretToken))
	assert.Equal(t, 1, hits("/bad2/"+secretToken))
}
