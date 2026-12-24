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

// addAged stores row (a pointer to a model with a created_at), dated age ago
// by PostgreSQL time.
func addAged(t *testing.T, db *gorm.DB, row any, age time.Duration) {
	t.Helper()
	require.NoError(t, db.Create(row).Error)
	require.NoError(t, db.Model(row).UpdateColumn("created_at", gorm.Expr("now() - make_interval(secs => ?)", age.Seconds())).Error)
}

// Once the open part of the global quota is used up, only established
// addresses can create, until the whole quota is.
func TestWalletMode_ReservedQuotaShare(t *testing.T) {
	realm, mux, db := walletModeMux(t)
	withChains(t, map[string]*internal.ChainConfig{"test12": {Enabled: true}})
	const open = maxWalletCreatesPerWindow - reservedWalletCreatesPerWindow

	newcomer, established := gnoAddress(t, 0x91), gnoAddress(t, 0x92)
	// An old account with a new contact is still a newcomer.
	addAged(t, db, &database.User{UserID: newcomer}, 30*24*time.Hour)
	addAged(t, db, &database.AlertContact{UserID: established, Moniker: "m", NameContact: "old"}, establishedAddressAge+time.Hour)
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

// Established: an alert contact or an enabled webhook of one's own, itself
// older than the age. The users row plays no part.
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
	account := func(u string) any { return &database.User{UserID: u} }
	cases := []struct {
		name string
		row  func(string) any
		age  time.Duration
		want bool
	}{
		{"old contact", contact, old, true},
		{"old validator webhook", validator, old, true},
		{"old govdao webhook", govdao, old, true},
		{"old disabled webhook", disabled, old, false},
		{"old account only", account, old, false},
		{"young contact", contact, young, false},
		{"young validator webhook", validator, young, false},
		{"young govdao webhook", govdao, young, false},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			addr := gnoAddress(t, byte(0xa0+i))
			addAged(t, db, tc.row(addr), tc.age)
			got, err := database.IsEstablishedUser(db, addr, establishedAddressAge)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			other, err := database.IsEstablishedUser(db, gnoAddress(t, 0xff), establishedAddressAge)
			require.NoError(t, err)
			assert.False(t, other, "another address's rows do not count")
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

// IsEstablishedUser looks contacts up by user under the global quota lock.
func TestAlertContacts_IndexedByUser(t *testing.T) {
	db := testoutils.NewTestDB(t)
	assert.True(t, db.Migrator().HasIndex(&database.AlertContact{}, "idx_alert_contacts_user"))
}
