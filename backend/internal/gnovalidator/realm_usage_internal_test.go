package gnovalidator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gnolang/gno/gno.land/pkg/sdk/vm"
	"github.com/gnolang/gno/tm2/pkg/amino"
	ctypes "github.com/gnolang/gno/tm2/pkg/bft/rpc/core/types"
	bfttypes "github.com/gnolang/gno/tm2/pkg/bft/types"
	"github.com/gnolang/gno/tm2/pkg/crypto"
	"github.com/gnolang/gno/tm2/pkg/std"
	"github.com/samouraiworld/gnomonitoring/backend/internal/chainquery"
	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"
	"gorm.io/gorm"
)

const realmUsageTestCaller = "g1uzqhpyuus8zwvuaszwfv38f3actnz9ar5tg5ms"

// setRealmUsageFlag sets the realm usage flag of chainID for one test, as
// LoadThresholds does after an admin edit.
func setRealmUsageFlag(t *testing.T, chainID string, on bool) {
	t.Helper()
	prev := realmUsageEnabledChains.Load()
	next := map[string]bool{}
	if prev != nil {
		for k, v := range *prev {
			next[k] = v
		}
	}
	next[chainID] = on
	realmUsageEnabledChains.Store(&next)
	t.Cleanup(func() { realmUsageEnabledChains.Store(prev) })
}

func (c *rpcCallCounter) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.byMethod, c.blockHeights = nil, nil
}

// callTxs builds n transactions; transaction i calls realm i%m.
func callTxs(t *testing.T, n, m int) []bfttypes.Tx {
	t.Helper()
	caller := crypto.MustAddressFromString(realmUsageTestCaller)
	txs := make([]bfttypes.Tx, n)
	for i := range txs {
		bz, err := amino.Marshal(std.Tx{
			Msgs: []std.Msg{vm.MsgCall{Caller: caller, PkgPath: fmt.Sprintf("gno.land/r/demo/realm%d", i%m), Func: "Do"}},
			Fee:  std.NewFee(100000, std.NewCoin("ugnot", 1000)),
		})
		require.NoError(t, err)
		txs[i] = bz
	}
	return txs
}

// blockResultsJSON is a /block_results result for n successful txs.
func blockResultsJSON(height int64, n int) []byte {
	deliver := make([]string, n)
	for i := range deliver {
		deliver[i] = `{"ResponseBase":{"Error":null,"Data":null,"Events":null,"Log":"","Info":""},"GasWanted":"100000","GasUsed":"50000"}`
	}
	return []byte(fmt.Sprintf(`{"height":"%d","results":{"deliver_tx":[%s],"end_block":{},"begin_block":{}}}`,
		height, strings.Join(deliver, ",")))
}

// realmUsageFixture is one signing validator, a fake RPC serving blocks with
// the transactions in txs, and a realm usage runner for the chain with no
// rate limit and no worker: drain runs the queued jobs.
type realmUsageFixture struct {
	t       *testing.T
	db      *gorm.DB
	chainID string
	fake    *fakeRPCClient
	client  chainquery.Client
	runner  *realmUsageRunner
	ts      time.Time

	mu  sync.Mutex
	txs map[int64][]bfttypes.Tx
	// resultsErr makes every block_results call fail.
	resultsErr error
}

func newRealmUsageFixture(t *testing.T, chainID string) *realmUsageFixture {
	t.Helper()
	var validator bfttypes.Address
	validator[0] = 0x52
	SetMoniker(chainID, validator.String(), "validator-r")
	SetFirstActiveBlock(chainID, validator.String(), 1)
	day := time.Now().UTC().AddDate(0, 0, -1)

	f := &realmUsageFixture{
		t:       t,
		db:      testoutils.NewTestDB(t),
		chainID: chainID,
		ts:      time.Date(day.Year(), day.Month(), day.Day(), 12, 0, 0, 0, time.UTC),
		txs:     map[int64][]bfttypes.Tx{},
	}
	f.fake = &fakeRPCClient{
		blockFunc: func(height int64) (*ctypes.ResultBlock, error) {
			b := blockWithPrecommits(height, f.ts, validator)
			f.mu.Lock()
			b.Block.Data.Txs = f.txs[height]
			f.mu.Unlock()
			return b, nil
		},
		blockResultsFunc: func(height int64) ([]byte, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.resultsErr != nil {
				return nil, f.resultsErr
			}
			return blockResultsJSON(height, len(f.txs[height])), nil
		},
	}
	f.client = chainquery.Client{RPCClient: f.fake}
	f.startRunner()
	return f
}

// startRunner registers a fresh runner, loading the enable state from the
// database as StartRealmUsage does (a restart).
func (f *realmUsageFixture) startRunner() {
	f.t.Helper()
	r := newRealmUsageRunner(f.db, f.chainID, f.client)
	r.limiter = rate.NewLimiter(rate.Inf, 1)
	row, err := database.GetRealmUsageChain(f.db, f.chainID)
	require.NoError(f.t, err)
	if row != nil && row.DisabledAt == nil {
		r.enabled, r.enabledHeight = true, row.EnabledHeight
	}
	realmUsageRunnersMu.Lock()
	realmUsageRunners[f.chainID] = r
	realmUsageRunnersMu.Unlock()
	f.runner = r
	f.t.Cleanup(func() {
		realmUsageRunnersMu.Lock()
		if realmUsageRunners[f.chainID] == r {
			delete(realmUsageRunners, f.chainID)
		}
		realmUsageRunnersMu.Unlock()
	})
}

func (f *realmUsageFixture) setTxs(h int64, txs []bfttypes.Tx) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.txs[h] = txs
}

// sync runs the realtime loop over from..to.
func (f *realmUsageFixture) sync(from, to int64) {
	f.t.Helper()
	require.True(f.t, newHeadFollower(from).syncTo(f.db, f.client, f.chainID, to, nil))
}

// drain runs every queued job, as the worker does.
func (f *realmUsageFixture) drain() {
	f.t.Helper()
	for {
		select {
		case j := <-f.runner.queue:
			f.runner.processSafe(context.Background(), j)
		default:
			return
		}
	}
}

func (f *realmUsageFixture) blockStatus() map[int64]string {
	f.t.Helper()
	var rows []database.RealmUsageBlock
	require.NoError(f.t, f.db.Where("chain_id = ?", f.chainID).Find(&rows).Error)
	out := map[int64]string{}
	for _, r := range rows {
		out[r.Height] = r.Status
	}
	return out
}

func (f *realmUsageFixture) count(query string) int64 {
	f.t.Helper()
	var n int64
	require.NoError(f.t, f.db.Raw(query, f.chainID).Scan(&n).Error)
	return n
}

func (f *realmUsageFixture) participationRows(h int64) int64 {
	f.t.Helper()
	var n int64
	require.NoError(f.t, f.db.Raw(`SELECT COUNT(*) FROM daily_participations WHERE chain_id = ? AND block_height = ?`,
		f.chainID, h).Scan(&n).Error)
	return n
}

// TestRealmUsageHardRule is the hard rule of spec section 5: a block with N
// transactions touching M realms costs exactly 1 block call and 1
// block_results call (0 when N = 0), and never an abci_query.
func TestRealmUsageHardRule(t *testing.T) {
	for _, n := range []int{0, 1, 3, 25} {
		for _, m := range []int{1, 4, 12} {
			t.Run(fmt.Sprintf("N=%d,M=%d", n, m), func(t *testing.T) {
				chainID := fmt.Sprintf("hardrule-%d-%d", n, m)
				f := newRealmUsageFixture(t, chainID)
				setRealmUsageFlag(t, chainID, true)
				f.sync(9, 9) // first realtime block with the flag on: enable height 9
				const h = 10
				f.setTxs(h, callTxs(t, n, m))
				f.fake.calls.reset()

				f.sync(h, h)
				f.drain()

				wantResults := 0
				if n > 0 {
					wantResults = 1
				}
				require.Equal(t, 1, f.fake.calls.count("block"))
				require.Equal(t, 1, f.fake.calls.blockCalls(h))
				require.Equal(t, wantResults, f.fake.calls.count("block_results"))
				require.Zero(t, f.fake.calls.count("abci_query"))
				require.Equal(t, int64(n), f.count(`SELECT COUNT(*) FROM realm_msgs WHERE chain_id = ?`))
				require.Equal(t, int64(min(n, m)), f.count(`SELECT COUNT(DISTINCT pkg_path) FROM realm_msgs WHERE chain_id = ?`))
				if n > 0 {
					require.Equal(t, map[int64]string{h: database.RealmUsageBlockDone}, f.blockStatus())
				} else {
					require.Empty(t, f.blockStatus())
				}
			})
		}
	}
}

func TestRealmUsageDoubleProcessingIsIdempotent(t *testing.T) {
	f := newRealmUsageFixture(t, "rup-idem")
	setRealmUsageFlag(t, f.chainID, true)
	f.setTxs(5, callTxs(t, 4, 2))
	f.sync(5, 5)
	f.drain()
	dump := func() []string {
		var rows []string
		require.NoError(t, f.db.Raw(`SELECT r::text FROM realm_msgs r WHERE chain_id = ? ORDER BY 1`, f.chainID).Scan(&rows).Error)
		return rows
	}
	first := dump()
	require.Len(t, first, 4)

	// The same block again: realtime pass after a restart, then a backfill.
	f.sync(5, 5)
	f.drain()
	require.NoError(t, BackfillHeights(f.db, f.client, f.chainID, []int64{5}, GetMonikerMap(f.chainID)))
	f.drain()
	require.Equal(t, first, dump())
	require.Equal(t, map[int64]string{5: database.RealmUsageBlockDone}, f.blockStatus())
	require.Equal(t, 3, f.fake.calls.count("block_results"))
}

func TestRealmUsageFailureLeavesParticipationAlone(t *testing.T) {
	f := newRealmUsageFixture(t, "rup-fail")
	setRealmUsageFlag(t, f.chainID, true)
	f.resultsErr = errFakeRPC
	f.setTxs(7, callTxs(t, 2, 1))
	f.setTxs(8, callTxs(t, 1, 1))

	f.sync(7, 8)
	// The realtime loop saved participation and made no block_results call
	// itself: the worker does, later.
	require.Zero(t, f.fake.calls.count("block_results"))
	require.Equal(t, int64(1), f.participationRows(7))
	require.Equal(t, int64(1), f.participationRows(8))
	require.Equal(t, map[int64]string{7: database.RealmUsageBlockPending, 8: database.RealmUsageBlockPending}, f.blockStatus())

	f.drain()
	require.Equal(t, 2, f.fake.calls.count("block_results"))
	require.Equal(t, map[int64]string{7: database.RealmUsageBlockPending, 8: database.RealmUsageBlockPending}, f.blockStatus())
	require.Zero(t, f.count(`SELECT COUNT(*) FROM realm_msgs WHERE chain_id = ?`))
	require.Equal(t, int64(1), f.participationRows(7))
}

func TestRealmUsageFlagOffMakesNoCall(t *testing.T) {
	f := newRealmUsageFixture(t, "rup-off")
	f.setTxs(3, callTxs(t, 5, 3))
	f.sync(1, 4)
	f.drain()
	require.NoError(t, BackfillHeights(f.db, f.client, f.chainID, []int64{3}, GetMonikerMap(f.chainID)))
	f.drain()
	require.Zero(t, repairRealmUsagePending(context.Background(), f.chainID))

	require.Zero(t, f.fake.calls.count("block_results"))
	require.Equal(t, 5, f.fake.calls.count("block"))
	require.Empty(t, f.blockStatus())
	require.Zero(t, f.count(`SELECT COUNT(*) FROM realm_usage_chains WHERE chain_id = ?`))
	require.Zero(t, f.count(`SELECT COUNT(*) FROM realm_usage_days WHERE chain_id = ?`))
}

// TestRealmUsageRestartKeepsPending: heights left pending survive a restart,
// the catch-up backfill counts heights since the enable height, and the gap
// repair resolves the pending ones.
func TestRealmUsageRestartKeepsPending(t *testing.T) {
	f := newRealmUsageFixture(t, "rup-restart")
	setRealmUsageFlag(t, f.chainID, true)
	f.setTxs(20, callTxs(t, 1, 1))
	f.setTxs(21, callTxs(t, 2, 2))
	f.resultsErr = errFakeRPC
	f.sync(20, 21)
	f.drain()
	require.Equal(t, map[int64]string{20: database.RealmUsageBlockPending, 21: database.RealmUsageBlockPending}, f.blockStatus())

	// Restart: a new runner reads the enable height back; heights queued
	// but not processed are lost from memory, not from the database.
	f.resultsErr = nil
	f.startRunner()
	require.True(t, f.runner.enabled)
	require.Equal(t, int64(20), f.runner.enabledHeight)

	// Catch-up after downtime: a backfill of heights the loop missed.
	f.setTxs(22, callTxs(t, 1, 1))
	f.setTxs(19, callTxs(t, 1, 1)) // before the enable height: not counted
	require.NoError(t, BackfillHeights(f.db, f.client, f.chainID, []int64{19, 22}, GetMonikerMap(f.chainID)))
	f.drain()

	before := f.fake.calls.count("block")
	require.Equal(t, 2, repairRealmUsagePending(context.Background(), f.chainID))
	require.Equal(t, before+2, f.fake.calls.count("block"))
	require.Equal(t, map[int64]string{
		20: database.RealmUsageBlockDone, 21: database.RealmUsageBlockDone, 22: database.RealmUsageBlockDone,
	}, f.blockStatus())
	require.Equal(t, int64(4), f.count(`SELECT COUNT(*) FROM realm_msgs WHERE chain_id = ?`))
}

func TestRealmUsageEnableDisable(t *testing.T) {
	f := newRealmUsageFixture(t, "rup-toggle")
	f.setTxs(2, callTxs(t, 1, 1))
	f.setTxs(4, callTxs(t, 1, 1))
	f.setTxs(6, callTxs(t, 1, 1))

	f.sync(1, 2) // off: nothing
	setRealmUsageFlag(t, f.chainID, true)
	f.sync(3, 4) // on from 3
	setRealmUsageFlag(t, f.chainID, false)
	f.sync(5, 6) // off from 5
	f.drain()
	require.Equal(t, map[int64]string{4: database.RealmUsageBlockDone}, f.blockStatus())

	row, err := database.GetRealmUsageChain(f.db, f.chainID)
	require.NoError(t, err)
	require.Equal(t, int64(3), row.EnabledHeight)
	require.NotNil(t, row.DisabledHeight)
	require.Equal(t, int64(5), *row.DisabledHeight)

	// A backfill of an earlier height after the enable never counts it.
	setRealmUsageFlag(t, f.chainID, true)
	f.sync(7, 7) // on again from 7
	require.NoError(t, BackfillHeights(f.db, f.client, f.chainID, []int64{6}, GetMonikerMap(f.chainID)))
	f.drain()
	require.Equal(t, map[int64]string{4: database.RealmUsageBlockDone}, f.blockStatus())
	row, err = database.GetRealmUsageChain(f.db, f.chainID)
	require.NoError(t, err)
	require.Equal(t, int64(7), row.EnabledHeight)
	require.Nil(t, row.DisabledAt)

	// The enable day is partial: blocks before the enable are not counted.
	days, err := database.GetRealmUsageDays(f.db, f.chainID, f.ts, f.ts)
	require.NoError(t, err)
	require.Len(t, days, 1)
	require.True(t, days[0].Partial)
}

func TestRealmUsageQueueFullLeavesPending(t *testing.T) {
	f := newRealmUsageFixture(t, "rup-full")
	setRealmUsageFlag(t, f.chainID, true)
	f.runner.queue = make(chan realmUsageJob, 1)
	for h := int64(1); h <= 3; h++ {
		f.setTxs(h, callTxs(t, 1, 1))
	}
	f.sync(1, 3)
	require.Len(t, f.runner.queue, 1)
	f.drain()
	require.Equal(t, map[int64]string{
		1: database.RealmUsageBlockDone, 2: database.RealmUsageBlockPending, 3: database.RealmUsageBlockPending,
	}, f.blockStatus())
	require.Equal(t, 2, repairRealmUsagePending(context.Background(), f.chainID))
	require.Equal(t, 3, f.fake.calls.count("block_results"))
}

func TestRealmUsageSkipsBlocksOlderThanRawWindow(t *testing.T) {
	f := newRealmUsageFixture(t, "rup-old")
	setRealmUsageFlag(t, f.chainID, true)
	f.sync(1, 1)
	f.ts = time.Now().UTC().AddDate(0, 0, -30)
	f.setTxs(2, callTxs(t, 1, 1))
	require.NoError(t, BackfillHeights(f.db, f.client, f.chainID, []int64{2}, GetMonikerMap(f.chainID)))
	f.drain()
	require.Zero(t, f.fake.calls.count("block_results"))
	require.Empty(t, f.blockStatus())
	days, err := database.GetRealmUsageDays(f.db, f.chainID, f.ts, f.ts)
	require.NoError(t, err)
	require.Len(t, days, 1)
	require.True(t, days[0].Partial)
}

// TestRealmUsageRateLimit: the worker makes at most
// realmUsageCallsPerSecond block_results calls per second.
func TestRealmUsageRateLimit(t *testing.T) {
	f := newRealmUsageFixture(t, "rup-rate")
	setRealmUsageFlag(t, f.chainID, true)
	f.runner.limiter = rate.NewLimiter(rate.Limit(realmUsageCallsPerSecond), 1)
	for h := int64(1); h <= 11; h++ {
		f.setTxs(h, callTxs(t, 1, 1))
	}
	f.sync(1, 11)
	start := time.Now()
	f.drain()
	elapsed := time.Since(start)
	require.Equal(t, 11, f.fake.calls.count("block_results"))
	// 11 calls at 5/s with a burst of 1: 10 waits of 200 ms.
	require.GreaterOrEqual(t, elapsed, 1900*time.Millisecond)
}

func TestRealmUsageWorkerStopsWithContext(t *testing.T) {
	f := newRealmUsageFixture(t, "rup-ctx")
	ctx, cancel := context.WithCancel(context.Background())
	StartRealmUsage(ctx, f.db, f.chainID, f.client)
	require.NotNil(t, getRealmUsageRunner(f.chainID))
	cancel()
	require.Eventually(t, func() bool { return getRealmUsageRunner(f.chainID) == nil }, 2*time.Second, 10*time.Millisecond)
	// No runner: blocks are ignored.
	observeRealmUsage(f.chainID, 1, fetchedBlock{Txs: callTxs(t, 1, 1), Time: f.ts}, true)
	require.Zero(t, f.fake.calls.count("block_results"))
	require.True(t, errors.Is(ctx.Err(), context.Canceled))
}
