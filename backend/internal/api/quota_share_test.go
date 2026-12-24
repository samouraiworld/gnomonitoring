package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/samouraiworld/gnomonitoring/backend/internal"
	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
)

// addUserAged creates userID's users row, dated age ago by PostgreSQL time.
func addUserAged(t *testing.T, db *gorm.DB, userID string, age time.Duration) {
	t.Helper()
	require.NoError(t, database.InsertWalletUser(userID, db))
	require.NoError(t, db.Exec("UPDATE users SET created_at = now() - make_interval(secs => ?) WHERE user_id = ?", age.Seconds(), userID).Error)
}

// Once the open part of the global quota is used up, only established
// addresses can create, until the whole quota is.
func TestWalletMode_ReservedQuotaShare(t *testing.T) {
	realm, mux, db := walletModeMux(t)
	withChains(t, map[string]*internal.ChainConfig{"test12": {Enabled: true}})
	const open = maxWalletCreatesPerWindow - reservedWalletCreatesPerWindow

	newcomer, established := gnoAddress(t, 0x91), gnoAddress(t, 0x92)
	addUserAged(t, db, newcomer, time.Minute)
	addUserAged(t, db, established, establishedAddressAge+time.Hour)
	require.NoError(t, db.Create(&database.AlertContact{UserID: established, Moniker: "m", NameContact: "old"}).Error)
	post := func(addr string) *httptest.ResponseRecorder {
		return serve(mux, http.MethodPost, "/alert-contacts", "Bearer "+walletToken(t, realm, addr, nil), quotaContactBody)
	}

	fillCreateEvents(t, db, open-1)
	w := post(newcomer)
	require.Equal(t, http.StatusCreated, w.Code, "last open create: %s", w.Body.String())

	logs := captureLog(t)
	lastOpenQuotaLog.Store(0)
	w = post(newcomer)
	require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
	assert.JSONEq(t, `{"error":"global_quota_reached"}`, w.Body.String())
	assert.Equal(t, "600", w.Header().Get("Retry-After"))
	assert.Contains(t, logs.String(), "only established addresses can still create")
	assert.Equal(t, int64(open), countEvents(t, db), "a refused create records nothing")

	w = post(established)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	fillCreateEvents(t, db, reservedWalletCreatesPerWindow-1)
	require.Equal(t, int64(maxWalletCreatesPerWindow), countEvents(t, db))
	w = post(established)
	require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
	assert.JSONEq(t, `{"error":"global_quota_reached"}`, w.Body.String())
}

// Established: a users row older than the age, and a contact or an enabled
// webhook of one's own.
func TestIsEstablishedUser(t *testing.T) {
	db := testoutils.NewTestDB(t)
	now := time.Now()
	old, young := establishedAddressAge+time.Minute, establishedAddressAge-time.Minute
	contact := func(u string) any { return &database.AlertContact{UserID: u, Moniker: "m", NameContact: "c"} }
	validator := func(u string) any {
		return &database.WebhookValidator{UserID: u, URL: "https://x/" + u, Type: "discord"}
	}
	govdao := func(u string) any { return &database.WebhookGovDAO{UserID: u, URL: "https://x/" + u, Type: "discord"} }
	disabled := func(u string) any {
		return &database.WebhookValidator{UserID: u, URL: "https://x/" + u, Type: "discord",
			WebhookDeliveryState: database.WebhookDeliveryState{DisabledAt: &now}}
	}
	cases := []struct {
		name string
		age  time.Duration // 0: no users row
		row  func(string) any
		want bool
	}{
		{"old with contact", old, contact, true},
		{"old with validator webhook", old, validator, true},
		{"old with govdao webhook", old, govdao, true},
		{"old with disabled webhook only", old, disabled, false},
		{"old with nothing", old, nil, false},
		{"young with contact", young, contact, false},
		{"no users row", 0, contact, false},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			addr := gnoAddress(t, byte(0xa0+i))
			if tc.age > 0 {
				addUserAged(t, db, addr, tc.age)
			}
			if tc.row != nil {
				require.NoError(t, db.Create(tc.row(addr)).Error)
			}
			got, err := database.IsEstablishedUser(db, addr, establishedAddressAge)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// The client gets a fixed text, the log a summary: neither quotes the error.
func TestWriteDBError_HidesText(t *testing.T) {
	logs := captureLog(t)
	w := httptest.NewRecorder()
	writeDBError(w, "insert user", &pgconn.PgError{
		Severity: "ERROR", Code: "23505", ConstraintName: "idx_users_email",
		Message: "duplicate key", Detail: "Key (email)=(someone@example.org) already exists.",
	})
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "Database error\n", w.Body.String())
	assert.Contains(t, logs.String(), "insert user")
	assert.Contains(t, logs.String(), "23505")
	assert.NotContains(t, logs.String(), "someone@example.org")

	w = httptest.NewRecorder()
	writeDBError(w, "x", errors.New("secret detail"))
	assert.NotContains(t, w.Body.String()+logs.String(), "secret detail")
}

// A list route with a failing query answers the fixed text.
func TestListWebhooksHandler_DBErrorHidden(t *testing.T) {
	realm, mux, db := walletModeMux(t)
	require.NoError(t, db.Exec("ALTER TABLE webhook_gov_daos RENAME TO webhook_gov_daos_gone").Error)
	w := serve(mux, http.MethodGet, "/webhooks/govdao", "Bearer "+walletToken(t, realm, gnoAddress(t, 0x93), nil), nil)
	require.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "Database error\n", w.Body.String())
}

// The admin list shows which webhook a row is, never its token.
func TestAdminGetWebhooks_RedactsURL(t *testing.T) {
	db := testoutils.NewTestDB(t)
	require.NoError(t, db.Create(&database.WebhookValidator{UserID: "u", URL: "https://discord.com/api/webhooks/42/s3cret", Type: "discord"}).Error)
	require.NoError(t, db.Create(&database.WebhookGovDAO{UserID: "u", URL: "https://hooks.slack.com/services/T1/B2/s3cret", Type: "slack"}).Error)
	w := httptest.NewRecorder()
	handleGetWebhooks(w, nil, db)
	require.Equal(t, http.StatusOK, w.Code)
	assert.NotContains(t, w.Body.String(), "s3cret")
	assert.Contains(t, w.Body.String(), "webhooks/42/")
	assert.Contains(t, w.Body.String(), "services/T1/B2/")
}

// With no webhook the admin list is an empty array, not null.
func TestAdminGetWebhooks_EmptyIsArray(t *testing.T) {
	w := httptest.NewRecorder()
	handleGetWebhooks(w, nil, testoutils.NewTestDB(t))
	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `[]`, w.Body.String())
}
