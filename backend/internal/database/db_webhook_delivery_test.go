package database_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
)

func intPtr(v int) *int { return &v }

func deliveryState(t *testing.T, db *gorm.DB, id int) database.WebhookDeliveryState {
	t.Helper()
	var wh database.WebhookValidator
	require.NoError(t, db.First(&wh, id).Error)
	return wh.WebhookDeliveryState
}

func TestRecordWebhookDelivery(t *testing.T) {
	db := testoutils.NewTestDB(t)
	wh := database.WebhookValidator{UserID: "u", URL: "https://discord.com/api/webhooks/1/x", Type: "discord"}
	require.NoError(t, db.Create(&wh).Error)
	permanent := database.DeliveryResult{Status: intPtr(http.StatusNotFound), Permanent: true}
	record := func(res database.DeliveryResult) bool {
		t.Helper()
		disabled, err := database.RecordWebhookDelivery(db, database.TableWebhookValidator, wh.ID, wh.URL, res, 3)
		require.NoError(t, err)
		return disabled
	}

	// A transient failure does not count.
	assert.False(t, record(database.DeliveryResult{Status: intPtr(http.StatusBadGateway)}))
	st := deliveryState(t, db, wh.ID)
	assert.Equal(t, 0, st.ConsecutiveFailures)
	assert.Equal(t, http.StatusBadGateway, *st.LastStatus)
	assert.NotNil(t, st.LastFailureAt)

	assert.False(t, record(permanent))
	assert.False(t, record(permanent))
	assert.Equal(t, 2, deliveryState(t, db, wh.ID).ConsecutiveFailures)
	assert.True(t, record(permanent), "the third permanent failure in a row disables")
	st = deliveryState(t, db, wh.ID)
	assert.NotNil(t, st.DisabledAt)
	assert.Equal(t, 3, st.ConsecutiveFailures)

	// A disabled row is left alone: a late success cannot re-enable it, a
	// late failure neither counts nor disables twice.
	assert.False(t, record(database.DeliveryResult{OK: true}))
	assert.False(t, record(permanent))
	st = deliveryState(t, db, wh.ID)
	assert.NotNil(t, st.DisabledAt)
	assert.Equal(t, 3, st.ConsecutiveFailures)

	_, err := database.RecordWebhookDelivery(db, "users", wh.ID, wh.URL, permanent, 3)
	assert.Error(t, err, "only the two webhook tables")
}

// A result for the URL a row had before a PUT changes nothing: the old
// URL's failures never count against the new one.
func TestRecordWebhookDelivery_IgnoresOldURL(t *testing.T) {
	db := testoutils.NewTestDB(t)
	oldURL := "https://discord.com/api/webhooks/1/old"
	wh := database.WebhookValidator{UserID: "u", URL: oldURL, Type: "discord"}
	require.NoError(t, db.Create(&wh).Error)
	require.NoError(t, database.UpdateMonitoringWebhook(db, wh.ID, "u", "d", "https://discord.com/api/webhooks/1/new", "discord", nil, database.TableWebhookValidator))

	permanent := database.DeliveryResult{Status: intPtr(http.StatusNotFound), Permanent: true}
	for i := 0; i < 3; i++ {
		disabled, err := database.RecordWebhookDelivery(db, database.TableWebhookValidator, wh.ID, oldURL, permanent, 3)
		require.NoError(t, err)
		assert.False(t, disabled)
	}
	st := deliveryState(t, db, wh.ID)
	assert.Nil(t, st.DisabledAt)
	assert.Equal(t, 0, st.ConsecutiveFailures)
	assert.Nil(t, st.LastFailureAt)
}

// Editing a webhook (PUT) re-enables it and resets its count, for both kinds.
func TestUpdateMonitoringWebhook_ReEnables(t *testing.T) {
	db := testoutils.NewTestDB(t)
	now := time.Now()
	off := database.WebhookDeliveryState{ConsecutiveFailures: 3, DisabledAt: &now, LastStatus: intPtr(404), LastFailureAt: &now}
	v := database.WebhookValidator{UserID: "u", URL: "https://discord.com/api/webhooks/1/x", Type: "discord", WebhookDeliveryState: off}
	g := database.WebhookGovDAO{UserID: "u", URL: "https://discord.com/api/webhooks/2/x", Type: "discord", WebhookDeliveryState: off}
	require.NoError(t, db.Create(&v).Error)
	require.NoError(t, db.Create(&g).Error)

	require.NoError(t, database.UpdateMonitoringWebhook(db, v.ID, "u", "d", v.URL, "discord", nil, database.TableWebhookValidator))
	require.NoError(t, database.UpdateMonitoringWebhook(db, g.ID, "u", "d", g.URL, "discord", nil, database.TableWebhookGovDAO))

	st := deliveryState(t, db, v.ID)
	assert.Nil(t, st.DisabledAt)
	assert.Equal(t, 0, st.ConsecutiveFailures)
	assert.NotNil(t, st.LastStatus, "the last failure stays on record")
	var gotG database.WebhookGovDAO
	require.NoError(t, db.First(&gotG, g.ID).Error)
	assert.Nil(t, gotG.DisabledAt)
	assert.Equal(t, 0, gotG.ConsecutiveFailures)

	// Another user's PUT changes nothing.
	require.NoError(t, db.Model(&database.WebhookValidator{}).Where("id = ?", v.ID).Update("disabled_at", now).Error)
	require.NoError(t, database.UpdateMonitoringWebhook(db, v.ID, "other", "d", v.URL, "discord", nil, database.TableWebhookValidator))
	assert.NotNil(t, deliveryState(t, db, v.ID).DisabledAt)
}

// The owner's list routes carry the delivery state, in JSON too.
func TestListWebhooks_ShowDeliveryState(t *testing.T) {
	db := testoutils.NewTestDB(t)
	now := time.Now()
	off := database.WebhookDeliveryState{ConsecutiveFailures: 3, DisabledAt: &now, LastStatus: intPtr(404), LastFailureAt: &now}
	require.NoError(t, db.Create(&database.WebhookValidator{UserID: "u", URL: "https://discord.com/api/webhooks/1/x", Type: "discord", WebhookDeliveryState: off}).Error)
	require.NoError(t, db.Create(&database.WebhookGovDAO{UserID: "u", URL: "https://discord.com/api/webhooks/2/x", Type: "discord", WebhookDeliveryState: off}).Error)

	vs, err := database.ListMonitoringWebhooks(db, "u")
	require.NoError(t, err)
	require.Len(t, vs, 1)
	gs, err := database.ListWebhooks(db, "u")
	require.NoError(t, err)
	require.Len(t, gs, 1)
	admin, err := database.GetAllWebhooksAdmin(db)
	require.NoError(t, err)
	require.Len(t, admin, 2)

	for name, v := range map[string]any{"validator": vs[0], "govdao": gs[0], "admin": admin[0]} {
		raw, err := json.Marshal(v)
		require.NoError(t, err, name)
		var got map[string]any
		require.NoError(t, json.Unmarshal(raw, &got), name)
		assert.EqualValues(t, 3, got["consecutive_failures"], name)
		assert.EqualValues(t, 404, got["last_status"], name)
		assert.NotNil(t, got["disabled_at"], name)
		assert.NotNil(t, got["last_failure_at"], name)
	}
}

// AutoMigrate adds the delivery columns to webhook tables made before
// them; existing rows start enabled with no failure.
func TestAutoMigrate_AddsDeliveryColumns(t *testing.T) {
	db := testoutils.NewTestDB(t)
	for _, table := range []string{database.TableWebhookValidator, database.TableWebhookGovDAO} {
		require.NoError(t, db.Exec(`ALTER TABLE `+table+` DROP COLUMN consecutive_failures, DROP COLUMN last_failure_at, DROP COLUMN last_status, DROP COLUMN disabled_at`).Error)
		require.NoError(t, db.Exec(`INSERT INTO `+table+` (user_id, url, type) VALUES ('u', 'https://discord.com/api/webhooks/1/x', 'discord')`).Error)
	}

	require.NoError(t, db.AutoMigrate(&database.WebhookValidator{}, &database.WebhookGovDAO{}))

	var v database.WebhookValidator
	require.NoError(t, db.First(&v).Error)
	assert.Equal(t, database.WebhookDeliveryState{}, v.WebhookDeliveryState)
	var g database.WebhookGovDAO
	require.NoError(t, db.First(&g).Error)
	assert.Equal(t, database.WebhookDeliveryState{}, g.WebhookDeliveryState)
}

// Only canonical gno addresses count as wallet owners.
func TestCountWalletWebhooks(t *testing.T) {
	db := testoutils.NewTestDB(t)
	wallet := "g1jg8mtutu9khhfwc4nxmuhcpftf0pajdhfvsqf5"
	for _, uid := range []string{wallet, wallet, "user_2abc", "g1short", "G1JG8MTUTU9KHHFWC4NXMUHCPFTF0PAJDHFVSQF5", "local-dev-user"} {
		require.NoError(t, db.Create(&database.WebhookValidator{UserID: uid, URL: "https://discord.com/api/webhooks/1/x", Type: "discord"}).Error)
	}
	require.NoError(t, db.Create(&database.WebhookGovDAO{UserID: wallet, URL: "https://discord.com/api/webhooks/2/x", Type: "discord"}).Error)

	n, err := database.CountWalletWebhooks(db)
	require.NoError(t, err)
	assert.Equal(t, int64(3), n)
}
