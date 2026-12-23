package api

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/samouraiworld/gnomonitoring/backend/internal"
	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
)

// fakeClock is a settable time source.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// stubSamples replaces the sample budget with a fresh one on clock and the
// sender with a recorder, and returns the recorded destination URLs.
func stubSamples(t *testing.T, clock *fakeClock) *[]string {
	t.Helper()
	prevLimiter, prevSend := govdaoSamples, sendGovdaoSample
	t.Cleanup(func() { govdaoSamples, sendGovdaoSample = prevLimiter, prevSend })
	govdaoSamples = newSampleLimiter(clock.now)
	var mu sync.Mutex
	sent := []string{}
	sendGovdaoSample = func(_ string, _ int, _, _, _, _ string, url string) error {
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, url)
		return nil
	}
	return &sent
}

func TestSampleLimiter_PerUserAndGlobal(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	s := newSampleLimiter(clock.now)

	for i := 0; i < samplePerUserBurst; i++ {
		require.True(t, s.allow("user-a"), "sample %d of user-a", i)
	}
	assert.False(t, s.allow("user-a"), "user-a over its burst")
	assert.True(t, s.allow("user-b"), "another user has its own budget")

	clock.advance(samplePerUserEvery)
	assert.True(t, s.allow("user-a"), "user-a refilled one sample")
	assert.False(t, s.allow("user-a"))

	// Distinct users drain the global bucket of a fresh limiter.
	s = newSampleLimiter(clock.now)
	for i := 0; i < sampleGlobalBurst; i++ {
		require.True(t, s.allow(fmt.Sprintf("u%d", i)), "global sample %d", i)
	}
	assert.False(t, s.allow("fresh-user"), "global bucket empty")
	// The global refusal did not cost fresh-user a token: after refills it
	// still gets its whole burst.
	for i := 0; i < samplePerUserBurst; i++ {
		clock.advance(sampleGlobalEvery)
		assert.True(t, s.allow("fresh-user"), "fresh-user sample %d after refill", i)
	}
}

// clerk_user_id mode: the sample goes out after the insert, at most
// samplePerUserBurst in a row per user; past that the webhook is still
// created. A refused create (duplicate) sends nothing.
func TestCreateWebhookHandler_SampleBudget(t *testing.T) {
	db := testoutils.NewTestDB(t)
	withTestChain(t)
	internal.Config.DevMode = true
	t.Cleanup(func() { internal.Config.DevMode = false })
	sent := stubSamples(t, &fakeClock{t: time.Unix(1_700_000_000, 0)})

	create := func(url string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"url":%q,"type":"discord","description":"x","chain_id":"test12"}`, url)
		req := httptest.NewRequest(http.MethodPost, "/webhooks/govdao", bytes.NewBufferString(body))
		req.Header.Set("X-Debug-UserID", "user_sample")
		rec := httptest.NewRecorder()
		CreateWebhookHandler(rec, req, db)
		return rec
	}

	for i := 0; i < samplePerUserBurst+2; i++ {
		rec := create(fmt.Sprintf("https://discord.com/api/webhooks/%d/s", i))
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
		assert.Equal(t, "Webhook created successfully", rec.Body.String())
	}
	assert.Len(t, *sent, samplePerUserBurst)

	rec := create("https://discord.com/api/webhooks/0/s")
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Len(t, *sent, samplePerUserBurst)

	var n int64
	require.NoError(t, db.Model(&database.WebhookGovDAO{}).Where("user_id = ?", "user_sample").Count(&n).Error)
	assert.Equal(t, int64(samplePerUserBurst+2), n)
}

// fillCreateEvents records n wallet create events now, spread over
// addresses that each stay below the per-address window share.
func fillCreateEvents(t *testing.T, db *gorm.DB, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		addr := gnoAddress(t, byte(0x30+i/(maxWalletCreatesPerAddressWindow-1)))
		require.NoError(t, database.InsertWalletCreateEvent(db, addr))
	}
}

// withChains sets internal.Config.Chains for the test and restores it.
func withChains(t *testing.T, chains map[string]*internal.ChainConfig) {
	t.Helper()
	prev := internal.Config.Chains
	t.Cleanup(func() { internal.Config.Chains = prev })
	internal.Config.Chains = chains
}

func countEvents(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Model(&database.WalletCreateEvent{}).Count(&n).Error)
	return n
}

var (
	quotaWebhookBody = []byte(`{"url":"https://discord.com/api/webhooks/9/q","type":"discord","description":"d","chain_id":"test12"}`)
	quotaContactBody = []byte(`{"moniker":"m","namecontact":"c"}`)
)

// Wallet mode: once all addresses together made maxWalletCreatesPerWindow
// creates in the window, every create route answers 429
// global_quota_reached, and the GovDAO route sends no sample. Events older
// than the window no longer count, and the pruner deletes them.
func TestWalletMode_GlobalQuota(t *testing.T) {
	realm, mux, db := walletModeMux(t)
	withChains(t, map[string]*internal.ChainConfig{"test12": {Enabled: true}})
	sent := stubSamples(t, &fakeClock{t: time.Unix(1_700_000_000, 0)})
	fillCreateEvents(t, db, maxWalletCreatesPerWindow)

	token := "Bearer " + walletToken(t, realm, gnoAddress(t, 0x99), nil)
	cases := []struct {
		path string
		body []byte
	}{
		{"/webhooks/govdao", quotaWebhookBody},
		{"/webhooks/validator", quotaWebhookBody},
		{"/alert-contacts", quotaContactBody},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			w := serve(mux, http.MethodPost, tc.path, token, tc.body)
			require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
			assert.JSONEq(t, `{"error":"global_quota_reached"}`, w.Body.String())
			assert.Equal(t, "600", w.Header().Get("Retry-After"))
		})
	}
	assert.Empty(t, *sent, "no sample for a refused create")
	assert.Equal(t, int64(maxWalletCreatesPerWindow), countEvents(t, db), "a refused create records nothing")

	ageCreateEvents(t, db, walletCreateWindow+time.Minute)
	w := serve(mux, http.MethodPost, "/webhooks/govdao", token, quotaWebhookBody)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Equal(t, []string{"https://discord.com/api/webhooks/9/q"}, *sent)
	assert.Equal(t, int64(maxWalletCreatesPerWindow+1), countEvents(t, db), "the create is recorded; old events wait for the pruner")

	pruned, err := pruneWalletCreateEvents(db)
	require.NoError(t, err)
	assert.Equal(t, int64(maxWalletCreatesPerWindow), pruned)
	assert.Equal(t, int64(1), countEvents(t, db), "only the new create is left")
}

// ageCreateEvents moves every wallet create event back by d, by PostgreSQL
// time.
func ageCreateEvents(t *testing.T, db *gorm.DB, d time.Duration) {
	t.Helper()
	require.NoError(t, db.Exec("UPDATE wallet_create_events SET created_at = created_at - make_interval(secs => ?)", d.Seconds()).Error)
}

// One address gets at most maxWalletCreatesPerAddressWindow creates per
// window, and deleting what it created does not give them back. Another
// address is not affected.
func TestWalletMode_AddressQuotaSurvivesDelete(t *testing.T) {
	realm, mux, db := walletModeMux(t)
	addr := gnoAddress(t, 0x55)
	token := "Bearer " + walletToken(t, realm, addr, nil)

	// The earlier creates of this window, then one more through the API;
	// the per-address request rate limit forbids sending them all in a row.
	for i := 0; i < maxWalletCreatesPerAddressWindow-1; i++ {
		require.NoError(t, database.InsertWalletCreateEvent(db, addr))
	}
	w := serve(mux, http.MethodPost, "/alert-contacts", token, quotaContactBody)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	require.NoError(t, db.Where("user_id = ?", addr).Delete(&database.AlertContact{}).Error)
	n, err := database.CountUserAlertContacts(db, addr)
	require.NoError(t, err)
	require.Zero(t, n)

	w = serve(mux, http.MethodPost, "/alert-contacts", token, quotaContactBody)
	require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
	assert.JSONEq(t, `{"error":"address_quota_reached"}`, w.Body.String())

	w = serve(mux, http.MethodPost, "/alert-contacts", "Bearer "+walletToken(t, realm, gnoAddress(t, 0x56), nil), quotaContactBody)
	assert.Equal(t, http.StatusCreated, w.Code, w.Body.String())
}

// A create that waits longer than quotaLockTimeout for the quota lock gets
// 429 quota_busy and creates nothing.
func TestWalletMode_QuotaLockTimeout(t *testing.T) {
	realm, mux, db := walletModeMux(t)
	holder := db.Begin()
	require.NoError(t, holder.Error)
	t.Cleanup(func() { holder.Rollback() })
	require.NoError(t, holder.Exec(`SELECT pg_advisory_xact_lock(?, hashtext(current_schema()))`, globalQuotaLockClass).Error)

	addr := gnoAddress(t, 0x57)
	w := serve(mux, http.MethodPost, "/alert-contacts", "Bearer "+walletToken(t, realm, addr, nil), quotaContactBody)
	require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
	assert.JSONEq(t, `{"error":"quota_busy"}`, w.Body.String())
	assert.Equal(t, "5", w.Header().Get("Retry-After"))
	n, err := database.CountUserAlertContacts(db, addr)
	require.NoError(t, err)
	assert.Zero(t, n)
}

// clerk_user_id mode records no event and has no create quota.
func TestCreateQuota_ClerkModeUnlimited(t *testing.T) {
	db := testoutils.NewTestDB(t)
	fillCreateEvents(t, db, maxWalletCreatesPerWindow)
	require.False(t, walletIdentityMode.Load())
	require.NoError(t, insertWithinCap(db, "user_2abc", webhookCap, func(tx *gorm.DB) error {
		return database.InsertMonitoringWebhook("user_2abc", "https://discord.com/api/webhooks/x/y", "d", "discord", "test12", tx)
	}))
	assert.Equal(t, int64(maxWalletCreatesPerWindow), countEvents(t, db))
}

// clerk_user_id mode: a failed insert sends no sample, and the client gets
// no driver error text.
func TestCreateWebhookHandler_FailedInsertSendsNoSample(t *testing.T) {
	db := testoutils.NewTestDB(t)
	withTestChain(t)
	internal.Config.DevMode = true
	t.Cleanup(func() { internal.Config.DevMode = false })
	sent := stubSamples(t, &fakeClock{t: time.Unix(1_700_000_000, 0)})
	require.NoError(t, db.Exec("ALTER TABLE webhook_gov_daos ADD CONSTRAINT wh_reject CHECK (description <> 'reject-me')").Error)

	body := `{"url":"https://discord.com/api/webhooks/1/f","type":"discord","description":"reject-me","chain_id":"test12"}`
	req := httptest.NewRequest(http.MethodPost, "/webhooks/govdao", bytes.NewBufferString(body))
	req.Header.Set("X-Debug-UserID", "user_fail")
	rec := httptest.NewRecorder()
	CreateWebhookHandler(rec, req, db)
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Equal(t, "Database error\n", rec.Body.String())
	assert.Empty(t, *sent)
}

// A count error is logged, not sent to the client.
func TestCapReached_DoesNotLeakDBError(t *testing.T) {
	walletIdentityMode.Store(true)
	t.Cleanup(func() { walletIdentityMode.Store(false) })
	failing := userCap{what: "webhooks", limit: 1, count: func(*gorm.DB, string) (int64, error) {
		return 0, errors.New(`relation "secret_table" does not exist`)
	}}
	w := httptest.NewRecorder()
	require.True(t, capReached(w, nil, "g1x", failing))
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "Database error\n", w.Body.String())
}

// POST /users succeeds when the user's hour_reports row exists already
// (made by a validator webhook created first), and keeps its schedule.
func TestCreateUser_HourReportExists(t *testing.T) {
	assertHourKept := func(t *testing.T, db *gorm.DB, userID string) {
		t.Helper()
		user, err := database.GetUserById(db, userID)
		require.NoError(t, err)
		require.NotNil(t, user)
		var hr database.HourReport
		require.NoError(t, db.Where("user_id = ?", userID).First(&hr).Error)
		assert.Equal(t, 7, hr.DailyReportHour)
	}
	withHourReport := func(t *testing.T, db *gorm.DB, userID string) {
		t.Helper()
		require.NoError(t, database.InsertMonitoringWebhook(userID, "https://discord.com/api/webhooks/1/h", "d", "discord", "test12", db))
		require.NoError(t, db.Model(&database.HourReport{}).Where("user_id = ?", userID).Update("daily_report_hour", 7).Error)
	}
	body := []byte(`{"name":"Alice","email":"alice@example.com"}`)

	t.Run("clerk_user_id", func(t *testing.T) {
		db := testoutils.NewTestDB(t)
		internal.Config.DevMode = true
		t.Cleanup(func() { internal.Config.DevMode = false })
		withHourReport(t, db, "user_hr")

		req := httptest.NewRequest(http.MethodPost, "/users", bytes.NewReader(body))
		req.Header.Set("X-Debug-UserID", "user_hr")
		rec := httptest.NewRecorder()
		CreateUserhandler(rec, req, db)
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
		assertHourKept(t, db, "user_hr")
	})

	t.Run("gno_address", func(t *testing.T) {
		realm, mux, db := walletModeMux(t)
		addr := gnoAddress(t, 0x77)
		withHourReport(t, db, addr)
		w := serve(mux, http.MethodPost, "/users", "Bearer "+walletToken(t, realm, addr, nil), body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		assertHourKept(t, db, addr)
	})
}

// A failed hour_reports insert no longer leaves an orphan users row: both
// inserts share one transaction.
func TestInsertUser_Atomic(t *testing.T) {
	db := testoutils.NewTestDB(t)
	require.NoError(t, db.Exec("ALTER TABLE hour_reports ADD CONSTRAINT hr_reject CHECK (user_id <> 'user_reject')").Error)
	require.Error(t, database.InsertUser("user_reject", "r@example.com", "R", db))
	var n int64
	require.NoError(t, db.Model(&database.User{}).Where("user_id = ?", "user_reject").Count(&n).Error)
	assert.Zero(t, n)
}
