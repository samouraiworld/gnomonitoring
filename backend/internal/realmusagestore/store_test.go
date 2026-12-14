package realmusagestore_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	bfttypes "github.com/gnolang/gno/tm2/pkg/bft/types"
	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/realmusage"
	"github.com/samouraiworld/gnomonitoring/backend/internal/realmusagestore"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

var realmUsageTables = []string{
	"realm_msgs", "realm_storage_events", "realm_usage_blocks",
	"realm_usage_daily", "realm_callers_daily", "realm_func_daily", "realm_packages",
}

// Fixture blocks saved by the decoder's tests (internal/realmusage/testdata).
var (
	gnoland1Fixtures = []int64{2158711, 2170606, 2171633, 2182457, 2182738, 2182754, 2182874, 2186176}
	onyx1Fixtures    = []int64{1758353, 1762423, 1762627, 1762628, 1762668, 1762683, 1762686}
)

const (
	gnoswapUser = "g1uzqhpyuus8zwvuaszwfv38f3actnz9ar5tg5ms"
	reimbRealm  = "gno.land/r/g1qp5pt8cdq2f6kfdamn3yuxwg6quqnfpyewzz39/reimbursements/v2"
)

// decodeFixture decodes one saved block of the decoder's test data.
func decodeFixture(t *testing.T, chain string, height int64) *realmusage.Block {
	t.Helper()
	dir := filepath.Join("..", "realmusage", "testdata", chain)
	blockJSON, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("block_%d.json", height)))
	require.NoError(t, err)
	var b struct {
		Result struct {
			Block struct {
				Data struct {
					Txs []string `json:"txs"`
				} `json:"data"`
			} `json:"block"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(blockJSON, &b))
	txs := make([]bfttypes.Tx, len(b.Result.Block.Data.Txs))
	for i, s := range b.Result.Block.Data.Txs {
		txs[i], err = base64.StdEncoding.DecodeString(s)
		require.NoError(t, err)
	}
	results, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("block_results_%d.json", height)))
	require.NoError(t, err)
	block, err := realmusage.DecodeBlock(height, txs, results)
	require.NoError(t, err)
	return block
}

func storeFixture(t *testing.T, db *gorm.DB, storeChain, fixtureChain string, height int64, at time.Time) *realmusage.Block {
	t.Helper()
	b := decodeFixture(t, fixtureChain, height)
	require.NoError(t, realmusagestore.Store(db, storeChain, at, b, database.RealmUsageSourceNode))
	return b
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

func TestStoreRealmUsageBlock_IdempotentReinsert(t *testing.T) {
	db := testoutils.NewTestDB(t)
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	for _, h := range gnoland1Fixtures {
		storeFixture(t, db, "gnoland-1", "gnoland-1", h, at)
	}
	first := allRealmRows(t, db, "gnoland-1")
	require.NotEmpty(t, first["realm_msgs"])
	require.NotEmpty(t, first["realm_storage_events"])
	require.Len(t, first["realm_usage_blocks"], len(gnoland1Fixtures))
	require.Len(t, first["realm_packages"], 1)

	for _, h := range gnoland1Fixtures {
		storeFixture(t, db, "gnoland-1", "gnoland-1", h, at)
	}
	require.Equal(t, first, allRealmRows(t, db, "gnoland-1"))

	// Marking a stored height pending again does not downgrade it.
	require.NoError(t, database.MarkRealmUsageBlockPending(db, "gnoland-1", 2182738, at))
	require.Equal(t, first, allRealmRows(t, db, "gnoland-1"))
}

func TestStoreRealmUsageBlock_RawRows(t *testing.T) {
	db := testoutils.NewTestDB(t)
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.FixedZone("UTC+2", 2*3600))

	// 2182738: one tx, two MsgCalls; storage on gns (called), wugnot and
	// protocol_fee (indirect).
	storeFixture(t, db, "gnoland-1", "gnoland-1", 2182738, at)

	var msgs []database.RealmMsg
	require.NoError(t, db.Where("chain_id = ?", "gnoland-1").Order("msg_index").Find(&msgs).Error)
	require.Len(t, msgs, 2)
	require.Equal(t, database.RealmMsg{
		ChainID: "gnoland-1", Height: 2182738, TxIndex: 0, MsgIndex: 0, BlockTime: at.UTC(),
		MsgType: "call", PkgPath: "gno.land/r/gnoswap/gns", Func: "Approve", Caller: gnoswapUser,
		Success: true, GasUsedShare: 87904347, GasEstimated: true, FeeUgnot: 96645,
		Source: database.RealmUsageSourceNode,
	}, normalizeMsg(msgs[0]))
	require.Equal(t, "gno.land/r/gnoswap/router", msgs[1].PkgPath)

	var events []database.RealmStorageEvent
	require.NoError(t, db.Where("chain_id = ?", "gnoland-1").Order("pkg_path").Find(&events).Error)
	require.Len(t, events, 3)
	got := map[string][3]int64{}
	for _, e := range events {
		ind := int64(0)
		if e.Indirect {
			ind = 1
		}
		got[e.PkgPath] = [3]int64{e.BytesDelta, e.DepositDeltaUgnot, ind}
	}
	require.Equal(t, map[string][3]int64{
		"gno.land/r/gnoswap/gns":          {-2091, -209100, 0},
		"gno.land/r/gnoland/wugnot":       {-7, -700, 1},
		"gno.land/r/gnoswap/protocol_fee": {70, 7000, 1},
	}, got)

	var block database.RealmUsageBlock
	require.NoError(t, db.Where("chain_id = ? AND height = ?", "gnoland-1", 2182738).First(&block).Error)
	require.Equal(t, database.RealmUsageBlockDone, block.Status)
	require.True(t, block.BlockTime.Equal(at))
}

func normalizeMsg(m database.RealmMsg) database.RealmMsg {
	m.BlockTime = m.BlockTime.UTC()
	return m
}

func TestStoreRealmUsageBlock_Packages(t *testing.T) {
	db := testoutils.NewTestDB(t)
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	// Add (2170606) then enable (2171633) the same realm: one row.
	storeFixture(t, db, "gnoland-1", "gnoland-1", 2170606, at)
	storeFixture(t, db, "gnoland-1", "gnoland-1", 2171633, at.Add(time.Hour))

	// A failed add is not a package.
	failed := &realmusage.Block{Height: 2171700, Txs: []realmusage.Tx{{
		Index: 0, Success: false, ErrorKind: "std.OutOfGasError",
		Msgs: []realmusage.Msg{{Index: 0, Kind: realmusage.KindAddPackage, Realm: "gno.land/p/demo/failed", Caller: "g1x", PkgFiles: 2, PkgBytes: 10}},
	}}}
	require.NoError(t, realmusagestore.Store(db, "gnoland-1", at, failed, database.RealmUsageSourceNode))

	var pkgs []database.RealmPackage
	require.NoError(t, db.Where("chain_id = ?", "gnoland-1").Find(&pkgs).Error)
	require.Len(t, pkgs, 1)
	p := pkgs[0]
	require.Equal(t, reimbRealm, p.PkgPath)
	require.Equal(t, "r", p.Kind)
	require.Equal(t, "g1qp5pt8cdq2f6kfdamn3yuxwg6quqnfpyewzz39", p.Creator)
	require.NotNil(t, p.SubmittedHeight)
	require.Equal(t, int64(2170606), *p.SubmittedHeight)
	require.NotNil(t, p.EnabledHeight)
	require.Equal(t, int64(2171633), *p.EnabledHeight)
	require.Nil(t, p.RejectedHeight)
	require.Equal(t, 5, p.FileCount)
	require.Equal(t, int64(182187), p.SourceBytes)
}

// TestRollupRealmUsage_HandComputed checks the daily rows of five gnoland-1
// blocks stored on one day against values computed by hand from the
// decoder's fixture notes (internal/realmusage/fixtures_test.go).
func TestRollupRealmUsage_HandComputed(t *testing.T) {
	db := testoutils.NewTestDB(t)
	now := time.Now().UTC()
	day := utcDay(now)
	at := day.Add(time.Minute)

	for _, h := range []int64{2182738, 2182754, 2158711, 2170606, 2171633, 2182874} {
		storeFixture(t, db, "gnoland-1", "gnoland-1", h, at)
	}
	require.NoError(t, database.RollupRealmUsage(db, "gnoland-1", now, 7))

	const failedCaller = "g148cuh9tnxpedp59wthgkf8sh5dwj24tm4tdsjd"
	row := func(pkg string, calls, failed, distinct, gas, est, fees, bytes, deposit, indirect int64) database.RealmUsageDaily {
		return database.RealmUsageDaily{
			ChainID: "gnoland-1", Day: day, PkgPath: pkg,
			Calls: calls, CallsFailed: failed, DistinctCallers: distinct,
			GasUsed: gas, GasEstimated: est, FeesUgnot: fees,
			StorageBytesDelta: bytes, DepositDeltaUgnot: deposit, IndirectWrites: indirect,
		}
	}
	want := map[string]database.RealmUsageDaily{
		// 2182738: two calls, gas 175808694 and fee 193290 split in two.
		"gno.land/r/gnoswap/gns":    row("gno.land/r/gnoswap/gns", 1, 0, 1, 87904347, 87904347, 96645, -2091, -209100, 0),
		"gno.land/r/gnoswap/router": row("gno.land/r/gnoswap/router", 1, 0, 1, 87904347, 87904347, 96645, 0, 0, 0),
		// 2182738 indirect -7 / -700, then 2182754 Withdraw +7 / +700.
		"gno.land/r/gnoland/wugnot":       row("gno.land/r/gnoland/wugnot", 1, 0, 1, 11848134, 0, 13033, 0, 0, 1),
		"gno.land/r/gnoswap/protocol_fee": row("gno.land/r/gnoswap/protocol_fee", 0, 0, 0, 0, 0, 0, 70, 7000, 1),
		// 2158711: failed tx, six calls by one caller; gas 293931961 and fee
		// 293932 split in six (remainders to the first messages).
		"gno.land/r/gnoswap/position": row("gno.land/r/gnoswap/position", 3, 3, 1, 48988661+2*48988660, 48988661+2*48988660, 3*48989, 0, 0, 0),
		"gno.land/r/gnoswap/staker":   row("gno.land/r/gnoswap/staker", 3, 3, 1, 3*48988660, 3*48988660, 48989+2*48988, 0, 0, 0),
		// 2170606 add (gas 235086034, fee 250000) + 2171633 enable (gas
		// 24771221, fee 1000000, storage +89102 / +8910200): no call.
		reimbRealm: row(reimbRealm, 0, 0, 0, 235086034+24771221, 0, 1250000, 89102, 8910200, 0),
	}
	got := dailyByRealm(t, db, "gnoland-1", day)
	for k, v := range got {
		v.Day = utcDay(v.Day)
		got[k] = v
	}
	require.Equal(t, want, got)

	type callerRow struct {
		PkgPath string
		Caller  string
		Calls   int64
	}
	var callers []callerRow
	require.NoError(t, db.Raw(`SELECT pkg_path, caller, calls FROM realm_callers_daily WHERE chain_id = ? ORDER BY pkg_path, caller`, "gnoland-1").Scan(&callers).Error)
	require.Equal(t, []callerRow{
		{"gno.land/r/gnoland/wugnot", gnoswapUser, 1},
		{"gno.land/r/gnoswap/gns", gnoswapUser, 1},
		{"gno.land/r/gnoswap/position", failedCaller, 3},
		{"gno.land/r/gnoswap/router", gnoswapUser, 1},
		{"gno.land/r/gnoswap/staker", failedCaller, 3},
	}, callers)

	type funcRow struct {
		PkgPath  string
		Func     string
		Calls    int64
		Failures int64
	}
	var funcs []funcRow
	require.NoError(t, db.Raw(`SELECT pkg_path, func, calls, failures FROM realm_func_daily WHERE chain_id = ? ORDER BY pkg_path, func`, "gnoland-1").Scan(&funcs).Error)
	require.Equal(t, []funcRow{
		{"gno.land/r/gnoland/wugnot", "Withdraw", 1, 0},
		{"gno.land/r/gnoswap/gns", "Approve", 1, 0},
		{"gno.land/r/gnoswap/position", "CollectFee", 3, 3},
		{"gno.land/r/gnoswap/router", "ExactInSwapRoute", 1, 0},
		{"gno.land/r/gnoswap/staker", "CollectReward", 3, 3},
	}, funcs)

	// Running the rollup again gives the same rows.
	before := allRealmRows(t, db, "gnoland-1")
	require.NoError(t, database.RollupRealmUsage(db, "gnoland-1", now, 7))
	require.Equal(t, before, allRealmRows(t, db, "gnoland-1"))
}

// TestRollupRealmUsage_MatchesDecoder stores every fixture of each chain on
// one day and checks that the daily rows equal the sum of the decoder's
// per-block realm rows.
func TestRollupRealmUsage_MatchesDecoder(t *testing.T) {
	db := testoutils.NewTestDB(t)
	now := time.Now().UTC()
	day := utcDay(now)

	for chain, heights := range map[string][]int64{"gnoland-1": gnoland1Fixtures, "onyx-1": onyx1Fixtures} {
		want := map[string]database.RealmUsageDaily{}
		callers := map[string]map[string]bool{}
		for i, h := range heights {
			b := storeFixture(t, db, chain, chain, h, day.Add(time.Duration(i)*time.Minute))
			for _, r := range b.Realms {
				w := want[r.Realm]
				w.ChainID, w.Day, w.PkgPath = chain, day, r.Realm
				w.Calls += int64(r.Calls + r.Runs)
				w.CallsFailed += int64(r.FailedCalls + r.FailedRuns)
				w.GasUsed += r.GasUsed
				w.GasEstimated += r.EstimatedGasUsed
				w.FeesUgnot += r.Fees
				w.StorageBytesDelta += r.StorageBytes
				w.DepositDeltaUgnot += r.DepositDelta
				w.IndirectWrites += int64(r.IndirectWrites)
				want[r.Realm] = w
				if callers[r.Realm] == nil {
					callers[r.Realm] = map[string]bool{}
				}
				for c := range r.Callers {
					callers[r.Realm][c] = true
				}
			}
		}
		for realm, cs := range callers {
			w := want[realm]
			w.DistinctCallers = int64(len(cs))
			want[realm] = w
		}
		require.NoError(t, database.RollupRealmUsage(db, chain, now, 7))
		got := dailyByRealm(t, db, chain, day)
		for k, v := range got {
			v.Day = utcDay(v.Day)
			got[k] = v
		}
		require.Equal(t, want, got, chain)
	}
}

func TestRealmUsage_MultiChainIsolation(t *testing.T) {
	db := testoutils.NewTestDB(t)
	now := time.Now().UTC()
	at := utcDay(now).Add(time.Minute)

	// The same block stored under two chains, plus one block only on chain B.
	storeFixture(t, db, "chain-a", "gnoland-1", 2182738, at)
	storeFixture(t, db, "chain-b", "gnoland-1", 2182738, at)
	storeFixture(t, db, "chain-b", "gnoland-1", 2182754, at)

	require.NoError(t, database.RollupRealmUsage(db, "chain-a", now, 7))
	require.Zero(t, countRows(t, db, "realm_usage_daily", "chain-b"), "rollup of chain-a wrote chain-b rows")

	require.NoError(t, database.RollupRealmUsage(db, "chain-b", now, 7))
	a := dailyByRealm(t, db, "chain-a", utcDay(now))
	b := dailyByRealm(t, db, "chain-b", utcDay(now))
	require.Equal(t, int64(0), a["gno.land/r/gnoland/wugnot"].Calls)
	require.Equal(t, int64(1), b["gno.land/r/gnoland/wugnot"].Calls)

	// Prune chain-b with a clock far ahead: chain-a keeps every row.
	aRows := allRealmRows(t, db, "chain-a")
	pruned, err := database.PruneRealmUsage(db, "chain-b", database.RealmUsageRetention{RawDays: 7, DetailDays: 90, DailyDays: 400}, now.AddDate(2, 0, 0))
	require.NoError(t, err)
	require.Positive(t, pruned)
	require.Equal(t, aRows, allRealmRows(t, db, "chain-a"))
	for _, table := range realmUsageTables {
		if table == "realm_packages" {
			continue
		}
		require.Zero(t, countRows(t, db, table, "chain-b"), table)
	}
}

// The rollup reads realm_msgs.msg_type with the database constants: they must
// stay equal to the decoder's message kinds.
func TestMsgTypesMatchDecoderKinds(t *testing.T) {
	require.Equal(t, string(realmusage.KindCall), database.RealmMsgTypeCall)
	require.Equal(t, string(realmusage.KindRun), database.RealmMsgTypeRun)
}

// TestStoreSource: the rows of a block record the source of its results;
// storing it again from the other source replaces them.
func TestStoreSource(t *testing.T) {
	db := testoutils.NewTestDB(t)
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	b := decodeFixture(t, "gnoland-1", 2182738)
	sources := func() []string {
		var out []string
		require.NoError(t, db.Raw(`SELECT DISTINCT source FROM realm_msgs WHERE chain_id = ?
			UNION SELECT DISTINCT source FROM realm_storage_events WHERE chain_id = ? ORDER BY 1`,
			"gnoland-1", "gnoland-1").Scan(&out).Error)
		return out
	}

	require.NoError(t, realmusagestore.Store(db, "gnoland-1", at, b, database.RealmUsageSourceIndexer))
	require.Equal(t, []string{database.RealmUsageSourceIndexer}, sources())
	require.NoError(t, realmusagestore.Store(db, "gnoland-1", at, b, database.RealmUsageSourceNode))
	require.Equal(t, []string{database.RealmUsageSourceNode}, sources())
	require.Error(t, realmusagestore.Store(db, "gnoland-1", at, b, "cache"))
	require.Equal(t, []string{database.RealmUsageSourceNode}, sources())
}

func TestStoreNilBlock(t *testing.T) {
	db := testoutils.NewTestDB(t)
	require.Error(t, realmusagestore.Store(db, "gnoland-1", time.Now(), nil, database.RealmUsageSourceNode))
}
