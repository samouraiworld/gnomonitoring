package gnovalidator

import (
	"errors"
	"testing"
	"time"

	"github.com/samouraiworld/gnomonitoring/backend/internal"
	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// withEnabledChains sets internal.EnabledChains for one test.
func withEnabledChains(t *testing.T, chains ...string) {
	t.Helper()
	saved := internal.EnabledChains
	internal.EnabledChains = chains
	t.Cleanup(func() { internal.EnabledChains = saved })
}

// withRealmUsageMaintenance replaces the realm usage step for one test.
func withRealmUsageMaintenance(t *testing.T, f func(*gorm.DB, string) error) {
	t.Helper()
	saved := realmUsageMaintenance
	realmUsageMaintenance = f
	t.Cleanup(func() { realmUsageMaintenance = saved })
}

// seedParticipation inserts one participation row three days ago for each chain.
func seedParticipation(t *testing.T, db *gorm.DB, chains ...string) {
	t.Helper()
	past := time.Now().UTC().AddDate(0, 0, -3)
	day := time.Date(past.Year(), past.Month(), past.Day(), 12, 0, 0, 0, time.UTC)
	for i, c := range chains {
		require.NoError(t, db.Create(&database.DailyParticipation{
			ChainID: c, Addr: "g1aaa", BlockHeight: int64(100 + i), Date: day, Participated: true, Moniker: "Alice",
		}).Error)
	}
}

func agregaCount(t *testing.T, db *gorm.DB, chainID string) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Raw(`SELECT COUNT(*) FROM daily_participation_agregas WHERE chain_id = ?`, chainID).Scan(&n).Error)
	return n
}

func TestRunAggregation_RealmUsagePanicAndErrorDoNotStopParticipation(t *testing.T) {
	db := testoutils.NewTestDB(t)
	withEnabledChains(t, "chain-a", "chain-b")
	seedParticipation(t, db, "chain-a", "chain-b")

	var calls []string
	withRealmUsageMaintenance(t, func(_ *gorm.DB, chainID string) error {
		calls = append(calls, chainID)
		if chainID == "chain-a" {
			panic("realm usage boom")
		}
		return errors.New("realm usage failed")
	})

	require.NotPanics(t, func() { runAggregation(db) })

	require.Equal(t, int64(1), agregaCount(t, db, "chain-a"))
	require.Equal(t, int64(1), agregaCount(t, db, "chain-b"))
	// The panic on chain-a did not skip chain-b.
	require.Equal(t, []string{"chain-a", "chain-b"}, calls)
}

func TestRunAggregation_RealmUsageTableMissing(t *testing.T) {
	db := testoutils.NewTestDB(t)
	withEnabledChains(t, "chain-a")
	seedParticipation(t, db, "chain-a")
	require.NoError(t, db.Exec(`DROP TABLE realm_msgs`).Error)

	require.Error(t, maintainRealmUsage(db, "chain-a"))
	require.NotPanics(t, func() { runAggregation(db) })
	require.Equal(t, int64(1), agregaCount(t, db, "chain-a"))
}

func TestRunAggregation_RealmUsageRollupAndPrune(t *testing.T) {
	db := testoutils.NewTestDB(t)
	withEnabledChains(t, "chain-a")
	now := time.Now().UTC()

	rec := database.RealmUsageRecords{Msgs: []database.RealmMsg{{
		MsgType: database.RealmMsgTypeCall, PkgPath: "gno.land/r/demo/counter", Func: "Incr", Caller: "g1a", Success: true, GasUsedShare: 5,
	}}}
	require.NoError(t, database.StoreRealmUsageBlock(db, "chain-a", 2, now, rec))
	// Older than the default raw retention (7 days): pruned.
	require.NoError(t, database.StoreRealmUsageBlock(db, "chain-a", 1, now.AddDate(0, 0, -8), rec))

	runAggregation(db)

	var calls int64
	require.NoError(t, db.Raw(`SELECT calls FROM realm_usage_daily WHERE chain_id = ? AND day = CAST(? AS date)`,
		"chain-a", now.Format("2006-01-02")).Scan(&calls).Error)
	require.Equal(t, int64(1), calls)
	var heights []int64
	require.NoError(t, db.Raw(`SELECT height FROM realm_msgs WHERE chain_id = ? ORDER BY height`, "chain-a").Scan(&heights).Error)
	require.Equal(t, []int64{2}, heights)
}

func TestRunAggregation_RealmUsageRollupFailureStillPrunes(t *testing.T) {
	db := testoutils.NewTestDB(t)
	now := time.Now().UTC()
	rec := database.RealmUsageRecords{Msgs: []database.RealmMsg{{
		MsgType: database.RealmMsgTypeCall, PkgPath: "gno.land/r/demo/counter", Func: "Incr", Caller: "g1a", Success: true,
	}}}
	// Today's day fails to roll up; the block of 8 days ago is past the raw
	// cutoff and is pruned anyway.
	require.NoError(t, database.StoreRealmUsageBlock(db, "chain-a", 2, now, rec))
	require.NoError(t, database.StoreRealmUsageBlock(db, "chain-a", 1, now.AddDate(0, 0, -8), rec))
	require.NoError(t, db.Exec(`DROP TABLE realm_func_daily`).Error)

	require.Error(t, maintainRealmUsage(db, "chain-a"))
	var heights []int64
	require.NoError(t, db.Raw(`SELECT height FROM realm_msgs WHERE chain_id = ? ORDER BY height`, "chain-a").Scan(&heights).Error)
	require.Equal(t, []int64{2}, heights)
}

func TestSanitizeRealmUsageRetention(t *testing.T) {
	got := sanitizeRealmUsageRetention(Thresholds{
		RealmUsageRawRetentionDays:    0,
		RealmUsageDetailRetentionDays: 2,
		RealmUsageDailyRetentionDays:  1_000_000_000,
	})
	require.Equal(t, 3, got.RealmUsageRawRetentionDays)
	require.Equal(t, 4, got.RealmUsageDetailRetentionDays, "at least raw + 1")
	require.Equal(t, 36_500, got.RealmUsageDailyRetentionDays)
	big := sanitizeRealmUsageRetention(Thresholds{RealmUsageRawRetentionDays: 500, RealmUsageDetailRetentionDays: 10, RealmUsageDailyRetentionDays: 400})
	require.Equal(t, []int{90, 91, 400}, []int{big.RealmUsageRawRetentionDays, big.RealmUsageDetailRetentionDays, big.RealmUsageDailyRetentionDays})
	same := sanitizeRealmUsageRetention(Thresholds{RealmUsageRawRetentionDays: 7, RealmUsageDetailRetentionDays: 90, RealmUsageDailyRetentionDays: 400})
	require.Equal(t, []int{7, 90, 400}, []int{same.RealmUsageRawRetentionDays, same.RealmUsageDetailRetentionDays, same.RealmUsageDailyRetentionDays})

	defaults := GetThresholds()
	require.Equal(t, 7, defaults.RealmUsageRawRetentionDays)
	require.Equal(t, 90, defaults.RealmUsageDetailRetentionDays)
	require.Equal(t, 400, defaults.RealmUsageDailyRetentionDays)
}
