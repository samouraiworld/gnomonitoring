package database_test

import (
	"testing"
	"time"

	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func realmDays(t *testing.T, db *gorm.DB, chainID string) map[string]database.RealmUsageDay {
	t.Helper()
	var rows []database.RealmUsageDay
	require.NoError(t, db.Where("chain_id = ?", chainID).Find(&rows).Error)
	out := map[string]database.RealmUsageDay{}
	for _, r := range rows {
		out[r.Day.Format("2006-01-02")] = r
	}
	return out
}

func TestGetRealmUsageEnabledChains(t *testing.T) {
	db := testoutils.NewTestDB(t)
	require.NoError(t, database.SetAdminConfigBatch(db, map[string]string{
		"realm_usage_enabled.gnoland-1": "true",
		"realm_usage_enabled.onyx-1":    " 1 ",
		"realm_usage_enabled.test-12":   "false",
		"realm_usage_enabled.bad":       "yes please",
		"realm_usage_enabled.":          "true",
		"realmXusageXenabled.lookalike": "true",
	}))
	got, err := database.GetRealmUsageEnabledChains(db)
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"gnoland-1": true, "onyx-1": true}, got)
}

// TestRealmUsageDayQueue: storing or marking a height pending queues its
// day; the rollup takes it off the queue and records completeness; a day not
// queued is not rebuilt.
func TestRealmUsageDayQueue(t *testing.T) {
	db := testoutils.NewTestDB(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	today := utcDay(now)
	yesterday := today.AddDate(0, 0, -1)
	rec := database.RealmUsageRecords{Msgs: []database.RealmMsg{callRow(0, 0, "gno.land/r/a", "F", "g1a", true, 1, 1)}}

	require.NoError(t, database.StoreRealmUsageBlock(db, "c", 1, yesterday.Add(time.Hour), rec))
	require.NoError(t, database.MarkRealmUsageBlockPending(db, "c", 2, today.Add(time.Hour)))
	days := realmDays(t, db, "c")
	require.True(t, days["2026-12-09"].NeedsRollup)
	require.True(t, days["2026-12-10"].NeedsRollup)

	require.NoError(t, database.RollupRealmUsage(db, "c", now, 7))
	days = realmDays(t, db, "c")
	require.False(t, days["2026-12-09"].NeedsRollup)
	require.True(t, days["2026-12-09"].Complete)
	require.NotNil(t, days["2026-12-09"].RolledUpAt)
	require.False(t, days["2026-12-10"].Complete)
	require.Equal(t, int64(1), days["2026-12-10"].PendingHeights)

	// Not queued: a second rollup leaves the day alone, even its daily rows.
	require.NoError(t, db.Exec(`UPDATE realm_usage_daily SET calls = 77 WHERE chain_id = ?`, "c").Error)
	require.NoError(t, database.RollupRealmUsage(db, "c", now, 7))
	require.Equal(t, int64(77), dailyByRealm(t, db, "c", yesterday)["gno.land/r/a"].Calls)

	// The pending height resolved: the day is queued, then complete.
	require.NoError(t, database.StoreRealmUsageBlock(db, "c", 2, today.Add(time.Hour), rec))
	require.True(t, realmDays(t, db, "c")["2026-12-10"].NeedsRollup)
	require.False(t, realmDays(t, db, "c")["2026-12-10"].Complete)
	require.NoError(t, database.RollupRealmUsage(db, "c", now, 7))
	days = realmDays(t, db, "c")
	require.True(t, days["2026-12-10"].Complete)
	require.Zero(t, days["2026-12-10"].PendingHeights)

	// Marking a height already done pending changes nothing.
	require.NoError(t, database.MarkRealmUsageBlockPending(db, "c", 2, today.Add(time.Hour)))
	require.False(t, realmUsageDayNeedsRollup(t, db, "c", "2026-12-10"))
}

func realmUsageDayNeedsRollup(t *testing.T, db *gorm.DB, chainID, day string) bool {
	t.Helper()
	return realmDays(t, db, chainID)[day].NeedsRollup
}

// TestPruneRealmUsage_SealsDays: the prune seals the days before the raw
// cutoff; a pending height dropped unresolved and a queued day sealed before
// its rollup make the day partial; a sealed day is never rebuilt, even after
// the raw retention is raised and a late block comes.
func TestPruneRealmUsage_SealsDays(t *testing.T) {
	db := testoutils.NewTestDB(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	day := func(n int) time.Time { return utcDay(now).AddDate(0, 0, -n) }
	rec := database.RealmUsageRecords{Msgs: []database.RealmMsg{callRow(0, 0, "gno.land/r/a", "F", "g1a", true, 1, 1)}}
	ret := database.RealmUsageRetention{RawDays: 7, DetailDays: 90, DailyDays: 400}

	require.NoError(t, database.StoreRealmUsageBlock(db, "c", 1, day(9).Add(time.Hour), rec))   // rolled up, then sealed
	require.NoError(t, database.StoreRealmUsageBlock(db, "c", 2, day(5).Add(time.Hour), rec))   // inside the window
	require.NoError(t, database.MarkRealmUsageBlockPending(db, "c", 3, day(8).Add(time.Hour))) // dropped unresolved
	require.NoError(t, database.RollupRealmUsage(db, "c", now.AddDate(0, 0, -3), 7))
	require.NoError(t, database.StoreRealmUsageBlock(db, "c", 4, day(10).Add(time.Hour), rec)) // queued, never rolled up

	_, err := database.PruneRealmUsage(db, "c", ret, now)
	require.NoError(t, err)
	days := realmDays(t, db, "c")
	d := func(n int) database.RealmUsageDay { return days[day(n).Format("2006-01-02")] }
	require.True(t, d(9).Sealed)
	require.True(t, d(9).Complete)
	require.False(t, d(9).Partial)
	require.True(t, d(8).Sealed)
	require.True(t, d(8).Partial)
	require.False(t, d(8).Complete)
	require.True(t, d(10).Sealed)
	require.True(t, d(10).Partial)
	require.False(t, d(10).NeedsRollup)
	require.False(t, d(5).Sealed)
	require.Equal(t, int64(1), dailyByRealm(t, db, "c", day(9))["gno.land/r/a"].Calls)

	// Raw retention raised to 30 days, then a late block of the sealed day:
	// stored, the day becomes partial, its daily rows stay.
	require.NoError(t, database.StoreRealmUsageBlock(db, "c", 5, day(9).Add(2*time.Hour), rec))
	require.NoError(t, database.RollupRealmUsage(db, "c", now, 30))
	require.Equal(t, int64(1), dailyByRealm(t, db, "c", day(9))["gno.land/r/a"].Calls)
	days = realmDays(t, db, "c")
	require.True(t, d(9).Partial)
	require.False(t, d(9).NeedsRollup)
	require.False(t, d(9).Complete)

	// Day rows go with the daily retention.
	_, err = database.PruneRealmUsage(db, "c", database.RealmUsageRetention{RawDays: 3, DetailDays: 4, DailyDays: 6}, now)
	require.NoError(t, err)
	for k := range realmDays(t, db, "c") {
		require.GreaterOrEqual(t, k, day(6).Format("2006-01-02"))
	}
}

func TestRealmUsageChainEnableDisable(t *testing.T) {
	db := testoutils.NewTestDB(t)
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	row, err := database.GetRealmUsageChain(db, "c")
	require.NoError(t, err)
	require.Nil(t, row)

	row, err = database.EnableRealmUsageChain(db, "c", 100, t0)
	require.NoError(t, err)
	require.Equal(t, int64(100), row.EnabledHeight)
	// Enabled again: unchanged.
	row, err = database.EnableRealmUsageChain(db, "c", 150, t0.Add(time.Hour))
	require.NoError(t, err)
	require.Equal(t, int64(100), row.EnabledHeight)

	require.NoError(t, database.DisableRealmUsageChain(db, "c", 200, t0.AddDate(0, 0, 2)))
	require.NoError(t, database.DisableRealmUsageChain(db, "c", 250, t0.AddDate(0, 0, 3))) // already off
	row, err = database.GetRealmUsageChain(db, "c")
	require.NoError(t, err)
	require.Equal(t, int64(200), *row.DisabledHeight)

	row, err = database.EnableRealmUsageChain(db, "c", 300, t0.AddDate(0, 0, 4))
	require.NoError(t, err)
	require.Equal(t, int64(300), row.EnabledHeight)
	require.Nil(t, row.DisabledAt)
	require.True(t, row.FirstEnabledAt.Equal(t0))

	// Partial: the first enable day, and every day from the disable to the
	// enable again (12-03 to 12-05). 12-02 was fully counted: no row.
	days := realmDays(t, db, "c")
	require.Len(t, days, 4)
	for _, k := range []string{"2026-12-01", "2026-12-03", "2026-12-04", "2026-12-05"} {
		require.True(t, days[k].Partial, k)
	}
	require.NoError(t, database.DisableRealmUsageChain(db, "never-enabled", 1, t0))
	row, err = database.GetRealmUsageChain(db, "never-enabled")
	require.NoError(t, err)
	require.Nil(t, row)
}

func TestListRealmUsagePending(t *testing.T) {
	db := testoutils.NewTestDB(t)
	now := time.Now().UTC()
	require.NoError(t, database.MarkRealmUsageBlockPending(db, "c", 3, now))
	require.NoError(t, database.MarkRealmUsageBlockPending(db, "c", 1, now.AddDate(0, 0, -10)))
	require.NoError(t, database.MarkRealmUsageBlockPending(db, "c", 2, now))
	require.NoError(t, database.MarkRealmUsageBlockPending(db, "other", 4, now))
	require.NoError(t, database.StoreRealmUsageBlock(db, "c", 5, now, database.RealmUsageRecords{}))
	rows, err := database.ListRealmUsagePending(db, "c", now.AddDate(0, 0, -7), 10)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, int64(2), rows[0].Height)
	require.Equal(t, int64(3), rows[1].Height)
	rows, err = database.ListRealmUsagePending(db, "c", now.AddDate(0, 0, -7), 1)
	require.NoError(t, err)
	require.Len(t, rows, 1)
}

func TestPurgeChainAllData_RealmUsageState(t *testing.T) {
	db := testoutils.NewTestDB(t)
	now := time.Now().UTC()
	for _, chain := range []string{"gnoland-1", "other"} {
		_, err := database.EnableRealmUsageChain(db, chain, 1, now)
		require.NoError(t, err)
		require.NoError(t, database.SetAdminConfig(db, database.RealmUsageEnabledKey(chain), "true"))
	}
	require.NoError(t, database.PurgeChainAllData(db, "gnoland-1"))
	for _, table := range []string{"realm_usage_days", "realm_usage_chains"} {
		require.Zero(t, countRows(t, db, table, "gnoland-1"), table)
		require.Positive(t, countRows(t, db, table, "other"), table)
	}
	got, err := database.GetRealmUsageEnabledChains(db)
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"other": true}, got)
}
