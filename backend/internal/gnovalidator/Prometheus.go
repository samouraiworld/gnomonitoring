package gnovalidator

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/samouraiworld/gnomonitoring/backend/internal"
	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/jobclock"
	"gorm.io/gorm"
)

type MissedBlockStat struct {
	Address string
	Moniker string
	Missed  int
}
type ConsecutiveMissedStat struct {
	Address string
	Moniker string
	Count   int
}

// prometheus var start and end block analyse
var (
	MissedBlocks = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_missed_blocks",
			Help: "Total number of blocks missed today by a validator",
		},
		[]string{"chain", "validator_address", "moniker"},
	)

	ConsecutiveMissedBlocks = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_consecutive_missed_blocks",
			Help: "Number of consecutive blocks missed by a validator",
		},
		[]string{"chain", "validator_address", "moniker"},
	)

	MissedBlocksWindow = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_missed_blocks_window",
			Help: "Number of blocks missed by a validator in the given time window (1h, 24h, 7d)",
		},
		[]string{"chain", "validator_address", "moniker", "window"},
	)

	ValidatorPrecommitLagMs = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_validator_precommit_lag_ms",
			Help: "Precommit signing lag in milliseconds relative to the earliest precommit of the same commit, by window (1h, 24h, 7d) and quantile (0.5, 0.9). Derived from validator-local clocks: use for trends, not as an absolute network delay",
		},
		[]string{"chain", "validator_address", "moniker", "window", "quantile"},
	)

	ValidatorLateForQuorumRatio = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_validator_late_for_quorum_ratio",
			Help: "Fraction (0-1) of a validator's signed blocks whose precommit came after the one that completed the +2/3 quorum, by window (1h, 24h, 7d). Not missed blocks: the precommit is in the canonical commit",
		},
		[]string{"chain", "validator_address", "moniker", "window"},
	)

	ValidatorParticipation = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_validator_participation_rate",
			Help: "Validator participation rate (%) over the sliding window",
		},
		[]string{"chain", "validator_address", "moniker"},
	)

	ValidatorUptime = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_validator_uptime",
			Help: "Validator uptime (%) over the last 500 blocks",
		},
		[]string{"chain", "validator_address", "moniker"},
	)

	ValidatorOperationTime = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_validator_operation_time",
			Help: "Days since the validator's last missed block, up to its latest block (0 while down, since first seen if it never missed one)",
		},
		[]string{"chain", "validator_address", "moniker"},
	)

	ValidatorTxContribution = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_validator_tx_contribution",
			Help: "Validator transaction contribution (%) in current month",
		},
		[]string{"chain", "validator_address", "moniker"},
	)

	ValidatorMissingBlocksMonth = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_validator_missing_blocks_month",
			Help: "Number of blocks missed by validator in current month",
		},
		[]string{"chain", "validator_address", "moniker"},
	)

	ValidatorFirstSeenUnix = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_validator_first_seen_unix",
			Help: "Unix timestamp of validator's first participation",
		},
		[]string{"chain", "validator_address", "moniker"},
	)

	// Phase 2: Chain-level metrics
	ChainActiveValidators = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_chain_active_validators",
			Help: "Number of active validators in the last 100 blocks",
		},
		[]string{"chain"},
	)

	ChainAvgParticipationRate = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_chain_avg_participation_rate",
			Help: "Average participation rate (%) across all validators in last 100 blocks",
		},
		[]string{"chain"},
	)

	ChainCurrentHeight = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_chain_current_height",
			Help: "Current block height of the chain",
		},
		[]string{"chain"},
	)

	// Phase 3: Alert metrics
	ActiveAlerts = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_active_alerts",
			Help: "Number of currently active (unresolved) alerts by severity level",
		},
		[]string{"chain", "level"},
	)

	AlertsTotal = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_alerts_total",
			Help: "Total number of alerts sent (cumulative)",
		},
		[]string{"chain", "level"},
	)

	// Phase 4: RPC-enriched metrics
	ValidatorVotingPower = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_validator_voting_power",
			Help: "Current voting power of each validator",
		},
		[]string{"chain", "validator_address", "moniker"},
	)

	ChainPeerCount = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_chain_peer_count",
			Help: "Number of connected peers",
		},
		[]string{"chain"},
	)

	ChainMempoolTxCount = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_chain_mempool_tx_count",
			Help: "Pending transactions in mempool",
		},
		[]string{"chain"},
	)

	ChainValsetSize = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_chain_valset_size",
			Help: "Number of active validators in current set",
		},
		[]string{"chain"},
	)

	// ChainBFTMarginPercent is the online voting power above the 2/3 quorum,
	// as a percentage of the total, over the BFT alert window. Zero or below
	// means the quorum is not met. Absent until a voting-power snapshot exists.
	ChainBFTMarginPercent = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "gnoland_chain_bft_margin_percent",
			Help: "Online voting power above the 2/3 quorum, in percent of total voting power",
		},
		[]string{"chain"},
	)

	initOnce sync.Once
)

func Init() {
	initOnce.Do(func() {
		prometheus.MustRegister(ValidatorParticipation)
		prometheus.MustRegister(MissedBlocks)
		prometheus.MustRegister(ConsecutiveMissedBlocks)
		prometheus.MustRegister(MissedBlocksWindow)
		prometheus.MustRegister(ValidatorUptime)
		prometheus.MustRegister(ValidatorOperationTime)
		prometheus.MustRegister(ValidatorTxContribution)
		prometheus.MustRegister(ValidatorMissingBlocksMonth)
		prometheus.MustRegister(ValidatorFirstSeenUnix)
		prometheus.MustRegister(ValidatorPrecommitLagMs)
		prometheus.MustRegister(ValidatorLateForQuorumRatio)
		// Phase 2: Chain metrics
		prometheus.MustRegister(ChainActiveValidators)
		prometheus.MustRegister(ChainAvgParticipationRate)
		prometheus.MustRegister(ChainCurrentHeight)
		// Phase 3: Alert metrics
		prometheus.MustRegister(ActiveAlerts)
		prometheus.MustRegister(AlertsTotal)
		// Phase 4: RPC-enriched metrics
		prometheus.MustRegister(ValidatorVotingPower)
		prometheus.MustRegister(ChainPeerCount)
		prometheus.MustRegister(ChainMempoolTxCount)
		prometheus.MustRegister(ChainValsetSize)
		prometheus.MustRegister(ChainBFTMarginPercent)
		// Outbound webhooks (defined in internal, which cannot import this
		// package).
		prometheus.MustRegister(internal.WebhookSendsUnsent)
		prometheus.MustRegister(internal.WebhooksAutoDisabled)
		prometheus.MustRegister(internal.WalletWebhooks)
	})
}

func StartPrometheusServer(port int) {

	// Exposure Prometheus
	addr := fmt.Sprintf(":%d", port)

	http.Handle("/metrics", promhttp.Handler())
	go func() {
		err := http.ListenAndServe(addr, nil)
		if err != nil {
			log.Fatalf("Error starting Prometheus metrics endpoint: %v", err)
		}
	}()
}

func UpdatePrometheusMetricsFromDB(db *gorm.DB, chainID string, ctxOpts ...context.Context) error {
	// Accept optional context; default to background if not provided.
	ctx := context.Background()
	if len(ctxOpts) > 0 && ctxOpts[0] != nil {
		ctx = ctxOpts[0]
	}

	// Use context-aware DB for all queries so they abort on timeout/cancellation.
	db = db.WithContext(ctx)

	log.Printf("[metrics][%s] updating", chainID)
	started := time.Now()

	// Blocker 1 fix: Delete stale per-validator metrics for this chain before
	// re-populating. If a validator disappeared since the last cycle, its old
	// gauge value is removed instead of lingering forever.
	chainLabel := prometheus.Labels{"chain": chainID}
	ValidatorParticipation.DeletePartialMatch(chainLabel)
	ValidatorUptime.DeletePartialMatch(chainLabel)
	ValidatorOperationTime.DeletePartialMatch(chainLabel)
	ValidatorTxContribution.DeletePartialMatch(chainLabel)
	ValidatorMissingBlocksMonth.DeletePartialMatch(chainLabel)
	ValidatorFirstSeenUnix.DeletePartialMatch(chainLabel)
	MissedBlocks.DeletePartialMatch(chainLabel)
	ConsecutiveMissedBlocks.DeletePartialMatch(chainLabel)
	MissedBlocksWindow.DeletePartialMatch(chainLabel)
	ValidatorPrecommitLagMs.DeletePartialMatch(chainLabel)
	ValidatorLateForQuorumRatio.DeletePartialMatch(chainLabel)

	// Looked up once and shared by every metric function below instead of each
	// one re-querying daily_participation_agregas independently — they all run
	// for the same chain in this one pass. A lookup failure degrades to the
	// zero time (treated as "nothing aggregated yet", i.e. unbounded fallback
	// scans for this cycle) rather than failing the whole update, consistent
	// with how the individual metric errors below are handled non-fatally.
	aggregatedThrough, err := database.GetAggregatedThrough(db, chainID)
	if err != nil {
		log.Printf("[metrics][%s] GetAggregatedThrough error: %v", chainID, err)
		aggregatedThrough = time.Time{}
	}

	// Phases 1-4 run concurrently. Each unit reads db/chainID and writes to its
	// own Prometheus vector (GaugeVec is safe for concurrent use), so there is no
	// shared mutable Go state between units. The DeletePartialMatch calls above
	// already ran synchronously. At most metricsQueryConcurrency units query the
	// database at once, so one update no longer opens ~13 heavy scans together;
	// StartMetricsUpdater processes chains sequentially.
	var wg sync.WaitGroup
	run := limitedRunner(&wg, metricsQueryConcurrency, func(r any) {
		log.Printf("[metrics][%s] metric goroutine panic recovered: %v", chainID, r)
	})

	// Phase 1: Base validator metrics (non-critical errors logged, execution continues)

	// ValidatorParticipation (current calendar month)
	run(func() {
		participationRates, err := database.GetCurrentPeriodParticipationRate(db, chainID, "current_month", aggregatedThrough)
		if err != nil {
			log.Printf("[metrics][%s] ValidatorParticipation error: %v", chainID, err)
			return
		}
		for _, stat := range participationRates {
			ValidatorParticipation.WithLabelValues(chainID, stat.Addr, stat.Moniker).Set(stat.ParticipationRate)
		}
	})

	// MissedBlocks
	run(func() {
		missedStats, err := CalculateMissedBlocks(db, chainID)
		if err != nil {
			log.Printf("[metrics][%s] MissedBlocks error: %v", chainID, err)
			return
		}
		for _, stat := range missedStats {
			MissedBlocks.WithLabelValues(chainID, stat.Address, stat.Moniker).Set(float64(stat.Missed))
		}
	})

	// ConsecutiveMissedBlocks
	run(func() {
		consecutiveStats, err := CalculateConsecutiveMissedBlocks(db, chainID)
		if err != nil {
			log.Printf("[metrics][%s] ConsecutiveMissedBlocks error: %v", chainID, err)
			return
		}
		for _, stat := range consecutiveStats {
			ConsecutiveMissedBlocks.WithLabelValues(chainID, stat.Address, stat.Moniker).Set(float64(stat.Count))
		}
	})

	// MissedBlocksWindow (1h, 24h, 7d) — one scan for all three windows.
	run(func() {
		multi, err := database.GetMissedBlocksMultiWindow(db, chainID)
		if err != nil {
			log.Printf("[metrics][%s] MissedBlocksWindow error: %v", chainID, err)
			return
		}
		for _, s := range multi {
			MissedBlocksWindow.WithLabelValues(chainID, s.Addr, s.Moniker, "1h").Set(float64(s.Missed1h))
			MissedBlocksWindow.WithLabelValues(chainID, s.Addr, s.Moniker, "24h").Set(float64(s.Missed24h))
			MissedBlocksWindow.WithLabelValues(chainID, s.Addr, s.Moniker, "7d").Set(float64(s.Missed7d))
		}
	})

	// Precommit signing latency (1h, 24h, 7d) — one scan for all windows.
	// A window without samples emits no series rather than a misleading 0.
	run(func() {
		stats, err := database.GetPrecommitLatencyMultiWindow(db, chainID)
		if err != nil {
			log.Printf("[metrics][%s] PrecommitLatency error: %v", chainID, err)
			return
		}
		for _, s := range stats {
			windows := []struct {
				name            string
				p50, p90, ratio *float64
			}{
				{"1h", s.LagP50_1h, s.LagP90_1h, s.LateRatio1h},
				{"24h", s.LagP50_24h, s.LagP90_24h, s.LateRatio24h},
				{"7d", s.LagP50_7d, s.LagP90_7d, s.LateRatio7d},
			}
			for _, w := range windows {
				if w.p50 != nil {
					ValidatorPrecommitLagMs.WithLabelValues(chainID, s.Addr, s.Moniker, w.name, "0.5").Set(*w.p50)
				}
				if w.p90 != nil {
					ValidatorPrecommitLagMs.WithLabelValues(chainID, s.Addr, s.Moniker, w.name, "0.9").Set(*w.p90)
				}
				if w.ratio != nil {
					ValidatorLateForQuorumRatio.WithLabelValues(chainID, s.Addr, s.Moniker, w.name).Set(*w.ratio)
				}
			}
		}
	})

	// ValidatorUptime (last 500 blocks)
	run(func() {
		uptimeStats, err := database.UptimeMetricsaddr(db, chainID, aggregatedThrough)
		if err != nil {
			log.Printf("[metrics][%s] ValidatorUptime error: %v", chainID, err)
			return
		}
		for _, stat := range uptimeStats {
			ValidatorUptime.WithLabelValues(chainID, stat.Addr, stat.Moniker).Set(stat.Uptime)
		}
	})

	// ValidatorOperationTime (last_seen - last_down, in days)
	run(func() {
		operationStats, err := database.OperationTimeMetricsaddr(db, chainID, aggregatedThrough)
		if err != nil {
			log.Printf("[metrics][%s] OperationTime error: %v", chainID, err)
			return
		}
		for _, stat := range operationStats {
			ValidatorOperationTime.WithLabelValues(chainID, stat.Addr, stat.Moniker).Set(stat.DaysDiff)
		}
	})

	// ValidatorTxContribution (current month)
	run(func() {
		txStats, err := database.TxContrib(db, chainID, "current_month", aggregatedThrough)
		if err != nil {
			log.Printf("[metrics][%s] TxContribution error: %v", chainID, err)
			return
		}
		allZero := true
		for _, s := range txStats {
			if s.TxContrib > 0 {
				allZero = false
				break
			}
		}
		if len(txStats) > 0 && allZero {
			log.Printf("[metrics][%s] TxContribution: all zero — proposer data may be missing", chainID)
		}
		for _, stat := range txStats {
			ValidatorTxContribution.WithLabelValues(chainID, stat.Addr, stat.Moniker).Set(stat.TxContrib)
		}
	})

	// ValidatorMissingBlocksMonth (current month)
	run(func() {
		missingStats, err := database.MissingBlock(db, chainID, "current_month", aggregatedThrough)
		if err != nil {
			log.Printf("[metrics][%s] MissingBlocksMonth error: %v", chainID, err)
			return
		}
		for _, stat := range missingStats {
			ValidatorMissingBlocksMonth.WithLabelValues(chainID, stat.Addr, stat.Moniker).Set(float64(stat.MissingBlock))
		}
	})

	// ValidatorFirstSeenUnix (unix timestamp of first participation)
	run(func() {
		firstSeenStats, err := database.GetFirstSeen(db, chainID, aggregatedThrough)
		if err != nil {
			log.Printf("[metrics][%s] FirstSeen error: %v", chainID, err)
			return
		}
		for _, stat := range firstSeenStats {
			// Parse the date string returned from SQL (format: "YYYY-MM-DD HH:MM:SS" or with timezone)
			var t time.Time
			layouts := []string{
				time.RFC3339,                // Postgres returns ::date as RFC3339 (e.g. 2026-06-01T00:00:00Z)
				"2006-01-02 15:04:05-07:00", // with timezone
				"2006-01-02 15:04:05",       // without timezone
				"2006-01-02",                // date only (from daily_participation_agregas.block_date)
			}
			var parseErr error
			for _, layout := range layouts {
				t, parseErr = time.Parse(layout, stat.FirstSeen)
				if parseErr == nil {
					break
				}
			}
			if parseErr != nil {
				log.Printf("[metrics][%s] failed to parse first_seen date for %s: %v", chainID, stat.Addr, parseErr)
				continue
			}
			ValidatorFirstSeenUnix.WithLabelValues(chainID, stat.Addr, stat.Moniker).Set(float64(t.Unix()))
		}
	})

	// Phase 2: Chain-level metrics (three small queries grouped in one unit)
	run(func() {
		if activeCount, err := database.GetActiveValidatorCount(db, chainID); err != nil {
			log.Printf("[metrics][%s] ActiveValidatorCount error: %v", chainID, err)
		} else {
			ChainActiveValidators.WithLabelValues(chainID).Set(float64(activeCount))
		}

		if avgRate, err := database.GetAvgParticipationRate(db, chainID); err != nil {
			log.Printf("[metrics][%s] AvgParticipation error: %v", chainID, err)
		} else {
			ChainAvgParticipationRate.WithLabelValues(chainID).Set(avgRate)
		}

		if height, err := database.GetCurrentChainHeight(db, chainID); err != nil {
			log.Printf("[metrics][%s] CurrentHeight error: %v", chainID, err)
		} else {
			ChainCurrentHeight.WithLabelValues(chainID).Set(float64(height))
		}
	})

	// Phase 3: Alert metrics
	run(func() {
		for _, level := range []string{"CRITICAL", "WARNING"} {
			alertActiveCount, err := database.GetActiveAlertCount(db, chainID, level)
			if err != nil {
				log.Printf("[metrics][%s] ActiveAlerts[%s] error: %v", chainID, level, err)
				continue
			}
			ActiveAlerts.WithLabelValues(chainID, level).Set(float64(alertActiveCount))

			totalCount, err := database.GetTotalAlertCount(db, chainID, level)
			if err != nil {
				log.Printf("[metrics][%s] TotalAlerts[%s] error: %v", chainID, level, err)
				continue
			}
			AlertsTotal.WithLabelValues(chainID, level).Set(float64(totalCount))
		}

		// Latency alerts are counted on their own levels: "active" here means
		// the validator's latest LATENCY/LATENCY_RESOLVED row is a LATENCY.
		if latencyActive, err := database.GetActiveLatencyAlertCount(db, chainID); err != nil {
			log.Printf("[metrics][%s] ActiveAlerts[LATENCY] error: %v", chainID, err)
		} else {
			ActiveAlerts.WithLabelValues(chainID, "LATENCY").Set(float64(latencyActive))
		}
		if latencyTotal, err := database.GetTotalAlertCount(db, chainID, "LATENCY"); err != nil {
			log.Printf("[metrics][%s] TotalAlerts[LATENCY] error: %v", chainID, err)
		} else {
			AlertsTotal.WithLabelValues(chainID, "LATENCY").Set(float64(latencyTotal))
		}
	})

	// Phase 4: RPC-enriched metrics (voting power, peer count, mempool, valset size)
	run(func() {
		snap := FetchChainHealthSnapshot(db, chainID)
		if !snap.RPCReachable {
			log.Printf("[metrics][%s] RPC unreachable, skipping Phase 4 metrics", chainID)
			return
		}
		monikerMap := GetMonikerMap(chainID)

		ValidatorVotingPower.DeletePartialMatch(chainLabel)
		for _, v := range snap.ValidatorSet {
			moniker := monikerMap[v.Address]
			ValidatorVotingPower.WithLabelValues(chainID, v.Address, moniker).Set(float64(v.VotingPower))
		}

		ChainPeerCount.WithLabelValues(chainID).Set(float64(snap.PeerCount))
		ChainMempoolTxCount.WithLabelValues(chainID).Set(float64(snap.MempoolTxCount))
		ChainValsetSize.WithLabelValues(chainID).Set(float64(len(snap.ValidatorSet)))
	})

	wg.Wait()

	log.Printf("[metrics][%s] update complete in %v", chainID, time.Since(started).Round(time.Millisecond))
	return nil
}

// metricsQueryConcurrency caps the metric units of one chain update that query
// the database at the same time.
const metricsQueryConcurrency = 4

// limitedRunner returns a function that runs fn in a goroutine tracked by wg,
// with at most limit of them running fn at once. A panic in fn is recovered and
// handed to onPanic.
func limitedRunner(wg *sync.WaitGroup, limit int, onPanic func(any)) func(fn func()) {
	sem := make(chan struct{}, limit)
	return func(fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			defer func() {
				if r := recover(); r != nil {
					onPanic(r)
				}
			}()
			fn()
		}()
	}
}

// metricsTimeout is the maximum duration allowed for a full metrics update cycle
// (all chains combined). Chains are processed one after another, so a per-chain
// timeout would let a slow chain push the later ones past their own deadline;
// a single global timeout is simpler and correct.
const metricsTimeout = 10 * time.Minute

func StartMetricsUpdater(db *gorm.DB) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[metrics] panic recovered: %v", r)
			}
		}()

		// The first cycle runs right away so the gauges are populated after a
		// restart; later cycles run on the metrics phase of the shared
		// 5-minute plan (see jobclock), away from the latency and valset jobs.
		log.Printf("[metrics] started, chains: %v, cycle every %v at +%v",
			internal.EnabledChainsSnapshot(), jobclock.Cycle, jobclock.MetricsOffset())

		for {
			ctx, cancel := context.WithTimeout(context.Background(), metricsTimeout)

			for _, chainID := range internal.EnabledChainsSnapshot() {
				func(cid string) {
					defer func() {
						if r := recover(); r != nil {
							log.Printf("[metrics][%s] panic recovered: %v", cid, r)
						}
					}()

					if err := UpdatePrometheusMetricsFromDB(db, cid, ctx); err != nil {
						if ctx.Err() != nil {
							log.Printf("[metrics] cycle timed out after %v, remaining chains skipped", metricsTimeout)
						} else {
							log.Printf("[metrics][%s] update failed: %v", cid, err)
						}
					}
				}(chainID)

				// Stop processing remaining chains if the cycle deadline is exceeded.
				if ctx.Err() != nil {
					break
				}
			}

			cancel()
			time.Sleep(jobclock.UntilNext(time.Now(), jobclock.Cycle, jobclock.MetricsOffset()))
		}
	}()
}
