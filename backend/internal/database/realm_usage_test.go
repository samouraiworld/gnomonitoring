package database_test

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

var realmUsageTables = []string{
	"realm_msgs", "realm_storage_events", "realm_usage_blocks",
	"realm_usage_daily", "realm_callers_daily", "realm_func_daily", "realm_packages",
}

// tableRows returns every row of a realm usage table for a chain, as text,
// in a stable order.
func tableRows(t *testing.T, db *gorm.DB, table, chainID string) []string {
	t.Helper()
	var rows []string
	require.NoError(t, db.Raw(`SELECT r::text FROM `+table+` r WHERE chain_id = ? ORDER BY 1`, chainID).Scan(&rows).Error)
	return rows
}

func allRealmRows(t *testing.T, db *gorm.DB, chainID string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, table := range realmUsageTables {
		out[table] = tableRows(t, db, table, chainID)
	}
	return out
}

func dailyByRealm(t *testing.T, db *gorm.DB, chainID string, day time.Time) map[string]database.RealmUsageDaily {
	t.Helper()
	var rows []database.RealmUsageDaily
	require.NoError(t, db.Where("chain_id = ? AND day = CAST(? AS date)", chainID, day.Format("2006-01-02")).Find(&rows).Error)
	out := map[string]database.RealmUsageDaily{}
	for _, r := range rows {
		out[r.PkgPath] = r
	}
	return out
}

func countRows(t *testing.T, db *gorm.DB, table, chainID string) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Raw(`SELECT COUNT(*) FROM `+table+` WHERE chain_id = ?`, chainID).Scan(&n).Error)
	return n
}

func utcDay(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func TestRealmUsageMigration_EmptyDB(t *testing.T) {
	db := testoutils.NewTestDB(t)

	wantKeys := map[string]string{
		"realm_msgs":           "chain_id,height,tx_index,msg_index",
		"realm_storage_events": "chain_id,height,tx_index,pkg_path",
		"realm_usage_blocks":   "chain_id,height",
		"realm_usage_daily":    "chain_id,day,pkg_path",
		"realm_callers_daily":  "chain_id,day,pkg_path,caller",
		"realm_func_daily":     "chain_id,day,pkg_path,func",
		"realm_packages":       "chain_id,pkg_path",
	}
	for table, want := range wantKeys {
		var key string
		require.NoError(t, db.Raw(`
			SELECT string_agg(a.attname, ',' ORDER BY k.ord)
			FROM pg_index i
			JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS k(attnum, ord) ON true
			JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
			WHERE i.indrelid = (current_schema() || '.' || ?)::regclass AND i.indisprimary`, table).Scan(&key).Error)
		require.Equal(t, want, key, "primary key of %s", table)
	}

	for _, idx := range []string{"idx_realm_usage_daily_chain_pkg_day", "idx_realm_callers_daily_chain_pkg_day", "idx_realm_func_daily_chain_pkg_day"} {
		var def string
		require.NoError(t, db.Raw(`SELECT indexdef FROM pg_indexes WHERE schemaname = current_schema() AND indexname = ?`, idx).Scan(&def).Error)
		require.Contains(t, def, "(chain_id, pkg_path, day)", idx)
	}
	for _, idx := range []string{"idx_realm_msgs_chain_time", "idx_realm_storage_events_chain_time", "idx_realm_usage_blocks_chain_time"} {
		var def string
		require.NoError(t, db.Raw(`SELECT indexdef FROM pg_indexes WHERE schemaname = current_schema() AND indexname = ?`, idx).Scan(&def).Error)
		require.Contains(t, def, "(chain_id, block_time)", idx)
	}

	var dayType string
	require.NoError(t, db.Raw(`SELECT data_type FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'realm_usage_daily' AND column_name = 'day'`).Scan(&dayType).Error)
	require.Equal(t, "date", dayType)
}

// schemaSnapshot describes every table, column, index and view of the test
// schema except the realm usage tables.
func schemaSnapshot(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	var out []string
	require.NoError(t, db.Raw(`
		SELECT 'col ' || table_name || '.' || column_name || ' ' || data_type || ' ' || is_nullable || ' ' || COALESCE(column_default, '')
		FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name NOT LIKE 'realm\_%'
		UNION ALL
		SELECT 'idx ' || indexname || ' ' || indexdef FROM pg_indexes
		WHERE schemaname = current_schema() AND tablename NOT LIKE 'realm\_%'
		UNION ALL
		SELECT 'view ' || viewname || ' ' || definition FROM pg_views WHERE schemaname = current_schema()
		ORDER BY 1`).Scan(&out).Error)
	require.NotEmpty(t, out)
	return out
}

func TestRealmUsageMigration_PreviousSchema(t *testing.T) {
	db := testoutils.NewTestDB(t)

	// Drop the realm usage tables: the schema is then the one of the release
	// before them, with FakeData rows in the existing tables.
	for _, table := range realmUsageTables {
		require.NoError(t, db.Exec(`DROP TABLE `+table).Error)
	}
	before := schemaSnapshot(t, db)
	var participations int64
	require.NoError(t, db.Raw(`SELECT COUNT(*) FROM daily_participations`).Scan(&participations).Error)
	require.Positive(t, participations)

	var schema string
	require.NoError(t, db.Raw(`SELECT current_schema()`).Scan(&schema).Error)
	again, err := database.InitDB(testoutils.DSN() + " search_path=" + schema)
	require.NoError(t, err)
	t.Cleanup(func() {
		if sqlDB, err := again.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})

	for _, table := range realmUsageTables {
		require.Zero(t, countRows(t, db, table, "gnoland-1"), table)
		var exists bool
		require.NoError(t, db.Raw(`SELECT to_regclass(current_schema() || '.' || ?) IS NOT NULL`, table).Scan(&exists).Error)
		require.True(t, exists, table)
	}
	require.Equal(t, before, schemaSnapshot(t, db), "existing tables, indexes or views changed")
	var after int64
	require.NoError(t, db.Raw(`SELECT COUNT(*) FROM daily_participations`).Scan(&after).Error)
	require.Equal(t, participations, after)

	// A third start, with realm usage rows present, changes neither the
	// schema nor the rows.
	rec := database.RealmUsageRecords{Msgs: []database.RealmMsg{callRow(0, 0, "gno.land/r/a", "F", "g1a", true, 1, 1)}}
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 1, time.Now(), rec))
	rows := allRealmRows(t, db, "gnoland-1")
	full := schemaSnapshot(t, db)
	third, err := database.InitDB(testoutils.DSN() + " search_path=" + schema)
	require.NoError(t, err)
	t.Cleanup(func() {
		if sqlDB, err := third.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	require.Equal(t, rows, allRealmRows(t, db, "gnoland-1"))
	require.Equal(t, full, schemaSnapshot(t, db))
}

// realmColumns describes every column of the raw realm usage tables.
func realmColumns(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	var out []string
	require.NoError(t, db.Raw(`
		SELECT table_name || '.' || column_name || ' ' || data_type || ' ' || is_nullable || ' ' || COALESCE(column_default, '')
		FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name IN ('realm_msgs', 'realm_storage_events')
		ORDER BY 1`).Scan(&out).Error)
	return out
}

// rawRowsWithoutSource returns the raw rows of a chain as JSON without
// their source column.
func rawRowsWithoutSource(t *testing.T, db *gorm.DB, chainID string) []string {
	t.Helper()
	var out []string
	require.NoError(t, db.Raw(`
		SELECT (to_jsonb(r) - 'source')::text FROM realm_msgs r WHERE chain_id = ?
		UNION ALL
		SELECT (to_jsonb(e) - 'source')::text FROM realm_storage_events e WHERE chain_id = ?
		ORDER BY 1`, chainID, chainID).Scan(&out).Error)
	return out
}

// TestRealmUsageMigration_SourceColumn: a database with realm usage rows
// from before the source column gets the column at start; its rows read
// "node" and are otherwise unchanged; a later start changes nothing.
func TestRealmUsageMigration_SourceColumn(t *testing.T) {
	db := testoutils.NewTestDB(t)
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	rec := database.RealmUsageRecords{
		Msgs:    []database.RealmMsg{callRow(0, 0, "gno.land/r/a", "F", "g1a", true, 10, 1), callRow(1, 0, "gno.land/r/b", "G", "g1b", false, 20, 2)},
		Storage: []database.RealmStorageEvent{{TxIndex: 0, PkgPath: "gno.land/r/a", BytesDelta: 100, DepositDeltaUgnot: 10000}},
	}
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 7, at, rec))
	newColumns := realmColumns(t, db)

	// The schema of the release before: no source column.
	for _, table := range []string{"realm_msgs", "realm_storage_events"} {
		require.NoError(t, db.Exec(`ALTER TABLE `+table+` DROP COLUMN source`).Error)
	}
	before := rawRowsWithoutSource(t, db, "gnoland-1")
	require.Len(t, before, 3)
	require.NotEqual(t, newColumns, realmColumns(t, db))

	var schema string
	require.NoError(t, db.Raw(`SELECT current_schema()`).Scan(&schema).Error)
	start := func() {
		again, err := database.InitDB(testoutils.DSN() + " search_path=" + schema)
		require.NoError(t, err)
		if sqlDB, err := again.DB(); err == nil {
			_ = sqlDB.Close()
		}
	}
	start()
	require.Equal(t, newColumns, realmColumns(t, db), "same columns as a new database")
	require.Equal(t, before, rawRowsWithoutSource(t, db, "gnoland-1"))
	var notNode int64
	require.NoError(t, db.Raw(`SELECT
		(SELECT COUNT(*) FROM realm_msgs WHERE source <> 'node') +
		(SELECT COUNT(*) FROM realm_storage_events WHERE source <> 'node')`).Scan(&notNode).Error)
	require.Zero(t, notNode)

	start()
	require.Equal(t, newColumns, realmColumns(t, db))
	require.Equal(t, before, rawRowsWithoutSource(t, db, "gnoland-1"))
}

// callRow is a realm_msgs row of one MsgCall; StoreRealmUsageBlock sets its
// chain, height and time.
func callRow(tx, msg int, realm, fn, caller string, success bool, gas, fee int64) database.RealmMsg {
	return database.RealmMsg{
		TxIndex: tx, MsgIndex: msg, MsgType: database.RealmMsgTypeCall, PkgPath: realm, Func: fn, Caller: caller,
		Success: success, GasUsedShare: gas, FeeUgnot: fee,
	}
}

func TestStoreRealmUsageBlock_PendingThenDone(t *testing.T) {
	db := testoutils.NewTestDB(t)
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	require.NoError(t, database.MarkRealmUsageBlockPending(db, "gnoland-1", 20, at))
	require.NoError(t, database.MarkRealmUsageBlockPending(db, "gnoland-1", 20, at))
	status := func() string {
		var s string
		require.NoError(t, db.Raw(`SELECT status FROM realm_usage_blocks WHERE chain_id = ? AND height = ?`, "gnoland-1", 20).Scan(&s).Error)
		return s
	}
	require.Equal(t, database.RealmUsageBlockPending, status())

	rec := database.RealmUsageRecords{Msgs: []database.RealmMsg{callRow(0, 0, "gno.land/r/demo/counter", "Incr", "g1a", true, 5, 1)}}
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 20, at, rec))
	require.Equal(t, database.RealmUsageBlockDone, status())
	require.Equal(t, int64(1), countRows(t, db, "realm_usage_blocks", "gnoland-1"))

	// Marking a stored height pending again does not downgrade it.
	require.NoError(t, database.MarkRealmUsageBlockPending(db, "gnoland-1", 20, at))
	require.Equal(t, database.RealmUsageBlockDone, status())
}

func TestStoreRealmUsageBlock_IdempotentAndSetsKeys(t *testing.T) {
	db := testoutils.NewTestDB(t)
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.FixedZone("UTC+2", 2*3600))
	rec := database.RealmUsageRecords{
		// ChainID, Height and BlockTime given by the caller are overwritten.
		Msgs: []database.RealmMsg{
			{ChainID: "wrong", Height: 999, TxIndex: 0, MsgIndex: 0, MsgType: database.RealmMsgTypeCall, PkgPath: "gno.land/r/a", Func: "F", Caller: "g1a", Success: true, GasUsedShare: 3},
			{TxIndex: 0, MsgIndex: 1, MsgType: "send"},
		},
		Storage:  []database.RealmStorageEvent{{ChainID: "wrong", TxIndex: 0, PkgPath: "gno.land/r/a", BytesDelta: 10, DepositDeltaUgnot: 1000}},
		Packages: []database.RealmPackageChange{{PkgPath: "gno.land/p/demo/x", Change: database.RealmPackageAdded, Creator: "g1a", FileCount: 2, SourceBytes: 99}},
	}
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 30, at, rec))
	first := allRealmRows(t, db, "gnoland-1")
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 30, at, rec))
	require.Equal(t, first, allRealmRows(t, db, "gnoland-1"))

	var msgs []database.RealmMsg
	require.NoError(t, db.Where("chain_id = ?", "gnoland-1").Order("msg_index").Find(&msgs).Error)
	require.Len(t, msgs, 2)
	require.Equal(t, int64(30), msgs[0].Height)
	require.True(t, msgs[0].BlockTime.Equal(at))
	require.Zero(t, countRows(t, db, "realm_msgs", "wrong"))
	require.Zero(t, countRows(t, db, "realm_storage_events", "wrong"))

	var pkg database.RealmPackage
	require.NoError(t, db.Where("chain_id = ? AND pkg_path = ?", "gnoland-1", "gno.land/p/demo/x").First(&pkg).Error)
	require.Equal(t, "p", pkg.Kind)
	require.Equal(t, int64(30), *pkg.SubmittedHeight)
}

func TestStoreRealmUsageBlock_RejectsBadInput(t *testing.T) {
	db := testoutils.NewTestDB(t)
	at := time.Now()
	require.Error(t, database.StoreRealmUsageBlock(db, "", 1, at, database.RealmUsageRecords{}))
	require.Error(t, database.StoreRealmUsageBlock(db, "gnoland-1", 0, at, database.RealmUsageRecords{}))
	require.Error(t, database.MarkRealmUsageBlockPending(db, "", 1, at))
	require.Error(t, database.MarkRealmUsageBlockPending(db, "gnoland-1", 0, at))

	// An unknown package change fails the whole block: nothing is stored.
	bad := database.RealmUsageRecords{
		Msgs:     []database.RealmMsg{callRow(0, 0, "gno.land/r/a", "F", "g1a", true, 1, 1)},
		Packages: []database.RealmPackageChange{{PkgPath: "gno.land/r/a", Change: "renamed"}},
	}
	require.Error(t, database.StoreRealmUsageBlock(db, "gnoland-1", 5, at, bad))
	for _, table := range realmUsageTables {
		require.Zero(t, countRows(t, db, table, "gnoland-1"), table)
	}
}

func TestRollupRealmUsage_DistinctCallers(t *testing.T) {
	db := testoutils.NewTestDB(t)
	now := time.Now().UTC()
	day := utcDay(now)
	const realm = "gno.land/r/demo/counter"

	blocks := []database.RealmUsageRecords{
		{Msgs: []database.RealmMsg{
			callRow(0, 0, realm, "Incr", "g1alice", true, 10, 1),
			callRow(1, 0, realm, "Incr", "g1bob", false, 10, 1),
		}},
		{Msgs: []database.RealmMsg{
			callRow(0, 0, realm, "Reset", "g1alice", true, 10, 1),
			callRow(1, 0, realm, "Incr", "g1carol", true, 10, 0),
			// A run by alice on the pseudo-realm "run": not a caller of realm.
			{TxIndex: 2, MsgIndex: 0, MsgType: database.RealmMsgTypeRun, PkgPath: "run", Caller: "g1alice", Success: true, GasUsedShare: 7},
		}},
	}
	for i, rec := range blocks {
		require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", int64(10+i), day.Add(time.Duration(i)*time.Hour), rec))
	}
	require.NoError(t, database.RollupRealmUsage(db, "gnoland-1", now, 7))

	daily := dailyByRealm(t, db, "gnoland-1", day)
	got := daily[realm]
	require.Equal(t, int64(4), got.Calls)
	require.Equal(t, int64(1), got.CallsFailed)
	require.Equal(t, int64(3), got.DistinctCallers)
	require.Equal(t, int64(40), got.GasUsed)
	require.Equal(t, int64(3), got.FeesUgnot)
	require.Equal(t, int64(1), daily["run"].Calls)
	require.Equal(t, int64(1), daily["run"].DistinctCallers)

	var aliceCalls int64
	require.NoError(t, db.Raw(`SELECT calls FROM realm_callers_daily WHERE chain_id = ? AND pkg_path = ? AND caller = ?`, "gnoland-1", realm, "g1alice").Scan(&aliceCalls).Error)
	require.Equal(t, int64(2), aliceCalls)

	type funcRow struct {
		Func     string
		Calls    int64
		Failures int64
	}
	var funcs []funcRow
	require.NoError(t, db.Raw(`SELECT func, calls, failures FROM realm_func_daily WHERE chain_id = ? ORDER BY func`, "gnoland-1").Scan(&funcs).Error)
	require.Equal(t, []funcRow{{"Incr", 3, 1}, {"Reset", 1, 0}}, funcs)
}

func TestRollupRealmUsage_DaysWithStoredBlocks(t *testing.T) {
	db := testoutils.NewTestDB(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	today := utcDay(now)
	day := func(n int) time.Time { return today.AddDate(0, 0, -n) }
	const realm = "gno.land/r/demo/counter"

	rec := database.RealmUsageRecords{Msgs: []database.RealmMsg{callRow(0, 0, realm, "Incr", "g1alice", true, 5, 0)}}
	// Last microsecond of yesterday and first instant of today.
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 1, today.Add(-time.Microsecond), rec))
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 2, today, rec))
	// A block of 6 days ago stored late: rolled up.
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 3, day(6).Add(time.Hour), rec))
	// A pending height queues its day too: the rollup records it as pending.
	require.NoError(t, database.MarkRealmUsageBlockPending(db, "gnoland-1", 4, day(3).Add(time.Hour)))

	// Days not queued keep their daily rows, as after their raw rows were
	// pruned (or the raw retention was raised): 9 days ago. A queued day is
	// rebuilt: a realm with no raw rows that day loses its row, also on the
	// pending-only day.
	require.NoError(t, db.Create(&database.RealmUsageDaily{ChainID: "gnoland-1", Day: day(9), PkgPath: realm, Calls: 99}).Error)
	require.NoError(t, db.Create(&database.RealmUsageDaily{ChainID: "gnoland-1", Day: day(3), PkgPath: realm, Calls: 42}).Error)
	require.NoError(t, db.Create(&database.RealmUsageDaily{ChainID: "gnoland-1", Day: day(1), PkgPath: "gno.land/r/demo/stale", Calls: 7}).Error)

	require.NoError(t, database.RollupRealmUsage(db, "gnoland-1", now, 7))

	require.Equal(t, int64(1), dailyByRealm(t, db, "gnoland-1", today)[realm].Calls)
	y := dailyByRealm(t, db, "gnoland-1", day(1))
	require.Equal(t, int64(1), y[realm].Calls)
	require.NotContains(t, y, "gno.land/r/demo/stale")
	require.Equal(t, int64(1), dailyByRealm(t, db, "gnoland-1", day(6))[realm].Calls)
	require.NotContains(t, dailyByRealm(t, db, "gnoland-1", day(3)), realm)
	require.Equal(t, int64(99), dailyByRealm(t, db, "gnoland-1", day(9))[realm].Calls)
	states, err := database.GetRealmUsageDays(db, "gnoland-1", day(6), today)
	require.NoError(t, err)
	byDay := map[string]database.RealmUsageDay{}
	for _, s := range states {
		byDay[s.Day.Format("2006-01-02")] = s
	}
	require.Len(t, byDay, 4)
	require.Equal(t, int64(1), byDay[day(3).Format("2006-01-02")].PendingHeights)
	require.False(t, byDay[day(3).Format("2006-01-02")].Complete)
	require.False(t, byDay[day(3).Format("2006-01-02")].NeedsRollup)
	// Day 6 has a stored block but no participation row: not complete.
	require.False(t, byDay[day(6).Format("2006-01-02")].Complete)
	require.False(t, byDay[day(6).Format("2006-01-02")].NeedsRollup)
	// Today is not settled: rolled up, still queued, not complete.
	require.False(t, byDay[today.Format("2006-01-02")].Complete)
	require.True(t, byDay[today.Format("2006-01-02")].NeedsRollup)

	// A late block of a day before the raw cutoff (12-03) is not rolled up:
	// that day's daily rows stay as they were, and the prune drops the block.
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 6, day(9).Add(time.Hour), rec))
	require.NoError(t, database.RollupRealmUsage(db, "gnoland-1", now, 7))
	require.Equal(t, int64(99), dailyByRealm(t, db, "gnoland-1", day(9))[realm].Calls)

	// A block dated after today (clock skew) is not rolled up yet.
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 5, today.AddDate(0, 0, 1), rec))
	require.NoError(t, database.RollupRealmUsage(db, "gnoland-1", now, 7))
	require.Empty(t, dailyByRealm(t, db, "gnoland-1", today.AddDate(0, 0, 1)))
}

func TestStoreRealmUsageBlock_HostileText(t *testing.T) {
	db := testoutils.NewTestDB(t)
	now := time.Now().UTC()
	long := strings.Repeat("ab\u00e9", 4000) // 16 kB, multi-byte runes
	rec := database.RealmUsageRecords{
		Msgs: []database.RealmMsg{
			callRow(0, 0, "gno.land/r/nul\x00path", "F\x00", "g1a", false, 1, 1),
			callRow(1, 0, "gno.land/r/bad\xff\xfeutf8", "G", "g1b", false, 1, 1),
			callRow(2, 0, "gno.land/r/"+long, long, long, false, 1<<62, -5),
		},
		Storage:  []database.RealmStorageEvent{{TxIndex: 2, PkgPath: long, BytesDelta: -(1 << 62)}},
		Packages: []database.RealmPackageChange{{PkgPath: "gno.land/r/x\x00" + long, Change: database.RealmPackageEnabled}},
	}
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 1, now, rec))
	require.NoError(t, database.RollupRealmUsage(db, "gnoland-1", now, 7))

	var paths []string
	require.NoError(t, db.Raw(`SELECT pkg_path FROM realm_usage_daily WHERE chain_id = ? ORDER BY pkg_path`, "gnoland-1").Scan(&paths).Error)
	require.Len(t, paths, 4)
	for _, p := range paths {
		require.True(t, utf8.ValidString(p))
		require.NotContains(t, p, "\x00")
		require.LessOrEqual(t, len(p), 512)
	}
	var nul int
	for _, p := range paths {
		if strings.HasPrefix(p, "gno.land/r/nulpath#") {
			nul++
		}
	}
	require.Equal(t, 1, nul, "NUL removed, hash suffix added: %v", paths)

	// Two different long paths with the same 600-byte prefix stay distinct.
	prefix := "gno.land/r/" + strings.Repeat("x", 600)
	twins := database.RealmUsageRecords{Storage: []database.RealmStorageEvent{
		{TxIndex: 0, PkgPath: prefix + "A", BytesDelta: 1},
		{TxIndex: 0, PkgPath: prefix + "B", BytesDelta: 2},
	}}
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 2, now, twins))
	var n int64
	require.NoError(t, db.Raw(`SELECT COUNT(*) FROM realm_storage_events WHERE chain_id = ? AND height = 2`, "gnoland-1").Scan(&n).Error)
	require.Equal(t, int64(2), n)

	var gas, fees, bytes int64
	require.NoError(t, db.Raw(`SELECT SUM(gas_used), SUM(fees_ugnot), SUM(storage_bytes_delta) FROM realm_usage_daily WHERE chain_id = ?`, "gnoland-1").Row().Scan(&gas, &fees, &bytes))
	require.Equal(t, int64(2+1_000_000_000_000), gas)
	require.Equal(t, int64(2), fees)
	require.Equal(t, int64(-1_000_000_000_000), bytes)
}

func TestStoreRealmUsageBlock_ReplayReplacesRows(t *testing.T) {
	db := testoutils.NewTestDB(t)
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	first := database.RealmUsageRecords{
		Msgs: []database.RealmMsg{
			callRow(0, 0, "gno.land/r/a", "F", "g1a", true, 1, 1),
			{TxIndex: 0, MsgIndex: 1, MsgType: "unknown"},
		},
		Storage: []database.RealmStorageEvent{{TxIndex: 0, PkgPath: "gno.land/r/a", BytesDelta: 5}},
	}
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 7, at, first))
	// Decoded again (a decoder fix): the second message is now a call, the
	// storage row is gone. The height holds exactly the new rows.
	second := database.RealmUsageRecords{Msgs: []database.RealmMsg{
		callRow(0, 0, "gno.land/r/a", "F", "g1a", true, 1, 1),
		callRow(0, 1, "gno.land/r/b", "G", "g1a", true, 1, 1),
	}}
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 7, at, second))
	var types []string
	require.NoError(t, db.Raw(`SELECT msg_type FROM realm_msgs WHERE chain_id = ? AND height = 7 ORDER BY msg_index`, "gnoland-1").Scan(&types).Error)
	require.Equal(t, []string{"call", "call"}, types)
	require.Zero(t, countRows(t, db, "realm_storage_events", "gnoland-1"))

	require.Error(t, database.StoreRealmUsageBlock(db, "gnoland-1", 8, time.Time{}, first))
	require.Error(t, database.MarkRealmUsageBlockPending(db, "gnoland-1", 8, time.Time{}))
	require.Error(t, database.StoreRealmUsageBlock(db, "gnoland-1", 8, time.Date(30000, 1, 1, 0, 0, 0, 0, time.UTC), first))

	// Pending then done with another time: the block row takes the time of
	// the raw rows, so its day is rolled up and pruned with them.
	require.NoError(t, database.MarkRealmUsageBlockPending(db, "gnoland-1", 9, at.Add(-time.Hour)))
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 9, at, first))
	var block database.RealmUsageBlock
	require.NoError(t, db.Where("chain_id = ? AND height = ?", "gnoland-1", 9).First(&block).Error)
	require.True(t, block.BlockTime.Equal(at))
	require.Equal(t, database.RealmUsageBlockDone, block.Status)
}

func TestStoreRealmUsageBlock_LookalikeTextStaysDistinct(t *testing.T) {
	db := testoutils.NewTestDB(t)
	now := time.Now().UTC()
	nul := "gno.land/r/x\x00evil"
	store := func(h int64, path string) {
		rec := database.RealmUsageRecords{Msgs: []database.RealmMsg{callRow(0, 0, path, "F", "g1a", true, 1, 1)}}
		require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", h, now, rec))
	}
	store(1, nul)
	var cleaned string
	require.NoError(t, db.Raw(`SELECT pkg_path FROM realm_msgs WHERE chain_id = ? AND height = 1`, "gnoland-1").Scan(&cleaned).Error)
	// A valid path built to equal the cleaned one gets its own hash.
	store(2, cleaned)
	require.NoError(t, database.RollupRealmUsage(db, "gnoland-1", now, 7))
	require.Len(t, dailyByRealm(t, db, "gnoland-1", utcDay(now)), 2)
}

func TestPurgeChainAllData_RealmUsage(t *testing.T) {
	db := testoutils.NewTestDB(t)
	now := time.Now().UTC()
	rec := database.RealmUsageRecords{
		Msgs:     []database.RealmMsg{callRow(0, 0, "gno.land/r/a", "F", "g1a", true, 1, 1)},
		Storage:  []database.RealmStorageEvent{{TxIndex: 0, PkgPath: "gno.land/r/a", BytesDelta: 1}},
		Packages: []database.RealmPackageChange{{PkgPath: "gno.land/r/a", Change: database.RealmPackageEnabled}},
	}
	for _, chain := range []string{"gnoland-1", "other"} {
		require.NoError(t, database.StoreRealmUsageBlock(db, chain, 1, now, rec))
		require.NoError(t, database.RollupRealmUsage(db, chain, now, 7))
	}
	require.NoError(t, database.PurgeChainAllData(db, "gnoland-1"))
	for _, table := range realmUsageTables {
		require.Zero(t, countRows(t, db, table, "gnoland-1"), table)
		require.Positive(t, countRows(t, db, table, "other"), table)
	}
}

func TestStoreRealmUsageBlock_PackageHeightsOrderIndependent(t *testing.T) {
	db := testoutils.NewTestDB(t)
	at := time.Now()
	const path = "gno.land/r/demo/pkg"
	add := func(creator string) database.RealmUsageRecords {
		return database.RealmUsageRecords{Packages: []database.RealmPackageChange{{PkgPath: path, Change: database.RealmPackageAdded, Creator: creator, FileCount: 1, SourceBytes: 10}}}
	}
	enable := database.RealmUsageRecords{Packages: []database.RealmPackageChange{{PkgPath: path, Change: database.RealmPackageEnabled}}}

	// Newer blocks first, then the older ones (a backfill).
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 20, at, enable))
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 15, at, add("g1new")))
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 12, at, enable))
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 10, at, add("g1old")))

	var p database.RealmPackage
	require.NoError(t, db.Where("chain_id = ? AND pkg_path = ?", "gnoland-1", path).First(&p).Error)
	require.Equal(t, int64(15), *p.SubmittedHeight)
	require.Equal(t, "g1new", p.Creator)
	require.Equal(t, int64(20), *p.EnabledHeight)
	require.Equal(t, "r", p.Kind)
}

func TestStoreRealmUsageBlock_ManyMessages(t *testing.T) {
	db := testoutils.NewTestDB(t)
	at := time.Now().UTC()
	// More than one insert batch (1000 rows), stored twice.
	var rec database.RealmUsageRecords
	for i := 0; i < 2500; i++ {
		rec.Msgs = append(rec.Msgs, callRow(i, 0, "gno.land/r/a", "F", fmt.Sprintf("g1c%d", i), true, 1, 1))
	}
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 1, at, rec))
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 1, at, rec))
	require.Equal(t, int64(2500), countRows(t, db, "realm_msgs", "gnoland-1"))
	require.NoError(t, database.RollupRealmUsage(db, "gnoland-1", at, 7))
	require.Equal(t, int64(2500), dailyByRealm(t, db, "gnoland-1", utcDay(at))["gno.land/r/a"].DistinctCallers)
}

func TestPruneRealmUsage_Boundaries(t *testing.T) {
	db := testoutils.NewTestDB(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	today := utcDay(now)
	r := database.RealmUsageRetention{RawDays: 7, DetailDays: 90, DailyDays: 400}
	// Raw rows go by whole UTC days: the cutoff is 2026-12-03 00:00.
	rawCutoff := today.AddDate(0, 0, -7)

	insertRaw := func(h int64, at time.Time) {
		require.NoError(t, db.Create(&database.RealmMsg{ChainID: "gnoland-1", Height: h, BlockTime: at, MsgType: "call", PkgPath: "gno.land/r/x"}).Error)
		require.NoError(t, db.Create(&database.RealmStorageEvent{ChainID: "gnoland-1", Height: h, PkgPath: "gno.land/r/x", BlockTime: at}).Error)
		require.NoError(t, db.Create(&database.RealmUsageBlock{ChainID: "gnoland-1", Height: h, BlockTime: at, Status: database.RealmUsageBlockDone}).Error)
	}
	insertRaw(1, rawCutoff.Add(-time.Second)) // pruned
	insertRaw(2, rawCutoff)                   // kept: first instant of the day
	insertRaw(3, rawCutoff.Add(23*time.Hour)) // kept: same day, past now minus 7 days

	insertDaily := func(daysAgo int) {
		d := today.AddDate(0, 0, -daysAgo)
		require.NoError(t, db.Create(&database.RealmUsageDaily{ChainID: "gnoland-1", Day: d, PkgPath: "gno.land/r/x"}).Error)
		require.NoError(t, db.Create(&database.RealmCallerDaily{ChainID: "gnoland-1", Day: d, PkgPath: "gno.land/r/x", Caller: "g1a"}).Error)
		require.NoError(t, db.Create(&database.RealmFuncDaily{ChainID: "gnoland-1", Day: d, PkgPath: "gno.land/r/x", Func: "F"}).Error)
	}
	for _, d := range []int{90, 91, 400, 401} {
		insertDaily(d)
	}
	require.NoError(t, db.Create(&database.RealmPackage{ChainID: "gnoland-1", PkgPath: "gno.land/r/x", Kind: "r"}).Error)

	pruned, err := database.PruneRealmUsage(db, "gnoland-1", r, now)
	require.NoError(t, err)
	// Raw: 3 tables x 1 row. Detail: 2 tables x (91, 400, 401). Daily: 401.
	require.Equal(t, int64(3+2*3+1), pruned)

	heights := func(table string) []int64 {
		var hs []int64
		require.NoError(t, db.Raw(`SELECT height FROM `+table+` WHERE chain_id = ? ORDER BY height`, "gnoland-1").Scan(&hs).Error)
		return hs
	}
	for _, table := range []string{"realm_msgs", "realm_storage_events", "realm_usage_blocks"} {
		require.Equal(t, []int64{2, 3}, heights(table), table)
	}
	days := func(table string) []string {
		var ds []string
		require.NoError(t, db.Raw(`SELECT day::text FROM `+table+` WHERE chain_id = ? ORDER BY day DESC`, "gnoland-1").Scan(&ds).Error)
		return ds
	}
	ago := func(n int) string { return today.AddDate(0, 0, -n).Format("2006-01-02") }
	require.Equal(t, []string{ago(90)}, days("realm_callers_daily"))
	require.Equal(t, []string{ago(90)}, days("realm_func_daily"))
	require.Equal(t, []string{ago(90), ago(91), ago(400)}, days("realm_usage_daily"))
	require.Equal(t, int64(1), countRows(t, db, "realm_packages", "gnoland-1"))

	for _, bad := range []database.RealmUsageRetention{
		{RawDays: 0, DetailDays: 90, DailyDays: 400},
		{RawDays: 91, DetailDays: 92, DailyDays: 400},
		{RawDays: 7, DetailDays: 7, DailyDays: 400},
		// Past the cap the cutoff would overflow: refused, nothing deleted.
		{RawDays: 7, DetailDays: 90, DailyDays: 1_000_000_000},
	} {
		_, err = database.PruneRealmUsage(db, "gnoland-1", bad, now)
		require.Error(t, err, "%+v", bad)
	}
	require.Equal(t, []int64{2, 3}, heights("realm_msgs"))
}

func TestPruneRealmUsage_Batches(t *testing.T) {
	db := testoutils.NewTestDB(t)
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -30)

	// 25 000 old messages: three DELETE batches of at most 10 000.
	require.NoError(t, db.Exec(`
		INSERT INTO realm_msgs (chain_id, height, tx_index, msg_index, block_time, msg_type, pkg_path, func, caller,
		                        success, gas_used_share, gas_estimated, fee_ugnot, error_kind)
		SELECT 'gnoland-1', g, 0, 0, ?, 'call', 'gno.land/r/x', 'F', 'g1a', true, 1, false, 0, ''
		FROM generate_series(1, 25000) AS g`, old).Error)
	require.NoError(t, db.Create(&database.RealmMsg{ChainID: "gnoland-1", Height: 30000, BlockTime: now, MsgType: "call"}).Error)

	pruned, err := database.PruneRealmUsage(db, "gnoland-1", database.RealmUsageRetention{RawDays: 7, DetailDays: 90, DailyDays: 400}, now)
	require.NoError(t, err)
	require.Equal(t, int64(25000), pruned)
	require.Equal(t, int64(1), countRows(t, db, "realm_msgs", "gnoland-1"))
}

// Sums past the bigint range saturate instead of failing the day.
func TestRollupRealmUsage_SaturatesSums(t *testing.T) {
	db := testoutils.NewTestDB(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	today := utcDay(now)
	rec := database.RealmUsageRecords{Msgs: []database.RealmMsg{callRow(0, 0, "gno.land/r/a", "F", "g1a", true, 1, 1)}}
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 1, today.AddDate(0, 0, -2), rec))
	require.NoError(t, database.StoreRealmUsageBlock(db, "gnoland-1", 2, today, rec))
	// Rows written by another path, past the store's clamp.
	require.NoError(t, db.Exec(`
		INSERT INTO realm_msgs (chain_id, height, tx_index, msg_index, block_time, msg_type, pkg_path, func, caller,
		                        success, gas_used_share, gas_estimated, fee_ugnot, error_kind)
		SELECT 'gnoland-1', 1, g, 0, ?, 'call', 'gno.land/r/a', 'F', 'g1a', true, 4000000000000000000, false, 0, ''
		FROM generate_series(1, 3) AS g`, today.AddDate(0, 0, -2)).Error)

	require.NoError(t, database.RollupRealmUsage(db, "gnoland-1", now, 7))
	require.Equal(t, int64(9223372036854775807), dailyByRealm(t, db, "gnoland-1", today.AddDate(0, 0, -2))["gno.land/r/a"].GasUsed)
	require.Equal(t, int64(1), dailyByRealm(t, db, "gnoland-1", today)["gno.land/r/a"].Calls)
}
