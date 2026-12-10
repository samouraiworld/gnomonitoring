package gnovalidator

import (
	"context"
	"errors"
	"log"
	"sync"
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

// Realm usage (spec "realm usage", section 5). The single block path
// (fetchBlockParticipation, through the realtime loop, the backfills and the
// gap repair) hands every block to observeRealmUsage after its participation
// is handled. For a chain whose flag realm_usage_enabled.<chain_id> is on, a
// block with transactions costs one block_results call, made by a per-chain
// worker: the block call is the one participation already made. A block
// without transactions costs nothing, and the number of realms, functions or
// callers never adds a call. Participation never waits on realm usage.
const (
	// realmUsageCallsPerSecond caps block_results calls per chain, whatever
	// the backfill workers do. The gap repair takes one more token for the
	// block call of each pending height it retries.
	realmUsageCallsPerSecond = 5
	// realmUsageQueueSize bounds the heights waiting for the worker. A full
	// queue leaves the height pending, for the gap repair.
	realmUsageQueueSize = 512
	// realmUsageRepairBatch caps the pending heights one gap repair pass
	// retries (about 33 minutes at the rate limit).
	realmUsageRepairBatch = 5000
)

// realmUsageJob is one block with transactions waiting for block_results.
type realmUsageJob struct {
	height    int64
	blockTime time.Time
	txs       []bfttypes.Tx
}

// realmUsageRunner is the realm usage state of one chain.
type realmUsageRunner struct {
	chainID string
	db      *gorm.DB
	client  chainquery.Client
	limiter *rate.Limiter
	queue   chan realmUsageJob
	now     func() time.Time

	mu sync.Mutex
	// enabled mirrors realm_usage_chains: realm usage is on since
	// enabledHeight. Only the realtime loop changes it, on a flag change.
	enabled       bool
	enabledHeight int64
	// tooOldDays holds the days already marked partial because a block of
	// the day was older than the raw window.
	tooOldDays map[string]bool
	// dropped counts the heights left pending because the queue was full,
	// for a log line every realmUsageQueueSize heights.
	dropped int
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

func newRealmUsageRunner(db *gorm.DB, chainID string, client chainquery.Client) *realmUsageRunner {
	return &realmUsageRunner{
		chainID:    chainID,
		db:         db,
		client:     client,
		limiter:    rate.NewLimiter(rate.Limit(realmUsageCallsPerSecond), 1),
		queue:      make(chan realmUsageJob, realmUsageQueueSize),
		now:        time.Now,
		tooOldDays: map[string]bool{},
	}
}

// StartRealmUsage registers the realm usage runner of chainID and starts its
// worker until ctx ends. It runs before the participation loop, so no block
// of that loop is missed. With the flag off the runner makes no RPC call and
// no database write.
func StartRealmUsage(ctx context.Context, db *gorm.DB, chainID string, client chainquery.Client) {
	r := newRealmUsageRunner(db, chainID, client)
	if row, err := database.GetRealmUsageChain(db, chainID); err != nil {
		// Unknown state: the first realtime block with the flag on records
		// the enable again, which keeps an existing row unchanged.
		log.Printf("[realmusage][%s] cannot read the enable state: %v", chainID, err)
	} else if row != nil && row.DisabledAt == nil {
		r.enabled, r.enabledHeight = true, row.EnabledHeight
	}
	realmUsageRunnersMu.Lock()
	realmUsageRunners[chainID] = r
	realmUsageRunnersMu.Unlock()

	go func() {
		defer func() {
			realmUsageRunnersMu.Lock()
			if realmUsageRunners[chainID] == r {
				delete(realmUsageRunners, chainID)
			}
			realmUsageRunnersMu.Unlock()
		}()
		r.run(ctx)
	}()
}

func (r *realmUsageRunner) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-r.queue:
			r.processSafe(ctx, j)
		}
	}
}

// observeRealmUsage hands block h of chainID to realm usage. live is true
// only for the realtime loop, which alone records flag changes, so the
// enable height is a height the loop reached when the flag was seen on.
// It never fails and never blocks on RPC.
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
	t := GetThresholds()
	on := realmUsageEnabled(r.chainID)
	if live {
		r.syncFlag(on, h, fb.Time)
	}
	if !on || len(fb.Txs) == 0 {
		return
	}
	r.mu.Lock()
	enabled, from := r.enabled, r.enabledHeight
	r.mu.Unlock()
	if !enabled || h < from {
		return
	}
	if fb.Time.Before(database.RealmUsageRawCutoff(r.now(), t.RealmUsageRawRetentionDays)) {
		r.markTooOld(h, fb.Time)
		return
	}
	// Pending first: the height survives a full queue, a failed call and a
	// restart, and the gap repair retries it.
	if err := database.MarkRealmUsageBlockPending(r.db, r.chainID, h, fb.Time); err != nil {
		log.Printf("[realmusage][%s] cannot mark height %d pending: %v", r.chainID, h, err)
	}
	select {
	case r.queue <- realmUsageJob{height: h, blockTime: fb.Time, txs: fb.Txs}:
	default:
		r.mu.Lock()
		r.dropped++
		n := r.dropped
		r.mu.Unlock()
		if n%realmUsageQueueSize == 1 {
			log.Printf("[realmusage][%s] queue full at height %d: %d heights left pending for the gap repair", r.chainID, h, n)
		}
	}
}

// syncFlag records a flag change seen by the realtime loop at height h,
// dated by the block time: the partial days are the days of the blocks, even
// when the loop is behind the chain.
func (r *realmUsageRunner) syncFlag(on bool, h int64, blockTime time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case on && !r.enabled:
		row, err := database.EnableRealmUsageChain(r.db, r.chainID, h, blockTime)
		if err != nil {
			log.Printf("[realmusage][%s] cannot record the enable at height %d, retrying on the next block: %v", r.chainID, h, err)
			return
		}
		r.enabled, r.enabledHeight = true, row.EnabledHeight
		log.Printf("[realmusage][%s] realm usage on from height %d", r.chainID, row.EnabledHeight)
	case !on && r.enabled:
		if err := database.DisableRealmUsageChain(r.db, r.chainID, h, blockTime); err != nil {
			log.Printf("[realmusage][%s] cannot record the disable at height %d, retrying on the next block: %v", r.chainID, h, err)
			return
		}
		r.enabled = false
		log.Printf("[realmusage][%s] realm usage off from height %d", r.chainID, h)
	}
}

// markTooOld marks the day of a block older than the raw window partial:
// its rows would be pruned at once and never rolled up.
func (r *realmUsageRunner) markTooOld(h int64, blockTime time.Time) {
	day := blockTime.UTC().Format("2006-01-02")
	r.mu.Lock()
	seen := r.tooOldDays[day]
	r.tooOldDays[day] = true
	r.mu.Unlock()
	if seen {
		return
	}
	log.Printf("[realmusage][%s] height %d is older than the raw window: day %s not counted", r.chainID, h, day)
	if err := database.MarkRealmUsageDaysPartial(r.db, r.chainID, blockTime, blockTime); err != nil {
		log.Printf("[realmusage][%s] %v", r.chainID, err)
		r.mu.Lock()
		delete(r.tooOldDays, day)
		r.mu.Unlock()
	}
}

func (r *realmUsageRunner) processSafe(ctx context.Context, j realmUsageJob) {
	defer func() {
		if p := recover(); p != nil {
			log.Printf("[realmusage][%s] panic recovered at height %d: %v", r.chainID, j.height, p)
		}
	}()
	if err := r.process(ctx, j); err != nil && ctx.Err() == nil {
		log.Printf("[realmusage][%s] height %d left pending: %v", r.chainID, j.height, err)
	}
}

// process fetches block_results for one block, decodes it and stores its
// rows; the height becomes done. On any failure the height stays pending.
func (r *realmUsageRunner) process(ctx context.Context, j realmUsageJob) error {
	if err := r.limiter.Wait(ctx); err != nil {
		return err
	}
	results, err := r.client.BlockResultsRaw(j.height)
	if err == nil {
		var b *realmusage.Block
		if b, err = realmusage.DecodeBlock(j.height, j.txs, results); err == nil {
			err = realmusagestore.Store(r.db, r.chainID, j.blockTime, b)
		}
	}
	if err != nil {
		// Already pending unless that write failed in observe: try again.
		if markErr := database.MarkRealmUsageBlockPending(r.db, r.chainID, j.height, j.blockTime); markErr != nil {
			err = errors.Join(err, markErr)
		}
		return err
	}
	return nil
}

// repairRealmUsagePending retries, for one chain with realm usage on, the
// pending heights inside the raw window, lowest first: one block call and
// one block_results call each, under the chain's rate limit. It stops early
// when ctx ends or every RPC endpoint is down. Returns how many heights it
// stored.
func repairRealmUsagePending(ctx context.Context, chainID string) int {
	r := getRealmUsageRunner(chainID)
	if r == nil {
		return 0
	}
	t := GetThresholds()
	r.mu.Lock()
	enabled := r.enabled
	r.mu.Unlock()
	if !realmUsageEnabled(chainID) || !enabled {
		return 0
	}
	since := database.RealmUsageRawCutoff(r.now(), t.RealmUsageRawRetentionDays)
	pending, err := database.ListRealmUsagePending(r.db, chainID, since, realmUsageRepairBatch)
	if err != nil {
		log.Printf("[realmusage][%s] repair: %v", chainID, err)
		return 0
	}
	stored := 0
	for _, p := range pending {
		if err := r.limiter.Wait(ctx); err != nil {
			break
		}
		block, err := r.client.Block(p.Height)
		if err != nil || block == nil || block.Block == nil {
			if errors.Is(err, rpcpool.ErrAllEndpointsFailed) {
				log.Printf("[realmusage][%s] repair stopped: %v", chainID, err)
				break
			}
			log.Printf("[realmusage][%s] repair: block %d: %v", chainID, p.Height, err)
			continue
		}
		job := realmUsageJob{height: p.Height, blockTime: block.Block.Header.Time, txs: block.Block.Data.Txs}
		if err := r.process(ctx, job); err != nil {
			if errors.Is(err, rpcpool.ErrAllEndpointsFailed) {
				log.Printf("[realmusage][%s] repair stopped: %v", chainID, err)
				break
			}
			if ctx.Err() == nil {
				log.Printf("[realmusage][%s] repair: height %d left pending: %v", chainID, p.Height, err)
			}
			continue
		}
		stored++
	}
	if len(pending) > 0 {
		log.Printf("[realmusage][%s] repair: %d of %d pending heights stored", chainID, stored, len(pending))
	}
	return stored
}
