package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/samouraiworld/gnomonitoring/backend/internal"
	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
)

// fillWalletWebhooks gives addr n validator webhooks in one statement, past
// the per-address cap: only the global ceiling is under test.
func fillWalletWebhooks(t *testing.T, db *gorm.DB, addr string, n int) {
	t.Helper()
	require.NoError(t, db.Exec(`INSERT INTO webhook_validators (user_id, url, type, chain_id)
		SELECT ?, 'https://discord.com/api/webhooks/' || g || '/x', 'discord', 'test12'
		FROM generate_series(1, ?) AS g`, addr, n).Error)
}

// Once wallet addresses own maxWalletWebhooks webhooks, both create routes
// answer 409 global_cap_reached to every address, a deleted row frees a
// slot, and alert contacts are not affected.
func TestWalletMode_GlobalWebhookCeiling(t *testing.T) {
	realm, mux, db := walletModeMux(t)
	internal.Config.Chains = map[string]*internal.ChainConfig{"test12": {Enabled: true}}
	fillWalletWebhooks(t, db, gnoAddress(t, 0xF1), maxWalletWebhooks)
	// Rows of non-wallet users do not count.
	fillWebhooks(t, db, "user_2abc", 3)
	logs := captureLog(t)
	lastCapLog.Store(0)

	addr := gnoAddress(t, 0xF2)
	body := []byte(`{"url":"https://discord.com/api/webhooks/9/new","type":"discord","description":"d","chain_id":"test12"}`)
	for _, path := range []string{"/webhooks/validator", "/webhooks/govdao"} {
		w := serve(mux, http.MethodPost, path, "Bearer "+walletToken(t, realm, addr, nil), body)
		assert.Equal(t, http.StatusConflict, w.Code, path)
		assert.JSONEq(t, `{"error":"global_cap_reached"}`, w.Body.String(), path)
	}
	assert.Contains(t, logs.String(), fmt.Sprintf("global ceiling of %d webhooks", maxWalletWebhooks))
	n, err := database.CountUserWebhooks(db, addr)
	require.NoError(t, err)
	assert.Zero(t, n)

	// The refusal spent no create quota.
	var events int64
	require.NoError(t, db.Model(&database.WalletCreateEvent{}).Where("user_id = ?", addr).Count(&events).Error)
	assert.Zero(t, events)

	require.NoError(t, db.Exec(`DELETE FROM webhook_validators WHERE id = (SELECT min(id) FROM webhook_validators WHERE user_id = ?)`, gnoAddress(t, 0xF1)).Error)
	w := serve(mux, http.MethodPost, "/webhooks/validator", "Bearer "+walletToken(t, realm, addr, nil), body)
	assert.Equal(t, http.StatusCreated, w.Code, w.Body.String())
}

// Concurrent creates of many addresses cannot pass the ceiling together.
func TestInsertWithinCap_CeilingConcurrent(t *testing.T) {
	db := testoutils.NewTestDB(t)
	walletIdentityMode.Store(true)
	t.Cleanup(func() { walletIdentityMode.Store(false) })
	fillWalletWebhooks(t, db, gnoAddress(t, 0xF3), 2)
	c := webhookCap
	c.ceiling = 3

	const workers = 10
	addrs := make([]string, workers)
	for i := range addrs {
		addrs[i] = gnoAddress(t, byte(0x10+i))
	}
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func(i int) {
			addr := addrs[i]
			errs <- insertWithinCap(db, addr, c, func(tx *gorm.DB) error {
				return database.InsertMonitoringWebhook(addr, "https://discord.com/api/webhooks/1/x", "d", "discord", "test12", tx)
			})
		}(i)
	}
	created := 0
	for i := 0; i < workers; i++ {
		err := <-errs
		if err == nil {
			created++
			continue
		}
		require.ErrorIs(t, err, errGlobalCapReached)
	}
	assert.Equal(t, 1, created)
	n, err := database.CountWalletWebhooks(db)
	require.NoError(t, err)
	assert.Equal(t, int64(3), n)
	// The create sets count + 1, each refusal the count: 3 either way.
	assert.Equal(t, 3.0, testutil.ToFloat64(internal.WalletWebhooks))
}

// clerk_user_id mode has no ceiling either.
func TestInsertWithinCap_ClerkModeNoCeiling(t *testing.T) {
	db := testoutils.NewTestDB(t)
	require.False(t, walletIdentityMode.Load())
	c := webhookCap
	c.ceiling = 0
	addr := gnoAddress(t, 0xF4)
	require.NoError(t, insertWithinCap(db, addr, c, func(tx *gorm.DB) error {
		return database.InsertMonitoringWebhook(addr, "https://discord.com/api/webhooks/1/x", "d", "discord", "test12", tx)
	}))
}

func TestWriteInsertWithinCapError_GlobalCap(t *testing.T) {
	w := httptest.NewRecorder()
	require.True(t, writeInsertWithinCapError(w, fmt.Errorf("tx: %w", errGlobalCapReached), webhookCap))
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	assert.JSONEq(t, `{"error":"global_cap_reached"}`, w.Body.String())
}
