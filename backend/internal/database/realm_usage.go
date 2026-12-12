package database

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// realmUsageInsertBatch caps the rows of one INSERT (Postgres allows 65535
// bind parameters; realm_msgs has 15 columns).
const realmUsageInsertBatch = 1000

// realmUsagePruneBatch caps the rows of one DELETE, as PruneRawData does for
// daily_participations, to keep each transaction short.
const realmUsagePruneBatch = 10_000

// Retention bounds, in days. Raw rows are rolled up every hour, day by day,
// so their retention stays short; the daily tables can keep up to 100 years
// (a larger value would overflow the cutoff timestamp).
const (
	RealmUsageMinRetentionDays    = 3
	RealmUsageMaxRawRetentionDays = 90
	RealmUsageMaxRetentionDays    = 36_500
)

// Caps on the text of the raw rows. Paths, function names and callers come
// from transactions anyone can send; a longer key would not fit a btree index
// entry (about 2.7 kB) and would fail the daily rollup.
const (
	maxRealmPkgPathBytes = 512
	maxRealmFuncBytes    = 256
	maxRealmAddressBytes = 128
	maxRealmKindBytes    = 128
)

// maxRealmAmount caps gas, fee, storage and deposit values of one row, so
// that daily sums stay far below the bigint range even when a block holds
// absurd values.
const maxRealmAmount = 1_000_000_000_000

// Message types of realm_msgs.msg_type the rollup reads. They are the
// values of realmusage.MsgKind (the realmusagestore tests check it); this
// package does not import the decoder, so the binary links it only where
// blocks are decoded.
const (
	RealmMsgTypeCall = "call"
	RealmMsgTypeRun  = "run"
)

// Package changes recorded in realm_packages.
const (
	RealmPackageAdded    = "added"
	RealmPackageEnabled  = "enabled"
	RealmPackageRejected = "rejected"
)

// RealmPackageChange is one successful MsgAddPackage, MsgEnablePackage or
// MsgRejectPackage of a block.
type RealmPackageChange struct {
	PkgPath string
	// Change is RealmPackageAdded, RealmPackageEnabled or RealmPackageRejected.
	Change string
	// Creator, FileCount and SourceBytes are set for RealmPackageAdded only.
	Creator     string
	FileCount   int
	SourceBytes int64
}

// RealmUsageRecords holds the rows of one block. StoreRealmUsageBlock sets
// their ChainID, Height, BlockTime and Source.
type RealmUsageRecords struct {
	// Source is where the rows came from: RealmUsageSourceNode (the default
	// when empty) or RealmUsageSourceIndexer.
	Source   string
	Msgs     []RealmMsg
	Storage  []RealmStorageEvent
	Packages []RealmPackageChange
}

// MarkRealmUsageBlockPending records a height with transactions whose
// records are not stored yet, without its transactions. See
// QueueRealmUsageBlock.
func MarkRealmUsageBlockPending(db *gorm.DB, chainID string, height int64, blockTime time.Time) error {
	_, err := QueueRealmUsageBlock(db, chainID, height, blockTime, nil)
	return err
}

// maxRealmTxsBytes caps the transactions kept with a pending height. A
// larger block is kept without them: its retry fetches the block again.
const maxRealmTxsBytes = 16 << 20

// QueueRealmUsageBlock records a height with transactions whose records are
// not stored yet, and keeps txs with it (when they fit maxRealmTxsBytes) so
// a retry needs only block_results. It returns the status of the height:
// RealmUsageBlockDone when it was already stored (left unchanged), else
// RealmUsageBlockPending. A pending height without transactions gets them.
// A new pending height queues its day for a rollup, which counts it in the
// day's pending heights.
func QueueRealmUsageBlock(db *gorm.DB, chainID string, height int64, blockTime time.Time, txs [][]byte) (string, error) {
	if chainID == "" || height <= 0 || !validRealmBlockTime(blockTime) {
		return "", fmt.Errorf("QueueRealmUsageBlock: invalid chain %q, height %d or block time %s", chainID, height, blockTime)
	}
	var encoded []byte
	if len(txs) > 0 {
		size := 0
		for _, t := range txs {
			size += len(t)
		}
		if size <= maxRealmTxsBytes {
			var err error
			if encoded, err = json.Marshal(txs); err != nil {
				return "", fmt.Errorf("QueueRealmUsageBlock(%s, %d): encode txs: %w", chainID, height, err)
			}
		}
	}
	status := RealmUsageBlockDone
	err := db.Transaction(func(tx *gorm.DB) error {
		var rows []struct {
			Inserted bool
		}
		// No row back: the height is done. xmax = 0 tells an insert from an
		// update of a pending row.
		if err := tx.Raw(`
			INSERT INTO realm_usage_blocks (chain_id, height, block_time, status, txs) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (chain_id, height) DO UPDATE SET txs = COALESCE(realm_usage_blocks.txs, excluded.txs)
			WHERE realm_usage_blocks.status = ?
			RETURNING (xmax = 0) AS inserted`,
			chainID, height, blockTime.UTC(), RealmUsageBlockPending, encoded, RealmUsageBlockPending).Scan(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		status = RealmUsageBlockPending
		if !rows[0].Inserted {
			return nil
		}
		return touchRealmUsageDay(tx, chainID, blockTime)
	})
	if err != nil {
		return "", fmt.Errorf("QueueRealmUsageBlock(%s, %d): %w", chainID, height, err)
	}
	return status, nil
}

// GetRealmUsagePendingBlock returns a pending height of chainID with its
// kept transactions (nil when none were kept). ok is false when the height
// is not pending (unknown or done).
func GetRealmUsagePendingBlock(db *gorm.DB, chainID string, height int64) (blockTime time.Time, txs [][]byte, ok bool, err error) {
	var rows []RealmUsageBlock
	if err = db.Where("chain_id = ? AND height = ? AND status = ?", chainID, height, RealmUsageBlockPending).
		Limit(1).Find(&rows).Error; err != nil {
		return time.Time{}, nil, false, fmt.Errorf("GetRealmUsagePendingBlock(%s, %d): %w", chainID, height, err)
	}
	if len(rows) == 0 {
		return time.Time{}, nil, false, nil
	}
	if len(rows[0].Txs) > 0 {
		if json.Unmarshal(rows[0].Txs, &txs) != nil {
			// Unreadable: the caller fetches the block instead.
			txs = nil
		}
	}
	return rows[0].BlockTime, txs, true, nil
}

// StoreRealmUsageBlock stores the records of one block and marks the height
// done, in one transaction. The raw rows of the height are replaced, so a
// block decoded again (after a decoder fix, or a retry after a partial RPC
// answer) overwrites the earlier rows; storing the same block again gives the
// same rows. The block row is set done with the same block_time, and package
// heights only move forward. The ChainID, Height and
// BlockTime of every row are set here, and text and amounts are cleaned (see
// cleanRealmText and clampRealmAmount).
func StoreRealmUsageBlock(db *gorm.DB, chainID string, height int64, blockTime time.Time, rec RealmUsageRecords) error {
	if chainID == "" || height <= 0 || !validRealmBlockTime(blockTime) {
		return fmt.Errorf("StoreRealmUsageBlock: invalid chain %q, height %d or block time %s", chainID, height, blockTime)
	}
	source := rec.Source
	if source == "" {
		source = RealmUsageSourceNode
	}
	if source != RealmUsageSourceNode && source != RealmUsageSourceIndexer {
		return fmt.Errorf("StoreRealmUsageBlock: invalid source %q", rec.Source)
	}
	blockTime = blockTime.UTC()
	msgs := make([]RealmMsg, len(rec.Msgs))
	for i, m := range rec.Msgs {
		m.ChainID, m.Height, m.BlockTime, m.Source = chainID, height, blockTime, source
		m.MsgType = cleanRealmText(m.MsgType, maxRealmKindBytes)
		m.PkgPath = cleanRealmText(m.PkgPath, maxRealmPkgPathBytes)
		m.Func = cleanRealmText(m.Func, maxRealmFuncBytes)
		m.Caller = cleanRealmText(m.Caller, maxRealmAddressBytes)
		m.ErrorKind = cleanRealmText(m.ErrorKind, maxRealmKindBytes)
		m.GasUsedShare = clampRealmAmount(m.GasUsedShare, false)
		m.FeeUgnot = clampRealmAmount(m.FeeUgnot, false)
		msgs[i] = m
	}
	storage := make([]RealmStorageEvent, len(rec.Storage))
	for i, e := range rec.Storage {
		e.ChainID, e.Height, e.BlockTime, e.Source = chainID, height, blockTime, source
		e.PkgPath = cleanRealmText(e.PkgPath, maxRealmPkgPathBytes)
		e.BytesDelta = clampRealmAmount(e.BytesDelta, true)
		e.DepositDeltaUgnot = clampRealmAmount(e.DepositDeltaUgnot, true)
		storage[i] = e
	}

	err := db.Transaction(func(tx *gorm.DB) error {
		for _, table := range []string{"realm_msgs", "realm_storage_events"} {
			if err := tx.Exec(`DELETE FROM `+table+` WHERE chain_id = ? AND height = ?`, chainID, height).Error; err != nil {
				return fmt.Errorf("replace %s: %w", table, err)
			}
		}
		if len(msgs) > 0 {
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).
				CreateInBatches(msgs, realmUsageInsertBatch).Error; err != nil {
				return fmt.Errorf("insert realm_msgs: %w", err)
			}
		}
		if len(storage) > 0 {
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).
				CreateInBatches(storage, realmUsageInsertBatch).Error; err != nil {
				return fmt.Errorf("insert realm_storage_events: %w", err)
			}
		}
		for _, p := range rec.Packages {
			if err := upsertRealmPackage(tx, chainID, height, p); err != nil {
				return err
			}
		}
		// The block row follows the raw rows: done, with their block_time.
		if err := tx.Exec(`
			INSERT INTO realm_usage_blocks (chain_id, height, block_time, status) VALUES (?, ?, ?, ?)
			ON CONFLICT (chain_id, height) DO UPDATE SET status = excluded.status, block_time = excluded.block_time, txs = NULL`,
			chainID, height, blockTime, RealmUsageBlockDone).Error; err != nil {
			return fmt.Errorf("upsert realm_usage_blocks: %w", err)
		}
		// Last, so the day row stays locked only briefly: a rollup of the
		// same day waits on it at most this long.
		return touchRealmUsageDay(tx, chainID, blockTime)
	})
	if err != nil {
		return fmt.Errorf("StoreRealmUsageBlock(%s, %d): %w", chainID, height, err)
	}
	return nil
}

// validRealmBlockTime accepts block times Postgres can store and the
// retention arithmetic handles: years 1970 to 9999.
func validRealmBlockTime(t time.Time) bool {
	y := t.UTC().Year()
	return y >= 1970 && y <= 9999
}

// cleanRealmText makes s safe to store and index: invalid UTF-8 is replaced,
// NUL bytes (rejected by Postgres text) are removed, and the result fits in
// max bytes. When cleaning changes s, or s holds a '#' (never in a real gno
// path, function name or address), a hash of the original is appended after
// a '#', so two different hostile strings, or a string built to look like a
// cleaned one, do not collapse into one key.
func cleanRealmText(s string, max int) string {
	clean := strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "")
	if clean == s && len(s) <= max && !strings.Contains(s, "#") {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	suffix := "#" + hex.EncodeToString(sum[:16])
	n := min(len(clean), max-len(suffix))
	for n > 0 && n < len(clean) && !utf8.RuneStart(clean[n]) {
		n--
	}
	return clean[:n] + suffix
}

// clampRealmAmount bounds v to [0, maxRealmAmount], or to
// [-maxRealmAmount, maxRealmAmount] when signed.
func clampRealmAmount(v int64, signed bool) int64 {
	lo := int64(0)
	if signed {
		lo = -maxRealmAmount
	}
	return min(max(v, lo), maxRealmAmount)
}

// Package upserts. A change only moves its height forward, so blocks stored
// out of order (a backfill) end with the latest add, enable and reject.
const (
	upsertRealmPackageAddedQuery = `
	INSERT INTO realm_packages (chain_id, pkg_path, kind, creator, submitted_height, file_count, source_bytes)
	VALUES (?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT (chain_id, pkg_path) DO UPDATE SET
	  kind = excluded.kind, creator = excluded.creator, submitted_height = excluded.submitted_height,
	  file_count = excluded.file_count, source_bytes = excluded.source_bytes
	WHERE realm_packages.submitted_height IS NULL OR realm_packages.submitted_height <= excluded.submitted_height`
	upsertRealmPackageEnabledQuery = `
	INSERT INTO realm_packages (chain_id, pkg_path, kind, enabled_height) VALUES (?, ?, ?, ?)
	ON CONFLICT (chain_id, pkg_path) DO UPDATE SET
	  enabled_height = GREATEST(realm_packages.enabled_height, excluded.enabled_height)`
	upsertRealmPackageRejectedQuery = `
	INSERT INTO realm_packages (chain_id, pkg_path, kind, rejected_height) VALUES (?, ?, ?, ?)
	ON CONFLICT (chain_id, pkg_path) DO UPDATE SET
	  rejected_height = GREATEST(realm_packages.rejected_height, excluded.rejected_height)`
)

// upsertRealmPackage records one package change in realm_packages. Each
// change sets only its own columns, so an add and a later enable of the same
// package end up on one row.
func upsertRealmPackage(tx *gorm.DB, chainID string, height int64, p RealmPackageChange) error {
	path := cleanRealmText(p.PkgPath, maxRealmPkgPathBytes)
	if path == "" {
		// Nothing to key the row on; not worth failing the whole block.
		return nil
	}
	kind := packageKind(path)
	var res *gorm.DB
	switch p.Change {
	case RealmPackageAdded:
		res = tx.Exec(upsertRealmPackageAddedQuery, chainID, path, kind,
			cleanRealmText(p.Creator, maxRealmAddressBytes), height, max(p.FileCount, 0), clampRealmAmount(p.SourceBytes, false))
	case RealmPackageEnabled:
		res = tx.Exec(upsertRealmPackageEnabledQuery, chainID, path, kind, height)
	case RealmPackageRejected:
		res = tx.Exec(upsertRealmPackageRejectedQuery, chainID, path, kind, height)
	default:
		return fmt.Errorf("upsert realm_packages %s: unknown change %q", path, p.Change)
	}
	if res.Error != nil {
		return fmt.Errorf("upsert realm_packages %s: %w", path, res.Error)
	}
	return nil
}

// packageKind returns the path segment after the domain ("r" in
// gno.land/r/demo/boards), or "" when the path has none.
func packageKind(pkgPath string) string {
	parts := strings.SplitN(pkgPath, "/", 3)
	if len(parts) < 3 {
		return ""
	}
	return parts[1]
}

// capBigint turns a SUM (numeric) into a bigint, saturating instead of
// failing the whole day when the sum leaves the bigint range.
func capBigint(expr string) string {
	return "LEAST(GREATEST(COALESCE(" + expr + ", 0), -9223372036854775808), 9223372036854775807)::bigint"
}

// Rollup queries. Each recomputes one UTC day [start, end) of one chain from
// the raw rows; RollupRealmUsage deletes the day's rows first, in the same
// transaction, so a realm or caller that is no longer in the raw rows
// disappears too.
var rollupRealmUsageDailyQuery = `
	INSERT INTO realm_usage_daily
	  (chain_id, day, pkg_path, calls, calls_failed, distinct_callers,
	   gas_used, gas_estimated, fees_ugnot,
	   storage_bytes_delta, deposit_delta_ugnot, indirect_writes)
	SELECT
	  @chain, CAST(@day AS date), COALESCE(m.pkg_path, s.pkg_path),
	  COALESCE(m.calls, 0), COALESCE(m.calls_failed, 0), COALESCE(m.distinct_callers, 0),
	  ` + capBigint("m.gas_used") + `, ` + capBigint("m.gas_estimated") + `, ` + capBigint("m.fees_ugnot") + `,
	  ` + capBigint("s.bytes_delta") + `, ` + capBigint("s.deposit_delta") + `, COALESCE(s.indirect_writes, 0)
	FROM (
	  SELECT pkg_path,
	    COUNT(*) FILTER (WHERE msg_type IN (@call, @run))                                    AS calls,
	    COUNT(*) FILTER (WHERE msg_type IN (@call, @run) AND NOT success)                    AS calls_failed,
	    COUNT(DISTINCT caller) FILTER (WHERE msg_type IN (@call, @run) AND caller <> '')     AS distinct_callers,
	    SUM(gas_used_share)                                                                  AS gas_used,
	    COALESCE(SUM(gas_used_share) FILTER (WHERE gas_estimated), 0)                        AS gas_estimated,
	    SUM(fee_ugnot)                                                                       AS fees_ugnot
	  FROM realm_msgs
	  WHERE chain_id = @chain AND block_time >= @start AND block_time < @end AND pkg_path <> ''
	  GROUP BY pkg_path
	) m
	FULL OUTER JOIN (
	  SELECT pkg_path,
	    SUM(bytes_delta)                    AS bytes_delta,
	    SUM(deposit_delta_ugnot)            AS deposit_delta,
	    COUNT(*) FILTER (WHERE indirect)    AS indirect_writes
	  FROM realm_storage_events
	  WHERE chain_id = @chain AND block_time >= @start AND block_time < @end AND pkg_path <> ''
	  GROUP BY pkg_path
	) s ON s.pkg_path = m.pkg_path`

// rollupRealmUsageDayStateQuery records the state of a day after its
// rebuild, and takes it off the queue unless its generation moved (a change
// came during the rebuild). Complete needs: not partial, not changed
// meanwhile, no
// pending height, the day settled (RealmUsageSettleDelay after its end), and
// no hole between the lowest and highest participation heights of the day
// (a height participation never stored was never seen by realm usage
// either; holes at the day's edges are not detected; checked only once the
// day is settled). A day not settled yet stays queued, so a later rollup
// decides. A day whose participation rows were already pruned (participation
// raw retention shorter than the realm usage one) is never complete.
const rollupRealmUsageDayStateQuery = `
	WITH p AS (
	  SELECT COUNT(*) AS n FROM realm_usage_blocks
	  WHERE chain_id = @chain AND status = @pending AND block_time >= @start AND block_time < @end
	), g AS (
	  SELECT COUNT(DISTINCT block_height) = MAX(block_height) - MIN(block_height) + 1 AS gap_free
	  FROM daily_participations
	  WHERE @settled AND chain_id = @chain AND date >= @start AND date < @end
	)
	UPDATE realm_usage_days SET
	  pending_heights = p.n,
	  complete = NOT partial AND generation = @generation AND p.n = 0 AND @settled AND COALESCE(g.gap_free, false),
	  needs_rollup = needs_rollup AND (generation <> @generation OR NOT @settled),
	  rolled_up_at = now()
	FROM p, g
	WHERE chain_id = @chain AND day = CAST(@day AS date)`

const rollupRealmCallersDailyQuery = `
	INSERT INTO realm_callers_daily (chain_id, day, pkg_path, caller, calls)
	SELECT @chain, CAST(@day AS date), pkg_path, caller, COUNT(*)
	FROM realm_msgs
	WHERE chain_id = @chain AND block_time >= @start AND block_time < @end
	  AND msg_type IN (@call, @run) AND pkg_path <> '' AND caller <> ''
	GROUP BY pkg_path, caller`

const rollupRealmFuncDailyQuery = `
	INSERT INTO realm_func_daily (chain_id, day, pkg_path, func, calls, failures)
	SELECT @chain, CAST(@day AS date), pkg_path, func, COUNT(*), COUNT(*) FILTER (WHERE NOT success)
	FROM realm_msgs
	WHERE chain_id = @chain AND block_time >= @start AND block_time < @end
	  AND msg_type = @call AND pkg_path <> ''
	GROUP BY pkg_path, func`

// RollupRealmUsage recomputes, for one chain, the realm_usage_daily,
// realm_callers_daily and realm_func_daily rows of every UTC day queued in
// realm_usage_days (needs_rollup: a block of the day was stored or marked
// pending since its last rollup), from RealmUsageRawCutoff (today minus
// rawDays) to today. The rollup of a day also records its pending heights
// and whether it is complete, and takes it off the queue.
//
// PruneRealmUsage deletes raw rows by whole UTC days before that same cutoff,
// realm_usage_blocks first, and seals those days, so every day the rollup
// rebuilds still has all its raw rows, and a day before the cutoff is never
// rebuilt: its daily rows stay as they were, even if a late block of that
// day is stored (the day is then partial). A block stored late for a day
// inside the window is rolled up.
//
// Days go newest first and a failing day does not stop the others; the
// errors are joined. Each day is one transaction (delete the day, insert it
// again), so running it twice gives the same rows.
func RollupRealmUsage(db *gorm.DB, chainID string, now time.Time, rawDays int) error {
	if chainID == "" {
		return errors.New("RollupRealmUsage: empty chain id")
	}
	if rawDays < RealmUsageMinRetentionDays || rawDays > RealmUsageMaxRawRetentionDays {
		return fmt.Errorf("RollupRealmUsage: raw retention %d out of [%d, %d]", rawDays, RealmUsageMinRetentionDays, RealmUsageMaxRawRetentionDays)
	}
	today := utcMidnight(now)
	var days []string
	if err := db.Raw(`
		SELECT to_char(day, 'YYYY-MM-DD') AS d
		FROM realm_usage_days
		WHERE chain_id = ? AND needs_rollup AND NOT sealed
		  AND day >= CAST(? AS date) AND day <= CAST(? AS date)
		ORDER BY day DESC`,
		chainID, realmUsageDayOf(RealmUsageRawCutoff(now, rawDays)), realmUsageDayOf(today)).Scan(&days).Error; err != nil {
		return fmt.Errorf("RollupRealmUsage(%s): list days: %w", chainID, err)
	}
	var errs []error
	for _, d := range days {
		start, err := time.Parse("2006-01-02", d)
		if err == nil {
			err = rollupRealmUsageDay(db, chainID, start, now)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("RollupRealmUsage(%s, %s): %w", chainID, d, err))
		}
	}
	return errors.Join(errs...)
}

// RealmUsageRawCutoff is the first instant whose raw rows are kept: today's
// UTC midnight minus rawDays. The rollup rebuilds no day before it and the
// prune deletes every raw row before it.
func RealmUsageRawCutoff(now time.Time, rawDays int) time.Time {
	return utcMidnight(now).AddDate(0, 0, -rawDays)
}

func utcMidnight(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// Bounds of one rollup transaction, so that a slow or blocked rollup gives up
// instead of holding the aggregator.
const (
	realmUsageRollupStatementTimeout = "60s"
	realmUsageRollupLockTimeout      = "10s"
)

// RealmUsageSettleDelay is how long after its end a day can be complete:
// heights the realtime loop gave up on are fetched again by the hourly gap
// repair, so until then a day may still miss blocks nobody knows about.
const RealmUsageSettleDelay = 2 * time.Hour

// errRealmUsageDayBusy: another rollup holds the day.
var errRealmUsageDayBusy = errors.New("day busy in another rollup")

// rollupRealmUsageDay rebuilds one queued day. It reads the day's
// generation, rebuilds the daily rows in REPEATABLE READ, then records the
// day's state; the day leaves the queue only if its generation did not move
// meanwhile. A rebuild that fails, stops midway or finds the day busy in
// another rollup leaves the day queued for the next rollup.
func rollupRealmUsageDay(db *gorm.DB, chainID string, start, now time.Time) error {
	end := start.AddDate(0, 0, 1)
	day := start.Format("2006-01-02")
	var gens []int64
	if err := db.Raw(`SELECT generation FROM realm_usage_days
		WHERE chain_id = ? AND day = CAST(? AS date) AND needs_rollup AND NOT sealed`, chainID, day).
		Scan(&gens).Error; err != nil {
		return fmt.Errorf("read generation: %w", err)
	}
	if len(gens) == 0 {
		return nil
	}
	args := map[string]any{
		"chain":      chainID,
		"day":        day,
		"start":      start,
		"end":        end,
		"call":       RealmMsgTypeCall,
		"run":        RealmMsgTypeRun,
		"pending":    RealmUsageBlockPending,
		"settled":    !now.Before(end.Add(RealmUsageSettleDelay)),
		"generation": gens[0],
	}
	err := rebuildRealmUsageDay(db, chainID, args)
	if errors.Is(err, errRealmUsageDayBusy) {
		return nil // the rollup holding the day decides; it stays queued if it changed
	}
	if err != nil {
		return err
	}
	if err := db.Exec(rollupRealmUsageDayStateQuery, args).Error; err != nil {
		return fmt.Errorf("update realm_usage_days: %w", err)
	}
	return nil
}

func rebuildRealmUsageDay(db *gorm.DB, chainID string, args map[string]any) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`SET LOCAL statement_timeout = '` + realmUsageRollupStatementTimeout + `'`).Error; err != nil {
			return err
		}
		if err := tx.Exec(`SET LOCAL lock_timeout = '` + realmUsageRollupLockTimeout + `'`).Error; err != nil {
			return err
		}
		// One rollup per chain and day at a time. A try-lock, not a wait: in
		// REPEATABLE READ the lock query already takes the snapshot, so a
		// waiting rollup would not see the rows of the one it waited for. A
		// busy day is skipped; the rollup holding it rebuilds it.
		var locked bool
		if err := tx.Raw(`SELECT pg_try_advisory_xact_lock(hashtext('realm_usage_rollup:' || ? || ':' || ?))`,
			chainID, args["day"]).Scan(&locked).Error; err != nil {
			return fmt.Errorf("lock: %w", err)
		}
		if !locked {
			return errRealmUsageDayBusy
		}
		for _, table := range []string{"realm_usage_daily", "realm_callers_daily", "realm_func_daily"} {
			if err := tx.Exec(`DELETE FROM `+table+` WHERE chain_id = ? AND day = CAST(? AS date)`,
				chainID, args["day"]).Error; err != nil {
				return fmt.Errorf("clear %s: %w", table, err)
			}
		}
		for _, q := range []string{rollupRealmUsageDailyQuery, rollupRealmCallersDailyQuery, rollupRealmFuncDailyQuery} {
			if err := tx.Exec(q, args).Error; err != nil {
				return err
			}
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
}

// RealmUsageRetention holds the retention of the realm usage tables, in days
// (decision D5).
type RealmUsageRetention struct {
	// RawDays applies to realm_msgs, realm_storage_events and
	// realm_usage_blocks.
	RawDays int
	// DetailDays applies to realm_callers_daily and realm_func_daily.
	DetailDays int
	// DailyDays applies to realm_usage_daily.
	DailyDays int
}

// realmUsagePruneTarget names one table, its primary key and the column its
// retention is measured on.
type realmUsagePruneTarget struct {
	table  string
	key    string
	column string
}

// PruneRealmUsage deletes, for one chain, the realm usage rows past
// retention, in batches of 10 000 rows. Raw rows go by whole UTC days of
// block_time (before today's midnight minus RawDays); daily rows and day
// states go by day (before today minus DetailDays or DailyDays).
// realm_packages is never pruned. Before the raw rows go, the days before
// the raw cutoff are sealed (see sealRealmUsageDays); if that fails, the raw
// rows are kept.
// Returns the number of rows deleted.
func PruneRealmUsage(db *gorm.DB, chainID string, r RealmUsageRetention, now time.Time) (int64, error) {
	if chainID == "" {
		return 0, errors.New("PruneRealmUsage: empty chain id")
	}
	if r.RawDays < RealmUsageMinRetentionDays || r.RawDays > RealmUsageMaxRawRetentionDays ||
		r.DetailDays <= r.RawDays || r.DetailDays > RealmUsageMaxRetentionDays ||
		r.DailyDays <= r.RawDays || r.DailyDays > RealmUsageMaxRetentionDays {
		return 0, fmt.Errorf("PruneRealmUsage: retention out of bounds (raw 3 to 90, detail and daily raw+1 to 36500): %+v", r)
	}
	now = now.UTC()
	today := utcMidnight(now)
	// Whole UTC days, before the cutoff RollupRealmUsage starts at.
	rawCutoff := RealmUsageRawCutoff(now, r.RawDays)
	detailCutoff := today.AddDate(0, 0, -r.DetailDays).Format("2006-01-02")
	dailyCutoff := today.AddDate(0, 0, -r.DailyDays).Format("2006-01-02")

	// Before the raw rows of a day go, record what they can no longer tell:
	// a pending height dropped unresolved makes its day partial, and every
	// day before the cutoff is sealed. If this fails, the raw rows stay.
	sealErr := sealRealmUsageDays(db, chainID, rawCutoff)

	targets := []struct {
		realmUsagePruneTarget
		cutoff any
	}{
		// realm_usage_blocks first: a day with no block row is never rebuilt,
		// so a prune stopped halfway cannot leave a day half-deleted and
		// still rebuilt.
		{realmUsagePruneTarget{"realm_usage_blocks", "chain_id, height", "block_time"}, rawCutoff},
		{realmUsagePruneTarget{"realm_msgs", "chain_id, height, tx_index, msg_index", "block_time"}, rawCutoff},
		{realmUsagePruneTarget{"realm_storage_events", "chain_id, height, tx_index, pkg_path", "block_time"}, rawCutoff},
		{realmUsagePruneTarget{"realm_callers_daily", "chain_id, day, pkg_path, caller", "day"}, detailCutoff},
		{realmUsagePruneTarget{"realm_func_daily", "chain_id, day, pkg_path, func", "day"}, detailCutoff},
		{realmUsagePruneTarget{"realm_usage_daily", "chain_id, day, pkg_path", "day"}, dailyCutoff},
		{realmUsagePruneTarget{"realm_usage_days", "chain_id, day", "day"}, dailyCutoff},
	}
	// A failing table does not stop the others.
	var total int64
	var errs []error
	if sealErr != nil {
		errs = append(errs, fmt.Errorf("PruneRealmUsage(%s): seal days, raw rows kept: %w", chainID, sealErr))
		targets = targets[3:]
	}
	for _, t := range targets {
		n, err := pruneRealmUsageTable(db, chainID, t.realmUsagePruneTarget, t.cutoff)
		total += n
		if err != nil {
			errs = append(errs, fmt.Errorf("PruneRealmUsage(%s): %s: %w", chainID, t.table, err))
		}
	}
	return total, errors.Join(errs...)
}

// sealRealmUsageDays marks partial the days of the pending heights before
// rawCutoff (the prune drops them unresolved), then seals every day before
// rawCutoff. A day sealed while still queued never gets that rollup, so it
// becomes partial too. One transaction.
func sealRealmUsageDays(db *gorm.DB, chainID string, rawCutoff time.Time) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`
			INSERT INTO realm_usage_days (chain_id, day, needs_rollup, partial, sealed, pending_heights, complete)
			SELECT DISTINCT chain_id, CAST(block_time AT TIME ZONE 'UTC' AS date), false, true, false, 0, false
			FROM realm_usage_blocks
			WHERE chain_id = ? AND status = ? AND block_time < ?
			ON CONFLICT (chain_id, day) DO UPDATE SET partial = true, complete = false`,
			chainID, RealmUsageBlockPending, rawCutoff).Error; err != nil {
			return fmt.Errorf("mark days of dropped pending heights partial: %w", err)
		}
		if err := tx.Exec(`
			UPDATE realm_usage_days SET
			  sealed = true,
			  partial = partial OR needs_rollup,
			  complete = complete AND NOT needs_rollup,
			  needs_rollup = false
			WHERE chain_id = ? AND day < CAST(? AS date) AND NOT sealed`,
			chainID, realmUsageDayOf(rawCutoff)).Error; err != nil {
			return fmt.Errorf("seal days: %w", err)
		}
		return nil
	})
}

func pruneRealmUsageTable(db *gorm.DB, chainID string, t realmUsagePruneTarget, cutoff any) (int64, error) {
	cmp := t.column + " < ?"
	if t.column == "day" {
		cmp = "day < CAST(? AS date)"
	}
	// Table and column names come from the fixed list in PruneRealmUsage.
	query := `DELETE FROM ` + t.table + ` WHERE (` + t.key + `) IN (
		SELECT ` + t.key + ` FROM ` + t.table + `
		WHERE chain_id = ? AND ` + cmp + `
		LIMIT ?)`
	var total int64
	for {
		res := db.Exec(query, chainID, cutoff, realmUsagePruneBatch)
		if res.Error != nil {
			return total, res.Error
		}
		total += res.RowsAffected
		if res.RowsAffected < realmUsagePruneBatch {
			return total, nil
		}
	}
}
