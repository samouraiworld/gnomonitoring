package gnovalidator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	bfttypes "github.com/gnolang/gno/tm2/pkg/bft/types"
	"github.com/samouraiworld/gnomonitoring/backend/internal/chainquery"
	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/realmusage"
	"github.com/samouraiworld/gnomonitoring/backend/internal/realmusagestore"
	"github.com/samouraiworld/gnomonitoring/backend/internal/rpcpool"
	"golang.org/x/time/rate"
	"gorm.io/gorm"
)

// Realm usage (spec "realm usage", section 5).
//
// The single block path (fetchBlockParticipation, through the realtime loop,
// the backfills and the participation gap repair) hands every block to
// observeRealmUsage once its participation is handled. observeRealmUsage
// only reads memory and offers the block to the chain's intake queue: the
// participation path never waits on realm usage, its database or its RPC.
//
// For a chain whose flag realm_usage_enabled.<chain_id> is on, three
// goroutines per chain then do the work:
//
//   - intake records each block with transactions as a pending height, with
//     its transactions, and hands it to the worker;
//   - the worker makes the one block_results call of the height (the block
//     call is the one participation already made), decodes and stores it:
//     the height becomes done. When block_results fails, the worker asks
//     the chain's tx-indexer (GraphQL) for the transactions of that height
//     instead (spec decision D1); the rows record which source they came
//     from;
//   - the repair retries, every gap reconciliation interval, the heights
//     still pending in the raw window, from their kept transactions: one
//     block_results call each.
//
// block_results calls are rate-limited per chain, whatever the backfill
// workers do, and so are tx-indexer queries. A block without transactions
// costs nothing, and the number of realms, functions or callers never adds a
// call. A height for which both sources fail (or the chain has no GraphQL
// endpoint) stays pending; a block realm usage could not record makes its
// day partial.
const (
	// realmUsageCallsPerSecond caps block_results calls per chain.
	realmUsageCallsPerSecond = 5
	// realmUsageIntakeSize bounds the blocks waiting for intake, and
	// realmUsageIntakeMaxBytes their transactions. A block over either
	// bound is not recorded: its day becomes partial.
	realmUsageIntakeSize     = 1024
	realmUsageIntakeMaxBytes = 64 << 20
	// realmUsageQueueSize bounds the heights waiting for the worker. A full
	// queue leaves the height pending, for the repair.
	realmUsageQueueSize = 512
	// realmUsageRepairBatch caps the heights one repair pass retries,
	// realmUsageRepairMaxFailures the failures in a row that end a pass, and
	// realmUsageRepairOutageStreak the heights in a row failing on every
	// endpoint that end a pass (an outage, not one bad height).
	realmUsageRepairBatch        = 5000
	realmUsageRepairMaxFailures  = 20
	realmUsageRepairOutageStreak = 3
	// realmUsageRepairFirstDelay is the wait before the first repair pass.
	realmUsageRepairFirstDelay = time.Minute
	// realmUsageMaxClockSkew is how far in the future a block time may be.
	// A later block is not counted: its time would land in a day no rollup
	// or prune reaches.
	realmUsageMaxClockSkew = time.Hour
	// realmUsageMaxMarkedDays bounds the memory of days already marked
	// partial.
	realmUsageMaxMarkedDays = 1024
)

type realmUsageEventKind int

const (
	realmUsageBlockEvent realmUsageEventKind = iota
	realmUsageEnableEvent
	realmUsageDisableEvent
)

// realmUsageEvent is one block with transactions, or a flag change seen by
// the realtime loop, waiting for intake.
type realmUsageEvent struct {
	kind      realmUsageEventKind
	height    int64
	blockTime time.Time
	txs       []bfttypes.Tx
	size      int64
}

// realmUsageRunner is the realm usage state of one chain.
type realmUsageRunner struct {
	// ctx is the context of the chain's monitoring: once it ends, the runner
	// writes nothing more (see write).
	ctx     context.Context
	chainID string
	db      *gorm.DB
	client  chainquery.Client
	limiter *rate.Limiter
	// indexer asks the chain's tx-indexer when block_results fails; nil
	// when the chain has no GraphQL endpoint.
	indexer *realmUsageIndexer
	intake  chan realmUsageEvent
	queue   chan int64
	now     func() time.Time
	// intakeBytes is the size of the transactions waiting for intake.
	intakeBytes atomic.Int64

	mu sync.Mutex
	// enabled and enabledHeight say what is counted: heights from
	// enabledHeight on, while enabled. Loaded from realm_usage_chains at
	// start; the realtime loop changes them when it sees the flag change.
	enabled       bool
	enabledHeight int64
	// inflight holds the heights queued for, or held by, the worker or the
	// repair, so a height is never fetched by both.
	inflight map[int64]bool
	// uncounted holds days with a block not counted, to mark partial;
	// marked holds the days already marked, to write each day once.
	uncounted map[string]time.Time
	marked    map[string]bool
	// repairFailed holds the heights the last repair pass failed on; the
	// next pass tries them last, so one height that always fails does not
	// hold back the others. Used by the repair goroutine only.
	repairFailed map[int64]bool
	// dropped counts blocks not recorded, for a log line every
	// realmUsageQueueSize of them.
	dropped int

	// done is closed once every goroutine of the runner has stopped.
	done chan struct{}
}

var (
	realmUsageRunnersMu sync.RWMutex
	realmUsageRunners   = map[string]*realmUsageRunner{}
)

func getRealmUsageRunner(chainID string) *realmUsageRunner {
	realmUsageRunnersMu.RLock()
	defer realmUsageRunnersMu.RUnlock()
	return realmUsageRunners[chainID]
}

func newRealmUsageRunner(db *gorm.DB, chainID string, client chainquery.Client, graphqlEndpoints []string) *realmUsageRunner {
	return &realmUsageRunner{
		ctx:       context.Background(),
		chainID:   chainID,
		db:        db,
		client:    client,
		indexer:   newRealmUsageIndexer(graphqlEndpoints),
		limiter:   rate.NewLimiter(rate.Limit(realmUsageCallsPerSecond), 1),
		intake:    make(chan realmUsageEvent, realmUsageIntakeSize),
		queue:     make(chan int64, realmUsageQueueSize),
		now:       time.Now,
		inflight:  map[int64]bool{},
		uncounted: map[string]time.Time{},
		marked:    map[string]bool{},

		repairFailed: map[int64]bool{},
		done:         make(chan struct{}),
	}
}

// loadState reads the enable state of the chain.
func (r *realmUsageRunner) loadState() {
	row, err := database.GetRealmUsageChain(r.db, r.chainID)
	if err != nil {
		// Unknown: the first realtime block with the flag on records the
		// enable again, which keeps an existing row unchanged.
		log.Printf("[realmusage][%s] cannot read the enable state: %v", r.chainID, err)
		return
	}
	if row != nil && row.DisabledAt == nil {
		r.mu.Lock()
		r.enabled, r.enabledHeight = true, row.EnabledHeight
		r.mu.Unlock()
	}
}

// StartRealmUsage registers the realm usage runner of chainID and starts its
// goroutines until ctx ends. It runs before the participation loop, so no
// block of that loop is missed. graphqlEndpoints are the chain's tx-indexer
// endpoints, asked in order when block_results fails; none keeps a failed
// height pending. With the flag off the runner makes no RPC call, no
// tx-indexer query and no database write.
func StartRealmUsage(ctx context.Context, db *gorm.DB, chainID string, client chainquery.Client, graphqlEndpoints []string) {
	r := newRealmUsageRunner(db.WithContext(ctx), chainID, client, graphqlEndpoints)
	r.ctx = ctx
	r.loadState()
	realmUsageRunnersMu.Lock()
	realmUsageRunners[chainID] = r
	realmUsageRunnersMu.Unlock()
	r.start(ctx, GetThresholds().GapReconciliationInterval())
}

// start runs the runner's goroutines until ctx ends, then unregisters it.
func (r *realmUsageRunner) start(ctx context.Context, repairEvery time.Duration) {
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); r.intakeLoop(ctx) }()
	go func() { defer wg.Done(); r.workLoop(ctx) }()
	go func() { defer wg.Done(); r.repairLoop(ctx, repairEvery) }()
	go func() {
		wg.Wait()
		realmUsageRunnersMu.Lock()
		if realmUsageRunners[r.chainID] == r {
			delete(realmUsageRunners, r.chainID)
		}
		realmUsageRunnersMu.Unlock()
		close(r.done)
	}()
}

// write runs one database write of the runner, unless its context ended,
// while no purge of the chain runs (database.WithRealmUsageWrite): a write
// after the chain was cancelled never lands, and a purge waits for the write
// in progress.
func (r *realmUsageRunner) write(fn func() error) error {
	return database.WithRealmUsageWrite(r.chainID, func() error {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		return fn()
	})
}

// WaitRealmUsageStopped waits, up to timeout, for the realm usage runner of
// chainID to stop after its context was cancelled, so no write of it lands
// after a purge of the chain. It reports whether no runner is left.
func WaitRealmUsageStopped(chainID string, timeout time.Duration) bool {
	r := getRealmUsageRunner(chainID)
	if r == nil {
		return true
	}
	select {
	case <-r.done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// observeRealmUsage hands block h of chainID to realm usage. live is true
// only for the realtime loop, which alone records flag changes, so the
// enable height is a height the loop reached when the flag was seen on.
// It reads memory only, never blocks and never fails.
func observeRealmUsage(chainID string, h int64, fb fetchedBlock, live bool) {
	r := getRealmUsageRunner(chainID)
	if r == nil {
		return
	}
	defer func() {
		if p := recover(); p != nil {
			log.Printf("[realmusage][%s] panic recovered at height %d: %v", chainID, h, p)
		}
	}()
	r.observe(h, fb, live)
}

func (r *realmUsageRunner) observe(h int64, fb fetchedBlock, live bool) {
	// Flags never loaded (the startup read failed): keep the state recorded
	// in the database rather than record a disable.
	on, known := realmUsageFlag(r.chainID)
	now := r.now()
	if fb.Time.After(now.Add(realmUsageMaxClockSkew)) {
		if on && len(fb.Txs) > 0 {
			log.Printf("[realmusage][%s] height %d has a block time in the future (%s): not counted", r.chainID, h, fb.Time.UTC())
		}
		return
	}
	if live && known {
		r.syncFlag(on, h, fb.Time)
	}
	if len(fb.Txs) == 0 {
		return
	}
	r.mu.Lock()
	enabled, from := r.enabled, r.enabledHeight
	r.mu.Unlock()
	if !enabled || h < from {
		return
	}
	if !on && known {
		// Recorded as enabled, but the flag is off: the realtime loop has
		// not recorded the disable yet (this block comes from a backfill).
		r.noteUncounted(fb.Time)
		return
	}
	if fb.Time.Before(database.RealmUsageRawCutoff(now, GetThresholds().RealmUsageRawRetentionDays)) {
		// Its rows would be pruned at once and never rolled up.
		r.noteUncounted(fb.Time)
		return
	}
	var size int64
	for _, tx := range fb.Txs {
		size += int64(len(tx))
	}
	if r.intakeBytes.Add(size) > realmUsageIntakeMaxBytes {
		r.intakeBytes.Add(-size)
		r.drop(h, fb.Time)
		return
	}
	select {
	case r.intake <- realmUsageEvent{kind: realmUsageBlockEvent, height: h, blockTime: fb.Time, txs: fb.Txs, size: size}:
	default:
		r.intakeBytes.Add(-size)
		r.drop(h, fb.Time)
	}
}

// syncFlag records in memory a flag change seen by the realtime loop at
// height h, and hands it to intake, which writes it. When intake is full,
// the change is not recorded and the next block tries again.
func (r *realmUsageRunner) syncFlag(on bool, h int64, blockTime time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var kind realmUsageEventKind
	switch {
	case on && !r.enabled:
		kind = realmUsageEnableEvent
	case !on && r.enabled:
		kind = realmUsageDisableEvent
	default:
		return
	}
	select {
	case r.intake <- realmUsageEvent{kind: kind, height: h, blockTime: blockTime}:
	default:
		return
	}
	if kind == realmUsageEnableEvent {
		r.enabled, r.enabledHeight = true, h
	} else {
		r.enabled = false
	}
}

// drop records a block intake could not take: its day becomes partial.
func (r *realmUsageRunner) drop(h int64, blockTime time.Time) {
	r.mu.Lock()
	r.dropped++
	n := r.dropped
	r.mu.Unlock()
	if n%realmUsageQueueSize == 1 {
		log.Printf("[realmusage][%s] intake full at height %d: %d blocks not counted so far", r.chainID, h, n)
	}
	r.noteUncounted(blockTime)
}

// noteUncounted remembers that a block of the day of t was not counted;
// intake marks the day partial.
func (r *realmUsageRunner) noteUncounted(t time.Time) {
	day := t.UTC().Format("2006-01-02")
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.marked[day] {
		return
	}
	if len(r.uncounted) < realmUsageMaxMarkedDays {
		r.uncounted[day] = t
	}
}

// flushUncounted marks partial the days noted by noteUncounted.
func (r *realmUsageRunner) flushUncounted() {
	r.mu.Lock()
	days := r.uncounted
	r.uncounted = map[string]time.Time{}
	r.mu.Unlock()
	for day, t := range days {
		err := r.write(func() error { return database.MarkRealmUsageDayUncounted(r.db, r.chainID, t) })
		r.mu.Lock()
		if err != nil {
			if len(r.uncounted) < realmUsageMaxMarkedDays {
				r.uncounted[day] = t
			}
		} else {
			if len(r.marked) >= realmUsageMaxMarkedDays {
				r.marked = map[string]bool{}
			}
			r.marked[day] = true
		}
		r.mu.Unlock()
		if err != nil {
			log.Printf("[realmusage][%s] %v", r.chainID, err)
		} else {
			log.Printf("[realmusage][%s] day %s partial: a block was not counted", r.chainID, day)
		}
	}
}

// claim marks h in flight; false if the worker or the repair holds it.
func (r *realmUsageRunner) claim(h int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.inflight[h] {
		return false
	}
	r.inflight[h] = true
	return true
}

func (r *realmUsageRunner) release(h int64) {
	r.mu.Lock()
	delete(r.inflight, h)
	r.mu.Unlock()
}

// active reports whether realm usage counts for the chain now.
func (r *realmUsageRunner) active() bool {
	r.mu.Lock()
	enabled := r.enabled
	r.mu.Unlock()
	on, known := realmUsageFlag(r.chainID)
	return enabled && (on || !known)
}

func (r *realmUsageRunner) intakeLoop(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			r.flushUncounted()
		case ev := <-r.intake:
			r.handleSafe(ev)
			r.flushUncounted()
		}
	}
}

func (r *realmUsageRunner) handleSafe(ev realmUsageEvent) {
	defer func() {
		if p := recover(); p != nil {
			log.Printf("[realmusage][%s] panic recovered at height %d: %v", r.chainID, ev.height, p)
		}
	}()
	r.handle(ev)
}

// handle writes one intake event.
func (r *realmUsageRunner) handle(ev realmUsageEvent) {
	switch ev.kind {
	case realmUsageEnableEvent:
		var row *database.RealmUsageChain
		err := r.write(func() (err error) {
			row, err = database.EnableRealmUsageChain(r.db, r.chainID, ev.height, ev.blockTime)
			return err
		})
		r.mu.Lock()
		if err != nil {
			// Undo, so the next realtime block tries again.
			r.enabled = false
		} else {
			r.enabledHeight = row.EnabledHeight
		}
		r.mu.Unlock()
		if err != nil {
			log.Printf("[realmusage][%s] cannot record the enable at height %d: %v", r.chainID, ev.height, err)
			return
		}
		log.Printf("[realmusage][%s] realm usage on from height %d", r.chainID, row.EnabledHeight)
	case realmUsageDisableEvent:
		if err := r.write(func() error {
			return database.DisableRealmUsageChain(r.db, r.chainID, ev.height, ev.blockTime)
		}); err != nil {
			r.mu.Lock()
			r.enabled = true
			r.mu.Unlock()
			log.Printf("[realmusage][%s] cannot record the disable at height %d: %v", r.chainID, ev.height, err)
			return
		}
		log.Printf("[realmusage][%s] realm usage off from height %d", r.chainID, ev.height)
	case realmUsageBlockEvent:
		r.intakeBytes.Add(-ev.size)
		if !r.active() {
			r.noteUncounted(ev.blockTime)
			return
		}
		txs := make([][]byte, len(ev.txs))
		for i, tx := range ev.txs {
			txs[i] = tx
		}
		var status string
		err := r.write(func() (err error) {
			status, err = database.QueueRealmUsageBlock(r.db, r.chainID, ev.height, ev.blockTime, txs)
			return err
		})
		if err != nil {
			log.Printf("[realmusage][%s] height %d not counted: %v", r.chainID, ev.height, err)
			r.noteUncounted(ev.blockTime)
			return
		}
		if status == database.RealmUsageBlockDone || !r.claim(ev.height) {
			return
		}
		select {
		case r.queue <- ev.height:
		default:
			// Stays pending, with its transactions, for the repair.
			r.release(ev.height)
		}
	}
}

func (r *realmUsageRunner) workLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case h := <-r.queue:
			if err := r.processSafe(ctx, h); err != nil && ctx.Err() == nil {
				log.Printf("[realmusage][%s] height %d left pending: %v", r.chainID, h, err)
			}
			r.release(h)
		}
	}
}

func (r *realmUsageRunner) processSafe(ctx context.Context, h int64) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic recovered: %v", p)
		}
	}()
	return r.process(ctx, h)
}

var errRealmUsageInactive = errors.New("realm usage is off")

// process fetches block_results for a pending height, decodes it with the
// height's kept transactions and stores its rows: the height becomes done.
// When block_results fails, it asks the tx-indexer for the same height
// instead. When both fail it stays pending. Nothing is called or written
// once realm usage is off or ctx has ended.
func (r *realmUsageRunner) process(ctx context.Context, h int64) error {
	if !r.active() {
		return errRealmUsageInactive
	}
	blockTime, keptTxs, ok, err := database.GetRealmUsagePendingBlock(r.db, r.chainID, h)
	if err != nil || !ok {
		return err
	}
	var txs []bfttypes.Tx
	if keptTxs != nil {
		txs = make([]bfttypes.Tx, len(keptTxs))
		for i, tx := range keptTxs {
			txs[i] = tx
		}
	} else {
		// Kept without its transactions (too large): fetch the block.
		if err := r.limiter.Wait(ctx); err != nil {
			return err
		}
		block, err := r.client.Block(h)
		if err != nil {
			return err
		}
		if block == nil || block.Block == nil {
			return fmt.Errorf("block %d: empty answer", h)
		}
		txs = block.Block.Data.Txs
	}
	if err := r.limiter.Wait(ctx); err != nil {
		return err
	}
	if !r.active() {
		return errRealmUsageInactive
	}
	source := database.RealmUsageSourceNode
	results, err := r.client.BlockResultsRaw(ctx, h)
	var b *realmusage.Block
	if err != nil {
		// Only a failed call falls back: an answer that does not match the
		// block (below) stays pending, so a node or decoder problem is
		// seen rather than hidden behind the indexer.
		if ctx.Err() != nil || r.indexer == nil {
			return err
		}
		var idxErr error
		if b, idxErr = r.indexer.block(ctx, h, txs, r.active); idxErr != nil {
			// Joined, so the repair still sees a node outage.
			return errors.Join(err, fmt.Errorf("tx-indexer: %w", idxErr))
		}
		source = database.RealmUsageSourceIndexer
		log.Printf("[realmusage][%s] height %d read from the tx-indexer: block_results failed: %v", r.chainID, h, err)
	} else {
		if err := checkBlockResultsHeight(results, h); err != nil {
			return err
		}
		if b, err = realmusage.DecodeBlock(h, txs, results); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.write(func() error { return realmusagestore.Store(r.db, r.chainID, blockTime, b, source) })
}

// checkBlockResultsHeight requires the height of a raw /block_results
// result to be h: the decoder skips its own check when the field is absent.
func checkBlockResultsHeight(results json.RawMessage, h int64) error {
	var head struct {
		Height json.RawMessage `json:"height"`
	}
	if err := json.Unmarshal(results, &head); err != nil {
		return fmt.Errorf("block_results: %w", err)
	}
	got, err := strconv.ParseInt(string(bytes.Trim(head.Height, `"`)), 10, 64)
	if err != nil || got != h {
		return fmt.Errorf("block_results: height %s, want %d", head.Height, h)
	}
	return nil
}

func (r *realmUsageRunner) repairLoop(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = time.Hour
	}
	wait := realmUsageRepairFirstDelay
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = every
		passCtx, cancel := context.WithTimeout(ctx, every)
		r.repairPass(passCtx)
		cancel()
	}
}

// repairPass retries the pending heights in the raw window, lowest first,
// skipping those the worker holds, until ctx ends, realm usage goes off,
// every endpoint is down or realmUsageRepairMaxFailures fail in a row.
// Returns how many heights it stored.
func (r *realmUsageRunner) repairPass(ctx context.Context) int {
	if !r.active() {
		return 0
	}
	now := r.now()
	since := database.RealmUsageRawCutoff(now, GetThresholds().RealmUsageRawRetentionDays)
	pending, err := database.ListRealmUsagePending(r.db, r.chainID, since, now.Add(realmUsageMaxClockSkew), realmUsageRepairBatch)
	if err != nil {
		log.Printf("[realmusage][%s] repair: %v", r.chainID, err)
		return 0
	}
	// Heights that failed in the last pass go last, in height order.
	heights := make([]int64, 0, len(pending))
	var retried []int64
	for _, p := range pending {
		if r.repairFailed[p.Height] {
			retried = append(retried, p.Height)
		} else {
			heights = append(heights, p.Height)
		}
	}
	heights = append(heights, retried...)
	failed := map[int64]bool{}
	for _, h := range retried {
		failed[h] = true // kept last until a pass stores it
	}
	stored, failures, outage := 0, 0, 0
	for _, h := range heights {
		if ctx.Err() != nil || !r.active() {
			break
		}
		if !r.claim(h) {
			continue
		}
		err := r.processSafe(ctx, h)
		r.release(h)
		if err == nil {
			stored, failures, outage = stored+1, 0, 0
			delete(failed, h)
			continue
		}
		if ctx.Err() != nil {
			break
		}
		failed[h] = true
		failures++
		if errors.Is(err, rpcpool.ErrAllEndpointsFailed) {
			outage++
		} else {
			outage = 0
		}
		if outage >= realmUsageRepairOutageStreak || failures >= realmUsageRepairMaxFailures {
			log.Printf("[realmusage][%s] repair stopped after %d failures: %v", r.chainID, failures, err)
			break
		}
		log.Printf("[realmusage][%s] repair: height %d left pending: %v", r.chainID, h, err)
	}
	r.repairFailed = failed
	if len(pending) > 0 {
		log.Printf("[realmusage][%s] repair: %d of %d pending heights stored", r.chainID, stored, len(pending))
	}
	return stored
}
