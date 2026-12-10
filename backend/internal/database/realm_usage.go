package database

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// realmUsageInsertBatch caps the rows of one INSERT (Postgres allows 65535
// bind parameters; realm_msgs has 14 columns).
const realmUsageInsertBatch = 1000

// realmUsagePruneBatch caps the rows of one DELETE, as PruneRawData does for
// daily_participations, to keep each transaction short.
const realmUsagePruneBatch = 10_000

// RealmUsageRollupDays is the number of UTC days, today included, whose
// daily rows RollupRealmUsage recomputes from the raw rows on each run.
const RealmUsageRollupDays = 2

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
// their ChainID, Height and BlockTime.
type RealmUsageRecords struct {
	Msgs     []RealmMsg
	Storage  []RealmStorageEvent
	Packages []RealmPackageChange
}

// MarkRealmUsageBlockPending records a height with transactions whose
// records are not stored yet. A height already recorded, pending or done,
// is left unchanged.
func MarkRealmUsageBlockPending(db *gorm.DB, chainID string, height int64, blockTime time.Time) error {
	if chainID == "" || height <= 0 {
		return fmt.Errorf("MarkRealmUsageBlockPending: invalid chain %q or height %d", chainID, height)
	}
	row := RealmUsageBlock{ChainID: chainID, Height: height, BlockTime: blockTime.UTC(), Status: RealmUsageBlockPending}
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
		return fmt.Errorf("MarkRealmUsageBlockPending(%s, %d): %w", chainID, height, err)
	}
	return nil
}

// StoreRealmUsageBlock stores the records of one block and marks the height
// done, in one transaction. It is idempotent: storing the same block again
// changes nothing (raw rows are keyed by their position in the block and
// inserted with ON CONFLICT DO NOTHING; package rows are set to the same
// values). The ChainID, Height and BlockTime of every row are set here.
func StoreRealmUsageBlock(db *gorm.DB, chainID string, height int64, blockTime time.Time, rec RealmUsageRecords) error {
	if chainID == "" || height <= 0 {
		return fmt.Errorf("StoreRealmUsageBlock: invalid chain %q or height %d", chainID, height)
	}
	blockTime = blockTime.UTC()
	msgs := make([]RealmMsg, len(rec.Msgs))
	for i, m := range rec.Msgs {
		m.ChainID, m.Height, m.BlockTime = chainID, height, blockTime
		msgs[i] = m
	}
	storage := make([]RealmStorageEvent, len(rec.Storage))
	for i, e := range rec.Storage {
		e.ChainID, e.Height, e.BlockTime = chainID, height, blockTime
		storage[i] = e
	}

	err := db.Transaction(func(tx *gorm.DB) error {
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
		block := RealmUsageBlock{ChainID: chainID, Height: height, BlockTime: blockTime, Status: RealmUsageBlockDone}
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "chain_id"}, {Name: "height"}},
			DoUpdates: clause.AssignmentColumns([]string{"block_time", "status"}),
		}).Create(&block).Error; err != nil {
			return fmt.Errorf("upsert realm_usage_blocks: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("StoreRealmUsageBlock(%s, %d): %w", chainID, height, err)
	}
	return nil
}

// upsertRealmPackage records one package change in realm_packages. Each
// change sets only its own columns, so an add and a later enable of the same
// package end up on one row.
func upsertRealmPackage(tx *gorm.DB, chainID string, height int64, p RealmPackageChange) error {
	if p.PkgPath == "" {
		return errors.New("upsert realm_packages: empty pkg_path")
	}
	row := RealmPackage{ChainID: chainID, PkgPath: p.PkgPath, Kind: packageKind(p.PkgPath)}
	var update []string
	switch p.Change {
	case RealmPackageAdded:
		row.Creator, row.SubmittedHeight, row.FileCount, row.SourceBytes = p.Creator, &height, p.FileCount, p.SourceBytes
		update = []string{"kind", "creator", "submitted_height", "file_count", "source_bytes"}
	case RealmPackageEnabled:
		row.EnabledHeight = &height
		update = []string{"enabled_height"}
	case RealmPackageRejected:
		row.RejectedHeight = &height
		update = []string{"rejected_height"}
	default:
		return fmt.Errorf("upsert realm_packages %s: unknown change %q", p.PkgPath, p.Change)
	}
	if err := tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "chain_id"}, {Name: "pkg_path"}},
		DoUpdates: clause.AssignmentColumns(update),
	}).Create(&row).Error; err != nil {
		return fmt.Errorf("upsert realm_packages %s: %w", p.PkgPath, err)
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

// Rollup queries. Each recomputes one UTC day [start, end) of one chain from
// the raw rows; RollupRealmUsage deletes the day's rows first, in the same
// transaction, so a realm or caller that is no longer in the raw rows
// disappears too.
const rollupRealmUsageDailyQuery = `
	INSERT INTO realm_usage_daily
	  (chain_id, day, pkg_path, calls, calls_failed, distinct_callers,
	   gas_used, gas_estimated, fees_ugnot,
	   storage_bytes_delta, deposit_delta_ugnot, indirect_writes)
	SELECT
	  @chain, CAST(@day AS date), COALESCE(m.pkg_path, s.pkg_path),
	  COALESCE(m.calls, 0), COALESCE(m.calls_failed, 0), COALESCE(m.distinct_callers, 0),
	  COALESCE(m.gas_used, 0), COALESCE(m.gas_estimated, 0), COALESCE(m.fees_ugnot, 0),
	  COALESCE(s.bytes_delta, 0), COALESCE(s.deposit_delta, 0), COALESCE(s.indirect_writes, 0)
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
// realm_callers_daily and realm_func_daily rows of the last
// RealmUsageRollupDays UTC days (today included) from the raw rows. Each day
// is one transaction (delete the day, insert it again), so running it twice
// gives the same rows. Days are UTC calendar days of block_time.
func RollupRealmUsage(db *gorm.DB, chainID string, now time.Time) error {
	if chainID == "" {
		return errors.New("RollupRealmUsage: empty chain id")
	}
	now = now.UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	for i := RealmUsageRollupDays - 1; i >= 0; i-- {
		start := today.AddDate(0, 0, -i)
		if err := rollupRealmUsageDay(db, chainID, start); err != nil {
			return fmt.Errorf("RollupRealmUsage(%s, %s): %w", chainID, start.Format("2006-01-02"), err)
		}
	}
	return nil
}

func rollupRealmUsageDay(db *gorm.DB, chainID string, start time.Time) error {
	args := map[string]any{
		"chain": chainID,
		"day":   start.Format("2006-01-02"),
		"start": start,
		"end":   start.AddDate(0, 0, 1),
		"call":  RealmMsgTypeCall,
		"run":   RealmMsgTypeRun,
	}
	return db.Transaction(func(tx *gorm.DB) error {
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
	})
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
// retention, in batches of 10 000 rows. Raw rows go by block_time
// (older than now minus RawDays); daily rows go by day (before today minus
// DetailDays or DailyDays, in UTC days). realm_packages is never pruned.
// Returns the number of rows deleted.
func PruneRealmUsage(db *gorm.DB, chainID string, r RealmUsageRetention, now time.Time) (int64, error) {
	if chainID == "" {
		return 0, errors.New("PruneRealmUsage: empty chain id")
	}
	if r.RawDays <= 0 || r.DetailDays <= 0 || r.DailyDays <= 0 {
		return 0, fmt.Errorf("PruneRealmUsage: retention must be positive, got %+v", r)
	}
	now = now.UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	rawCutoff := now.AddDate(0, 0, -r.RawDays)
	detailCutoff := today.AddDate(0, 0, -r.DetailDays).Format("2006-01-02")
	dailyCutoff := today.AddDate(0, 0, -r.DailyDays).Format("2006-01-02")

	targets := []struct {
		realmUsagePruneTarget
		cutoff any
	}{
		{realmUsagePruneTarget{"realm_msgs", "chain_id, height, tx_index, msg_index", "block_time"}, rawCutoff},
		{realmUsagePruneTarget{"realm_storage_events", "chain_id, height, tx_index, pkg_path", "block_time"}, rawCutoff},
		{realmUsagePruneTarget{"realm_usage_blocks", "chain_id, height", "block_time"}, rawCutoff},
		{realmUsagePruneTarget{"realm_callers_daily", "chain_id, day, pkg_path, caller", "day"}, detailCutoff},
		{realmUsagePruneTarget{"realm_func_daily", "chain_id, day, pkg_path, func", "day"}, detailCutoff},
		{realmUsagePruneTarget{"realm_usage_daily", "chain_id, day, pkg_path", "day"}, dailyCutoff},
	}
	var total int64
	for _, t := range targets {
		n, err := pruneRealmUsageTable(db, chainID, t.realmUsagePruneTarget, t.cutoff)
		total += n
		if err != nil {
			return total, fmt.Errorf("PruneRealmUsage(%s): %s: %w", chainID, t.table, err)
		}
	}
	return total, nil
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
