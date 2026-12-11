package database_test

import (
	"testing"
	"time"

	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const (
	readRealmA = "gno.land/r/demo/a"
	readRealmB = "gno.land/r/demo/b"
	readRealmC = "gno.land/r/demo/c"
	readRealmN = "gno.land/r/demo/new"
)

// readNow is the read time of these tests: yesterday is 2026-12-10, today
// 2026-12-11.
var readNow = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

// seedRealmRead stores three blocks on chainID (one yesterday, two today)
// and one on another chain, then rolls them up.
func seedRealmRead(t *testing.T, db *gorm.DB, chainID string) {
	t.Helper()
	yesterday := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	today9 := time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC)
	today11 := time.Date(2026, 12, 11, 11, 15, 0, 0, time.UTC)

	fail := func(m database.RealmMsg, kind string) database.RealmMsg {
		m.Success, m.ErrorKind = false, kind
		return m
	}
	estimated := func(m database.RealmMsg) database.RealmMsg {
		m.GasEstimated = true
		return m
	}
	require.NoError(t, database.StoreRealmUsageBlock(db, chainID, 100, yesterday, database.RealmUsageRecords{
		Msgs: []database.RealmMsg{
			callRow(0, 0, readRealmA, "Incr", "g1alice", true, 100, 10),
			fail(callRow(1, 0, readRealmA, "Incr", "g1bob", false, 50, 5), "OutOfGasError"),
		},
		Storage: []database.RealmStorageEvent{{TxIndex: 0, PkgPath: readRealmA, BytesDelta: 30, DepositDeltaUgnot: 3}},
	}))
	require.NoError(t, database.StoreRealmUsageBlock(db, chainID, 200, today9, database.RealmUsageRecords{
		Msgs: []database.RealmMsg{
			// One transaction, two messages: gas split evenly (D6).
			estimated(callRow(0, 0, readRealmA, "Incr", "g1alice", true, 40, 4)),
			estimated(callRow(0, 1, readRealmB, "Get", "g1carol", true, 40, 4)),
			{TxIndex: 1, MsgIndex: 0, MsgType: database.RealmMsgTypeRun, PkgPath: database.RealmUsageRunRealm, Caller: "g1dave", Success: true, GasUsedShare: 7},
			// A bank send: no realm, still a transaction.
			{TxIndex: 2, MsgIndex: 0, MsgType: "send", Caller: "g1erin", Success: true, GasUsedShare: 5},
			fail(callRow(3, 0, readRealmB, "Get", "g1carol", false, 30, 3), "panic"),
		},
		// A write to C through another realm: storage only, no call.
		Storage:  []database.RealmStorageEvent{{TxIndex: 0, PkgPath: readRealmC, BytesDelta: 100, DepositDeltaUgnot: 10, Indirect: true}},
		Packages: []database.RealmPackageChange{{PkgPath: readRealmN, Change: database.RealmPackageAdded, Creator: "g1creator", FileCount: 2, SourceBytes: 900}},
	}))
	require.NoError(t, database.StoreRealmUsageBlock(db, chainID, 201, today11, database.RealmUsageRecords{
		Msgs:     []database.RealmMsg{callRow(0, 0, readRealmA, "Reset", "g1alice", true, 20, 0)},
		Packages: []database.RealmPackageChange{{PkgPath: readRealmN, Change: database.RealmPackageEnabled}},
	}))
	require.NoError(t, database.StoreRealmUsageBlock(db, "other-chain", 300, today9, database.RealmUsageRecords{
		Msgs:     []database.RealmMsg{callRow(0, 0, readRealmA, "Incr", "g1zed", true, 999, 99)},
		Packages: []database.RealmPackageChange{{PkgPath: "gno.land/r/other", Change: database.RealmPackageAdded, Creator: "g1zed"}},
	}))
	require.NoError(t, database.RollupRealmUsage(db, chainID, readNow, 7))
	require.NoError(t, database.RollupRealmUsage(db, "other-chain", readNow, 7))
}

func readDays(from, to string) database.RealmUsageRange {
	f, _ := time.Parse("2006-01-02", from)
	tt, _ := time.Parse("2006-01-02", to)
	return database.RealmUsageRange{From: f, To: tt}
}

func last24h() database.RealmUsageRange {
	return database.RealmUsageRange{From: readNow.Add(-24 * time.Hour), To: readNow, Raw: true}
}

func byPath(rows []database.RealmUsageTotals) map[string]database.RealmUsageTotals {
	out := map[string]database.RealmUsageTotals{}
	for _, r := range rows {
		out[r.PkgPath] = r
	}
	return out
}

func paths(rows []database.RealmUsageTotals) []string {
	out := []string{}
	for _, r := range rows {
		out = append(out, r.PkgPath)
	}
	return out
}

func TestRealmUsageRead_TopDaily(t *testing.T) {
	db := testoutils.NewTestDB(t)
	seedRealmRead(t, db, "read-chain")
	week := readDays("2026-12-05", "2026-12-12")

	rows, err := database.ListRealmUsageTop(db, "read-chain", week, "calls", 10)
	require.NoError(t, err)
	require.Equal(t, []string{readRealmA, readRealmB, "run", readRealmC}, paths(rows))
	a := byPath(rows)[readRealmA]
	require.Equal(t, database.RealmUsageTotals{
		PkgPath: readRealmA, Calls: 4, CallsFailed: 1,
		// alice called on both days: counted once.
		DistinctCallers: 2,
		GasUsed:         210, GasEstimated: 40, FeesUgnot: 19, StorageBytesDelta: 30, DepositDeltaUgnot: 3,
	}, a)
	c := byPath(rows)[readRealmC]
	require.Equal(t, int64(100), c.StorageBytesDelta)
	require.Equal(t, int64(1), c.IndirectWrites)
	require.Zero(t, c.Calls)

	rows, err = database.ListRealmUsageTop(db, "read-chain", week, "storage", 1)
	require.NoError(t, err)
	require.Equal(t, []string{readRealmC}, paths(rows))

	rows, err = database.ListRealmUsageTop(db, "read-chain", week, "failures", 2)
	require.NoError(t, err)
	require.Equal(t, []string{readRealmA, readRealmB}, paths(rows)) // tie on 1 failure: by path

	// Yesterday only.
	rows, err = database.ListRealmUsageTop(db, "read-chain", readDays("2026-12-10", "2026-12-11"), "calls", 10)
	require.NoError(t, err)
	require.Equal(t, []string{readRealmA}, paths(rows))
	require.Equal(t, int64(2), rows[0].Calls)

	// Chain scoping: the other chain sees only its own row.
	rows, err = database.ListRealmUsageTop(db, "other-chain", week, "gas", 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, int64(999), rows[0].GasUsed)

	rows, err = database.ListRealmUsageTop(db, "empty-chain", week, "calls", 10)
	require.NoError(t, err)
	require.NotNil(t, rows)
	require.Empty(t, rows)
}

func TestRealmUsageRead_TopRaw(t *testing.T) {
	db := testoutils.NewTestDB(t)
	seedRealmRead(t, db, "read-chain")

	// The last 24 hours leave yesterday's 10:00 block out.
	rows, err := database.ListRealmUsageTop(db, "read-chain", last24h(), "calls", 10)
	require.NoError(t, err)
	require.Equal(t, []string{readRealmA, readRealmB, "run", readRealmC}, paths(rows))
	got := byPath(rows)
	require.Equal(t, database.RealmUsageTotals{
		PkgPath: readRealmA, Calls: 2, DistinctCallers: 1, GasUsed: 60, GasEstimated: 40, FeesUgnot: 4,
	}, got[readRealmA])
	require.Equal(t, database.RealmUsageTotals{
		PkgPath: readRealmB, Calls: 2, CallsFailed: 1, DistinctCallers: 1, GasUsed: 70, GasEstimated: 40, FeesUgnot: 7,
	}, got[readRealmB])

	rows, err = database.ListRealmUsageTop(db, "read-chain", last24h(), "gas", 1)
	require.NoError(t, err)
	require.Equal(t, []string{readRealmB}, paths(rows))
}

// The raw and daily reads of the same whole day give the same totals: both
// follow the rollup's rules.
func TestRealmUsageRead_RawMatchesDaily(t *testing.T) {
	db := testoutils.NewTestDB(t)
	seedRealmRead(t, db, "read-chain")
	for _, day := range []string{"2026-12-10", "2026-12-11"} {
		from, _ := time.Parse("2006-01-02", day)
		to := from.AddDate(0, 0, 1)
		raw, err := database.ListRealmUsageTop(db, "read-chain", database.RealmUsageRange{From: from, To: to, Raw: true}, "calls", 50)
		require.NoError(t, err)
		daily, err := database.ListRealmUsageTop(db, "read-chain", database.RealmUsageRange{From: from, To: to}, "calls", 50)
		require.NoError(t, err)
		require.Equal(t, raw, daily, day)
	}
}

func TestRealmUsageRead_Realm(t *testing.T) {
	db := testoutils.NewTestDB(t)
	seedRealmRead(t, db, "read-chain")
	week := readDays("2026-12-05", "2026-12-12")

	tot, err := database.GetRealmUsageTotals(db, "read-chain", week, readRealmA)
	require.NoError(t, err)
	require.Equal(t, int64(4), tot.Calls)
	require.Equal(t, int64(2), tot.DistinctCallers)

	tot, err = database.GetRealmUsageTotals(db, "read-chain", week, "gno.land/r/unknown")
	require.NoError(t, err)
	require.Equal(t, database.RealmUsageTotals{PkgPath: "gno.land/r/unknown"}, tot)

	series, err := database.ListRealmUsageSeries(db, "read-chain", week, readRealmA)
	require.NoError(t, err)
	require.Len(t, series, 2)
	require.Equal(t, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), series[0].Bucket)
	require.Equal(t, int64(2), series[0].Calls)
	require.Equal(t, int64(30), series[0].StorageBytesDelta)
	require.Equal(t, int64(2), series[1].Calls)

	series, err = database.ListRealmUsageSeries(db, "read-chain", last24h(), readRealmA)
	require.NoError(t, err)
	require.Len(t, series, 2)
	require.Equal(t, time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC), series[0].Bucket)
	require.Equal(t, int64(40), series[0].GasUsed)
	require.Equal(t, int64(40), series[0].GasEstimated)
	require.Equal(t, time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC), series[1].Bucket)

	series, err = database.ListRealmUsageSeries(db, "read-chain", last24h(), readRealmC)
	require.NoError(t, err)
	require.Len(t, series, 1, "storage-only hour is a bucket")
	require.Equal(t, int64(100), series[0].StorageBytesDelta)

	funcs, err := database.ListRealmUsageFuncs(db, "read-chain", week, readRealmA, 10)
	require.NoError(t, err)
	require.Equal(t, []database.RealmUsageFunc{{Func: "Incr", Calls: 3, Failures: 1}, {Func: "Reset", Calls: 1}}, funcs)
	funcs, err = database.ListRealmUsageFuncs(db, "read-chain", last24h(), readRealmA, 1)
	require.NoError(t, err)
	require.Equal(t, []database.RealmUsageFunc{{Func: "Incr", Calls: 1}}, funcs)

	kinds, err := database.ListRealmUsageErrorKinds(db, "read-chain", week.From, readNow, readRealmA, 10)
	require.NoError(t, err)
	require.Equal(t, []database.RealmUsageErrorKind{{ErrorKind: "OutOfGasError", Count: 1}}, kinds)
	kinds, err = database.ListRealmUsageErrorKinds(db, "read-chain", last24h().From, readNow, readRealmA, 10)
	require.NoError(t, err)
	require.Empty(t, kinds)
}

func TestRealmUsageRead_ChainTotalsAndTxs(t *testing.T) {
	db := testoutils.NewTestDB(t)
	seedRealmRead(t, db, "read-chain")

	sum, err := database.GetRealmUsageChainTotals(db, "read-chain", readDays("2026-12-05", "2026-12-12"))
	require.NoError(t, err)
	require.Equal(t, int64(7), sum.Calls) // A 4, B 2, run 1
	require.Equal(t, int64(2), sum.CallsFailed)
	require.Equal(t, int64(3), sum.ActiveRealms, "A, B, C; run excluded")
	require.Equal(t, int64(4), sum.DistinctCallers, "alice, bob, carol, dave")
	require.Equal(t, int64(100+50+40+40+7+30+20), sum.GasUsed, "bank send excluded")
	require.Equal(t, int64(130), sum.StorageBytesDelta)

	sum, err = database.GetRealmUsageChainTotals(db, "read-chain", last24h())
	require.NoError(t, err)
	require.Equal(t, int64(5), sum.Calls)
	require.Equal(t, int64(3), sum.DistinctCallers, "alice, carol, dave")

	sum, err = database.GetRealmUsageChainTotals(db, "empty-chain", last24h())
	require.NoError(t, err)
	require.Equal(t, database.RealmUsageChainTotals{}, sum)

	txs, failed, err := database.RealmUsageTxCounts(db, "read-chain", last24h().From, readNow)
	require.NoError(t, err)
	require.Equal(t, int64(5), txs, "4 at height 200 (bank send included), 1 at 201")
	require.Equal(t, int64(1), failed)
}

func TestRealmUsageRead_Callers(t *testing.T) {
	db := testoutils.NewTestDB(t)
	seedRealmRead(t, db, "read-chain")
	week := readDays("2026-12-05", "2026-12-12")

	got, err := database.ListRealmUsageCallers(db, "read-chain", week, readRealmA, 10)
	require.NoError(t, err)
	require.Equal(t, []database.RealmUsageCaller{{Caller: "g1alice", Calls: 3}, {Caller: "g1bob", Calls: 1}}, got)

	got, err = database.ListRealmUsageCallers(db, "read-chain", week, "", 10)
	require.NoError(t, err)
	require.Equal(t, []database.RealmUsageCaller{
		{Caller: "g1alice", Calls: 3}, {Caller: "g1carol", Calls: 2}, {Caller: "g1bob", Calls: 1}, {Caller: "g1dave", Calls: 1},
	}, got)

	got, err = database.ListRealmUsageCallers(db, "read-chain", last24h(), "", 1)
	require.NoError(t, err)
	require.Equal(t, []database.RealmUsageCaller{{Caller: "g1alice", Calls: 2}}, got)
}

func TestRealmUsageRead_Packages(t *testing.T) {
	db := testoutils.NewTestDB(t)
	seedRealmRead(t, db, "read-chain")

	got, err := database.ListRealmPackages(db, "read-chain", 0, 10)
	require.NoError(t, err)
	require.Len(t, got, 1)
	p := got[0]
	require.Equal(t, readRealmN, p.PkgPath)
	require.Equal(t, "r", p.Kind)
	require.Equal(t, int64(200), *p.SubmittedHeight)
	require.Equal(t, int64(201), *p.EnabledHeight)
	require.Nil(t, p.RejectedHeight)
	require.Equal(t, 2, p.FileCount)
	require.Empty(t, p.Creator, "the creator address is never read")

	got, err = database.ListRealmPackages(db, "read-chain", 201, 10)
	require.NoError(t, err)
	require.Len(t, got, 1, "enabled at 201")
	got, err = database.ListRealmPackages(db, "read-chain", 202, 10)
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestRealmUsageRead_RejectsBadArguments(t *testing.T) {
	db := testoutils.NewTestDB(t)
	week := readDays("2026-12-05", "2026-12-12")

	_, err := database.ListRealmUsageTop(db, "c", week, "calls; DROP TABLE realm_msgs", 10)
	require.Error(t, err)
	_, err = database.ListRealmUsageTop(db, "c", week, "calls", 0)
	require.Error(t, err)
	_, err = database.ListRealmUsageTop(db, "c", week, "calls", database.RealmUsageReadLimit+1)
	require.Error(t, err)
	_, err = database.ListRealmUsageTop(db, "c", database.RealmUsageRange{From: week.To, To: week.From}, "calls", 10)
	require.Error(t, err)
	_, err = database.ListRealmUsageTop(db, "c", database.RealmUsageRange{From: readNow, To: readNow.Add(time.Hour)}, "calls", 10)
	require.Error(t, err, "daily bounds off midnight")
	_, err = database.ListRealmPackages(db, "c", -1, 10)
	require.Error(t, err)
	_, err = database.ListRealmUsageCallers(db, "c", week, "", 1000)
	require.Error(t, err)
}
