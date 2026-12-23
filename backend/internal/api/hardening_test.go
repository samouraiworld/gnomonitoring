package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
)

// leakyURL stands for a webhook URL with its token, as a driver error can
// quote it.
const leakyURL = "https://discord.com/api/webhooks/1/tOkEn-SeCrEt"

// captureLog sends the standard logger to a buffer for the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

// The quota window is measured with PostgreSQL's clock: an event just
// outside the window does not count, one just inside does.
func TestWalletCreateEvents_WindowUsesPostgresTime(t *testing.T) {
	db := testoutils.NewTestDB(t)
	addr := gnoAddress(t, 0x41)
	require.NoError(t, database.InsertWalletCreateEvent(db, addr))
	require.NoError(t, database.InsertWalletCreateEvent(db, addr))
	require.NoError(t, db.Exec(`UPDATE wallet_create_events SET created_at = now() - make_interval(secs => ?)
		WHERE id = (SELECT MIN(id) FROM wallet_create_events)`, (walletCreateWindow+time.Second).Seconds()).Error)

	total, mine, err := database.CountWalletCreateEvents(db, walletCreateWindow, addr)
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	assert.Equal(t, int64(1), mine)

}

// An event is dated when its statement runs, not when its transaction began:
// a create that waited for the quota locks gets the time it passed them.
func TestWalletCreateEvents_StatementTime(t *testing.T) {
	db := testoutils.NewTestDB(t)
	var lag float64
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`SELECT pg_sleep(0.3)`).Error; err != nil {
			return err
		}
		if err := database.InsertWalletCreateEvent(tx, "g1late"); err != nil {
			return err
		}
		return tx.Raw(`SELECT EXTRACT(EPOCH FROM MAX(created_at) - now()) FROM wallet_create_events`).Scan(&lag).Error
	}))
	assert.GreaterOrEqual(t, lag, 0.3, "created_at is past the transaction start by the wait")
}

// The pruner deletes old events in batches and leaves recent ones. Rows
// another transaction holds are skipped, not waited for, so two instances
// pruning together do not block each other.
func TestPruneWalletCreateEvents_BatchesAndSkipsLockedRows(t *testing.T) {
	db := testoutils.NewTestDB(t)
	old := 2*walletEventPruneBatch + 7
	require.NoError(t, db.Exec(`INSERT INTO wallet_create_events (user_id, created_at)
		SELECT 'g1old', now() - interval '2 hours' FROM generate_series(1, ?)`, old).Error)
	require.NoError(t, database.InsertWalletCreateEvent(db, "g1new"))

	holder := db.Begin()
	require.NoError(t, holder.Error)
	t.Cleanup(func() { holder.Rollback() })
	require.NoError(t, holder.Exec(`SELECT id FROM wallet_create_events WHERE user_id = 'g1old' ORDER BY id LIMIT 5 FOR UPDATE`).Error)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pruned, err := pruneWalletCreateEvents(db.WithContext(ctx))
	require.NoError(t, err)
	assert.Equal(t, int64(old-5), pruned, "locked rows skipped")

	require.NoError(t, holder.Rollback().Error)
	pruned, err = pruneWalletCreateEvents(db)
	require.NoError(t, err)
	assert.Equal(t, int64(5), pruned)
	assert.Equal(t, int64(1), countEvents(t, db), "the recent event stays")
}

func TestDBErrorSummary_HidesValues(t *testing.T) {
	pgErr := &pgconn.PgError{
		Severity: "ERROR", Code: "23505", ConstraintName: "idx_webhook_url", TableName: "webhook_gov_daos",
		Message: "duplicate key value violates unique constraint", Detail: "Key (url)=(" + leakyURL + ") already exists.",
	}
	got := database.ErrorSummary(fmt.Errorf("insert: %w", pgErr))
	assert.Equal(t, `postgres ERROR SQLSTATE 23505 (constraint "idx_webhook_url", table "webhook_gov_daos")`, got)

	got = database.ErrorSummary(fmt.Errorf("encode %q: %w", leakyURL, errors.New("unable to encode "+leakyURL)))
	assert.NotContains(t, got, "tOkEn")
	assert.Equal(t, "database error of type *errors.errorString", got)

	assert.Equal(t, "context deadline exceeded", database.ErrorSummary(fmt.Errorf("x %s: %w", leakyURL, context.DeadlineExceeded)))
}

// A failed create logs the SQLSTATE and constraint, never the error text,
// whose detail can quote the webhook URL.
func TestWriteInsertWithinCapError_LogHidesDetail(t *testing.T) {
	logs := captureLog(t)
	pgErr := &pgconn.PgError{Severity: "ERROR", Code: "23514", ConstraintName: "chk", Detail: "Failing row contains (" + leakyURL + ")."}
	w := httptest.NewRecorder()
	require.True(t, writeInsertWithinCapError(w, pgErr, webhookCap))
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "Database error\n", w.Body.String())
	assert.Contains(t, logs.String(), "SQLSTATE 23514")
	assert.NotContains(t, logs.String(), "tOkEn")
}

// An empty sample budget is seen before the proposal lookup, so creates over
// the budget cost no query; a failed lookup takes no token.
func TestSampleBudget_CheckedBeforeLookup(t *testing.T) {
	db := testoutils.NewTestDB(t)
	sent := stubSamples(t, &fakeClock{t: time.Unix(1_700_000_000, 0)})
	// Any lookup now fails, and says so in the log.
	require.NoError(t, db.Exec(`DROP TABLE govdaos`).Error)
	logs := captureLog(t)

	for i := 0; i < samplePerUserBurst; i++ {
		require.True(t, govdaoSamples.allow("drained"))
	}
	sendGovdaoSampleBestEffort(db, "drained", "test12", "discord", leakyURL)
	assert.Contains(t, logs.String(), "sample budget exhausted")
	assert.NotContains(t, logs.String(), "sample for", "no lookup over the budget")

	logs.Reset()
	sendGovdaoSampleBestEffort(db, "fresh", "test12", "discord", leakyURL)
	assert.Contains(t, logs.String(), "sample for test12")
	assert.Empty(t, *sent)
	for i := 0; i < samplePerUserBurst; i++ {
		assert.True(t, govdaoSamples.allow("fresh"), "a failed lookup took no token (%d)", i)
	}

	// An empty global bucket is seen before the lookup too.
	for i := 0; govdaoSamples.global.TokensAt(time.Unix(1_700_000_000, 0)) >= 1; i++ {
		require.True(t, govdaoSamples.allow(fmt.Sprintf("drain-%d", i)))
	}
	logs.Reset()
	sendGovdaoSampleBestEffort(db, "untouched", "test12", "discord", leakyURL)
	assert.Contains(t, logs.String(), "sample budget exhausted")
	assert.NotContains(t, logs.String(), "sample for", "no lookup past the global budget")
}

// hasToken neither takes a token nor adds the key to the visitors.
func TestIPRateLimiter_HasToken(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	l := newIPRateLimiter(1, 2, "")
	l.now = clock.now

	assert.True(t, l.hasToken("a"))
	assert.Empty(t, l.visitors, "peeking adds no visitor")
	for i := 0; i < 2; i++ {
		require.True(t, l.hasToken("a"))
		_, ok := l.allow("a")
		require.True(t, ok)
	}
	assert.False(t, l.hasToken("a"))
	clock.advance(time.Second)
	assert.True(t, l.hasToken("a"))
}
