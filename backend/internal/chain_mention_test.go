package internal

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// seedChainValidators writes the addr_monikers rows the chain mention tests
// share: on chain-a, val1, val2 and an unnamed val3 are in the valset and
// "gone" has left it; on chain-b only valB runs.
func seedChainValidators(t *testing.T, db *gorm.DB) {
	t.Helper()
	rows := []database.AddrMoniker{
		{ChainID: "chain-a", Addr: "g1val1", Moniker: "val1", VotingPower: 10},
		{ChainID: "chain-a", Addr: "g1val2", Moniker: "val2", VotingPower: 10},
		{ChainID: "chain-a", Addr: "g1val3", Moniker: "", VotingPower: 10},
		{ChainID: "chain-a", Addr: "g1gone", Moniker: "gone", VotingPower: 0},
		{ChainID: "chain-b", Addr: "g1valb", Moniker: "valB", VotingPower: 10},
	}
	require.NoError(t, db.Create(&rows).Error)
	// val3 has no live name: it is named from its participation rows, the
	// way database.MonikerSQL names it everywhere else.
	require.NoError(t, db.Create(&database.DailyParticipation{
		Date: time.Now(), BlockHeight: 5, ChainID: "chain-a", Addr: "g1val3", Moniker: "val3", Participated: true,
	}).Error)
}

func TestChainMentionsForAlert(t *testing.T) {
	db := testoutils.NewTestDB(t)
	seedChainValidators(t, db)

	contacts := []struct {
		user, moniker, tag string
		webhook            int
	}{
		{"user1", "val1", "111", 7},
		{"user1", "val2", "&222", 7},
		{"user1", "val2", "111", 7}, // same person for two validators: tagged once
		{"user1", "val3", "777", 7}, // named through MonikerSQL's fallback
		{"user1", "val1", "", 7},    // no tag: nobody to ping
		{"user1", "valB", "333", 7}, // validator only on chain-b
		{"user1", "gone", "444", 7}, // validator left chain-a's valset
		{"user1", "nowhere", "888", 7},
		{"user1", "val1", "555", database.NoWebhookLinked}, // contact with no webhook
		{"user1", "val1", "999", 8},                        // contact on another webhook
		{"user2", "val1", "666", 7},                        // another user's contact
	}
	for _, c := range contacts {
		require.NoError(t, database.InsertAlertContact(db, c.user, c.moniker, "c", c.tag, c.webhook))
	}

	for _, level := range []string{"WARNING", "CRITICAL"} {
		for _, typ := range []string{"discord", "slack"} {
			got, err := chainMentionsForAlert(db, level, typ, "user1", 7, "chain-a")
			require.NoError(t, err)
			assert.Equal(t, []string{"111", "&222", "777"}, got, "level %s, %s", level, typ)
		}
	}

	got, err := chainMentionsForAlert(db, "CRITICAL", "discord", "user1", 7, "chain-b")
	require.NoError(t, err)
	assert.Equal(t, []string{"333"}, got, "only contacts of validators on the halted chain")

	got, err = chainMentionsForAlert(db, "CRITICAL", "discord", "user1", 7, "chain-c")
	require.NoError(t, err)
	assert.Empty(t, got, "a chain with no known validator tags nobody")

	for _, level := range []string{"INFO", "RESOLVED", ""} {
		got, err := chainMentionsForAlert(db, level, "discord", "user1", 7, "chain-a")
		require.NoError(t, err)
		assert.Empty(t, got, "level %q must not mention anyone", level)
	}

	got, err = chainMentionsForAlert(db, "CRITICAL", "telegram", "user1", 7, "chain-a")
	require.NoError(t, err)
	assert.Empty(t, got, "non discord/slack webhooks never carry mentions")

	got, err = chainMentionsForAlert(db, "CRITICAL", "discord", "user2", 8, "chain-a")
	require.NoError(t, err)
	assert.Empty(t, got, "contacts are scoped to their owner and their linked webhook")
}

// webhookRecorder is a fake Discord/Slack endpoint that keeps the JSON body
// posted to each path.
type webhookRecorder struct {
	mu     sync.Mutex
	bodies map[string]map[string]any
	srv    *httptest.Server
}

func newWebhookRecorder(t *testing.T) *webhookRecorder {
	t.Helper()
	rec := &webhookRecorder{bodies: map[string]map[string]any{}}
	rec.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		rec.mu.Lock()
		rec.bodies[r.URL.Path] = body
		rec.mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/slack") {
			_, _ = w.Write([]byte("ok"))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(rec.srv.Close)

	// Swap alertHTTPClient to bypass SSRF protection for this test.
	orig := alertHTTPClient
	alertHTTPClient = &http.Client{Timeout: 10 * time.Second}
	t.Cleanup(func() { alertHTTPClient = orig })
	return rec
}

func (rec *webhookRecorder) take() map[string]map[string]any {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	out := rec.bodies
	rec.bodies = map[string]map[string]any{}
	return out
}

func addValidatorWebhook(t *testing.T, db *gorm.DB, userID, typ, url string, chainID *string) int {
	t.Helper()
	wh := database.WebhookValidator{UserID: userID, URL: url, Type: typ, ChainID: chainID}
	require.NoError(t, db.Create(&wh).Error)
	return wh.ID
}

// slackMentionText returns the text of the Slack context block that carries
// the mentions, or "" when there is none.
func slackMentionText(body map[string]any) string {
	blocks, _ := body["blocks"].([]any)
	for _, b := range blocks {
		blk, _ := b.(map[string]any)
		if blk["type"] != "context" {
			continue
		}
		elems, _ := blk["elements"].([]any)
		for _, e := range elems {
			if el, ok := e.(map[string]any); ok {
				if s, ok := el["text"].(string); ok && strings.Contains(s, "<@") {
					return s
				}
			}
		}
	}
	return ""
}

func TestSendChainAlertWithMentions_TagsEachWebhookOwnersContacts(t *testing.T) {
	db := testoutils.NewTestDB(t)
	seedChainValidators(t, db)
	rec := newWebhookRecorder(t)

	chainA, chainB := "chain-a", "chain-b"
	allChainsDiscord := addValidatorWebhook(t, db, "user1", "discord", rec.srv.URL+"/discord-all", nil)
	chainASlack := addValidatorWebhook(t, db, "user1", "slack", rec.srv.URL+"/slack-a", &chainA)
	addValidatorWebhook(t, db, "user2", "discord", rec.srv.URL+"/discord-user2", &chainA)
	chainBDiscord := addValidatorWebhook(t, db, "user1", "discord", rec.srv.URL+"/discord-b", &chainB)

	require.NoError(t, database.InsertAlertContact(db, "user1", "val1", "op", "111", allChainsDiscord))
	require.NoError(t, database.InsertAlertContact(db, "user1", "val2", "role", "&222", allChainsDiscord))
	require.NoError(t, database.InsertAlertContact(db, "user1", "valB", "b-op", "333", allChainsDiscord))
	require.NoError(t, database.InsertAlertContact(db, "user1", "val1", "op", "111", chainASlack))
	require.NoError(t, database.InsertAlertContact(db, "user1", "val2", "role", "&222", chainASlack))
	require.NoError(t, database.InsertAlertContact(db, "user1", "valB", "b-op", "333", chainBDiscord))

	stuck := AlertData{
		ChainID: chainA, Level: AlertCritical, Emoji: "🚨", Title: "Blockchain stuck",
		Fields: []AlertField{{Name: "height", Value: "62"}},
	}
	require.NoError(t, SendChainAlertWithMentions(chainA, stuck, db))
	got := rec.take()

	require.NotContains(t, got, "/discord-b", "a webhook of another chain gets no chain-a alert")

	all := got["/discord-all"]
	require.NotNil(t, all)
	assert.Equal(t, "<@111>\n<@&222>", all["content"], "chain-a contacts only, not valB's")
	assert.Equal(t, map[string]any{"parse": []any{}, "users": []any{"111"}, "roles": []any{"222"}}, all["allowed_mentions"])

	slack := got["/slack-a"]
	require.NotNil(t, slack)
	assert.Equal(t, "<@111>", slackMentionText(slack), "Slack drops role tags")

	user2 := got["/discord-user2"]
	require.NotNil(t, user2)
	_, hasContent := user2["content"]
	assert.False(t, hasContent, "a webhook whose owner has no contact tags nobody")
	assert.Equal(t, map[string]any{"parse": []any{}}, user2["allowed_mentions"])

	// A notice below WARNING (a cancelled or resumed halt) tags nobody.
	for _, level := range []AlertLevel{AlertInfo, AlertResolved} {
		d := stuck
		d.Level = level
		require.NoError(t, SendChainAlertWithMentions(chainA, d, db))
		for path, body := range rec.take() {
			_, hasContent := body["content"]
			assert.False(t, hasContent, "level %s, %s", level, path)
			assert.Empty(t, slackMentionText(body), "level %s, %s", level, path)
		}
	}

	// The other chain-wide info alerts keep going out untagged.
	require.NoError(t, SendInfoValidator(chainA, stuck, db))
	sent := rec.take()
	require.Len(t, sent, 3)
	for path, body := range sent {
		_, hasContent := body["content"]
		assert.False(t, hasContent, "SendInfoValidator, %s", path)
		assert.Empty(t, slackMentionText(body), "SendInfoValidator, %s", path)
	}

	// The halted chain decides which contacts are tagged, through the same
	// all-chains webhook.
	stuck.ChainID = chainB
	require.NoError(t, SendChainAlertWithMentions(chainB, stuck, db))
	got = rec.take()
	assert.Equal(t, "<@333>", got["/discord-all"]["content"])
	assert.Equal(t, "<@333>", got["/discord-b"]["content"])
}
