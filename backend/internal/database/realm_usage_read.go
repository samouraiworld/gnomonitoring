package database

import (
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
)

// Read side of the realm usage tables (spec "realm usage", section 7). These
// queries back the read-only API; none of them writes. Every query is scoped
// by chain_id. Sort keys and limits are checked here too, so no caller can
// put its own text into the SQL.

// RealmUsageRange selects the rows a read covers. With Raw set it reads the
// raw tables (realm_msgs, realm_storage_events) for block_time in
// [From, To); otherwise it reads the daily tables for day in [From, To),
// both bounds at UTC midnight.
type RealmUsageRange struct {
	From time.Time
	To   time.Time
	Raw  bool
}

func (r RealmUsageRange) check() error {
	if !r.From.Before(r.To) {
		return fmt.Errorf("realm usage range: from %s is not before to %s", r.From, r.To)
	}
	if !r.Raw && (!r.From.Equal(utcMidnight(r.From)) || !r.To.Equal(utcMidnight(r.To))) {
		return errors.New("realm usage range: daily bounds must be at UTC midnight")
	}
	return nil
}

// args returns the named arguments of every read query. A daily range is
// passed as dates, a raw range as timestamps.
func (r RealmUsageRange) args(chainID string) map[string]any {
	a := map[string]any{
		"chain": chainID,
		"call":  RealmMsgTypeCall,
		"run":   RealmMsgTypeRun,
	}
	if r.Raw {
		a["from"], a["to"] = r.From.UTC(), r.To.UTC()
	} else {
		a["from"], a["to"] = r.From.UTC().Format("2006-01-02"), r.To.UTC().Format("2006-01-02")
	}
	return a
}

// RealmUsageReadLimit is the largest number of rows a list read returns.
const RealmUsageReadLimit = 200

func checkReadLimit(limit int) error {
	if limit < 1 || limit > RealmUsageReadLimit {
		return fmt.Errorf("realm usage read: limit %d out of [1, %d]", limit, RealmUsageReadLimit)
	}
	return nil
}

// RealmUsageTotals sums the usage of one realm (or of the whole chain) over
// a range. GasEstimated is the part of GasUsed that comes from even splits
// of multi-message transactions (decision D6).
type RealmUsageTotals struct {
	PkgPath           string `gorm:"column:pkg_path"`
	Calls             int64  `gorm:"column:calls"`
	CallsFailed       int64  `gorm:"column:calls_failed"`
	DistinctCallers   int64  `gorm:"column:distinct_callers"`
	GasUsed           int64  `gorm:"column:gas_used"`
	GasEstimated      int64  `gorm:"column:gas_estimated"`
	FeesUgnot         int64  `gorm:"column:fees_ugnot"`
	StorageBytesDelta int64  `gorm:"column:storage_bytes_delta"`
	DepositDeltaUgnot int64  `gorm:"column:deposit_delta_ugnot"`
	IndirectWrites    int64  `gorm:"column:indirect_writes"`
}

// Sort keys of ListRealmUsageTop, mapped to the column they order by.
var realmUsageSortColumns = map[string]string{
	"calls":    "calls",
	"gas":      "gas_used",
	"fees":     "fees_ugnot",
	"callers":  "distinct_callers",
	"storage":  "storage_bytes_delta",
	"failures": "calls_failed",
}

// IsRealmUsageSort reports whether sort is a sort key ListRealmUsageTop
// accepts.
func IsRealmUsageSort(sort string) bool {
	_, ok := realmUsageSortColumns[sort]
	return ok
}

// pathFilter is appended to the WHERE clause of a per-realm query when one
// realm is asked for; @path is then a named argument.
const pathFilter = ` AND pkg_path = @path`

// The query builders below concatenate constant fragments only (filter is
// "" or pathFilter); values travel as @named arguments.

// realmTotalsDaily sums the daily rows per realm. Distinct callers over
// several days come from realm_callers_daily, so a caller active on two days
// counts once.
func realmTotalsDaily(filter string) string {
	return `
	SELECT d.pkg_path, d.calls, d.calls_failed, COALESCE(c.distinct_callers, 0) AS distinct_callers,
	  d.gas_used, d.gas_estimated, d.fees_ugnot, d.storage_bytes_delta, d.deposit_delta_ugnot, d.indirect_writes
	FROM (
	  SELECT pkg_path,
	    ` + capBigint("SUM(calls)") + ` AS calls,
	    ` + capBigint("SUM(calls_failed)") + ` AS calls_failed,
	    ` + capBigint("SUM(gas_used)") + ` AS gas_used,
	    ` + capBigint("SUM(gas_estimated)") + ` AS gas_estimated,
	    ` + capBigint("SUM(fees_ugnot)") + ` AS fees_ugnot,
	    ` + capBigint("SUM(storage_bytes_delta)") + ` AS storage_bytes_delta,
	    ` + capBigint("SUM(deposit_delta_ugnot)") + ` AS deposit_delta_ugnot,
	    ` + capBigint("SUM(indirect_writes)") + ` AS indirect_writes
	  FROM realm_usage_daily
	  WHERE chain_id = @chain AND day >= CAST(@from AS date) AND day < CAST(@to AS date)` + filter + `
	  GROUP BY pkg_path
	) d
	LEFT JOIN (
	  SELECT pkg_path, COUNT(DISTINCT caller) AS distinct_callers
	  FROM realm_callers_daily
	  WHERE chain_id = @chain AND day >= CAST(@from AS date) AND day < CAST(@to AS date)` + filter + `
	  GROUP BY pkg_path
	) c ON c.pkg_path = d.pkg_path`
}

// realmTotalsRaw sums the raw rows per realm, with the same rules as the
// daily rollup (rollupRealmUsageDailyQuery).
func realmTotalsRaw(filter string) string {
	return `
	SELECT COALESCE(m.pkg_path, s.pkg_path) AS pkg_path,
	  COALESCE(m.calls, 0) AS calls, COALESCE(m.calls_failed, 0) AS calls_failed,
	  COALESCE(m.distinct_callers, 0) AS distinct_callers,
	  ` + capBigint("m.gas_used") + ` AS gas_used, ` + capBigint("m.gas_estimated") + ` AS gas_estimated,
	  ` + capBigint("m.fees_ugnot") + ` AS fees_ugnot,
	  ` + capBigint("s.bytes_delta") + ` AS storage_bytes_delta, ` + capBigint("s.deposit_delta") + ` AS deposit_delta_ugnot,
	  COALESCE(s.indirect_writes, 0) AS indirect_writes
	FROM (
	  SELECT pkg_path,
	    COUNT(*) FILTER (WHERE msg_type IN (@call, @run))                                AS calls,
	    COUNT(*) FILTER (WHERE msg_type IN (@call, @run) AND NOT success)                AS calls_failed,
	    COUNT(DISTINCT caller) FILTER (WHERE msg_type IN (@call, @run) AND caller <> '') AS distinct_callers,
	    SUM(gas_used_share)                                                              AS gas_used,
	    COALESCE(SUM(gas_used_share) FILTER (WHERE gas_estimated), 0)                    AS gas_estimated,
	    SUM(fee_ugnot)                                                                   AS fees_ugnot
	  FROM realm_msgs
	  WHERE chain_id = @chain AND block_time >= @from AND block_time < @to AND pkg_path <> ''` + filter + `
	  GROUP BY pkg_path
	) m
	FULL OUTER JOIN (
	  SELECT pkg_path,
	    SUM(bytes_delta)                 AS bytes_delta,
	    SUM(deposit_delta_ugnot)         AS deposit_delta,
	    COUNT(*) FILTER (WHERE indirect) AS indirect_writes
	  FROM realm_storage_events
	  WHERE chain_id = @chain AND block_time >= @from AND block_time < @to AND pkg_path <> ''` + filter + `
	  GROUP BY pkg_path
	) s ON s.pkg_path = m.pkg_path`
}

func realmTotalsQuery(r RealmUsageRange, filter string) string {
	if r.Raw {
		return realmTotalsRaw(filter)
	}
	return realmTotalsDaily(filter)
}

// ListRealmUsageTop returns the realms of a chain over a range, ordered by
// the column of sort (largest first, then by path), at most limit rows.
func ListRealmUsageTop(db *gorm.DB, chainID string, r RealmUsageRange, sort string, limit int) ([]RealmUsageTotals, error) {
	col, ok := realmUsageSortColumns[sort]
	if !ok {
		return nil, fmt.Errorf("ListRealmUsageTop: unknown sort %q", sort)
	}
	if err := r.check(); err != nil {
		return nil, err
	}
	if err := checkReadLimit(limit); err != nil {
		return nil, err
	}
	args := r.args(chainID)
	args["limit"] = limit
	q := `SELECT * FROM (` + realmTotalsQuery(r, "") + `) t ORDER BY ` + col + ` DESC, pkg_path ASC LIMIT @limit`
	out := []RealmUsageTotals{}
	if err := db.Raw(q, args).Scan(&out).Error; err != nil {
		return nil, fmt.Errorf("ListRealmUsageTop(%s): %w", chainID, err)
	}
	return out, nil
}

// GetRealmUsageTotals returns the totals of one realm over a range, zero
// when the range has no row for it.
func GetRealmUsageTotals(db *gorm.DB, chainID string, r RealmUsageRange, pkgPath string) (RealmUsageTotals, error) {
	if err := r.check(); err != nil {
		return RealmUsageTotals{}, err
	}
	args := r.args(chainID)
	args["path"] = pkgPath
	var rows []RealmUsageTotals
	if err := db.Raw(realmTotalsQuery(r, pathFilter), args).Scan(&rows).Error; err != nil {
		return RealmUsageTotals{}, fmt.Errorf("GetRealmUsageTotals(%s): %w", chainID, err)
	}
	if len(rows) == 0 {
		return RealmUsageTotals{PkgPath: pkgPath}, nil
	}
	return rows[0], nil
}

// RealmUsageChainTotals sums the usage of every realm of a chain over a
// range. Gas and fees count only messages attributed to a realm or package
// (bank sends are not in the daily rows). ActiveRealms counts the realms and
// packages with a row in the range, the pseudo-realm "run" excluded;
// DistinctCallers counts each caller once across all realms.
type RealmUsageChainTotals struct {
	RealmUsageTotals
	ActiveRealms int64 `gorm:"column:active_realms"`
}

// GetRealmUsageChainTotals returns the chain totals over a range.
func GetRealmUsageChainTotals(db *gorm.DB, chainID string, r RealmUsageRange) (RealmUsageChainTotals, error) {
	if err := r.check(); err != nil {
		return RealmUsageChainTotals{}, err
	}
	args := r.args(chainID)
	q := `
	SELECT
	  ` + capBigint("SUM(calls)") + ` AS calls,
	  ` + capBigint("SUM(calls_failed)") + ` AS calls_failed,
	  ` + capBigint("SUM(gas_used)") + ` AS gas_used,
	  ` + capBigint("SUM(gas_estimated)") + ` AS gas_estimated,
	  ` + capBigint("SUM(fees_ugnot)") + ` AS fees_ugnot,
	  ` + capBigint("SUM(storage_bytes_delta)") + ` AS storage_bytes_delta,
	  ` + capBigint("SUM(deposit_delta_ugnot)") + ` AS deposit_delta_ugnot,
	  ` + capBigint("SUM(indirect_writes)") + ` AS indirect_writes,
	  COUNT(*) FILTER (WHERE pkg_path <> @runRealm) AS active_realms
	FROM (` + realmTotalsQuery(r, "") + `) t`
	args["runRealm"] = RealmUsageRunRealm
	var out RealmUsageChainTotals
	if err := db.Raw(q, args).Scan(&out).Error; err != nil {
		return RealmUsageChainTotals{}, fmt.Errorf("GetRealmUsageChainTotals(%s): %w", chainID, err)
	}
	var callersQ string
	if r.Raw {
		callersQ = `SELECT COUNT(DISTINCT caller) FROM realm_msgs
			WHERE chain_id = @chain AND block_time >= @from AND block_time < @to
			  AND msg_type IN (@call, @run) AND pkg_path <> '' AND caller <> ''`
	} else {
		callersQ = `SELECT COUNT(DISTINCT caller) FROM realm_callers_daily
			WHERE chain_id = @chain AND day >= CAST(@from AS date) AND day < CAST(@to AS date)`
	}
	if err := db.Raw(callersQ, args).Scan(&out.DistinctCallers).Error; err != nil {
		return RealmUsageChainTotals{}, fmt.Errorf("GetRealmUsageChainTotals(%s): callers: %w", chainID, err)
	}
	return out, nil
}

// RealmUsageRunRealm is the pseudo-realm MsgRun messages are attributed to
// (realmusage.RunRealm; this package does not import the decoder).
const RealmUsageRunRealm = "run"

// RealmUsagePoint is one bucket of a realm's series: an hour of raw rows or
// a UTC day of daily rows.
type RealmUsagePoint struct {
	Bucket            time.Time `gorm:"column:bucket"`
	Calls             int64     `gorm:"column:calls"`
	CallsFailed       int64     `gorm:"column:calls_failed"`
	GasUsed           int64     `gorm:"column:gas_used"`
	GasEstimated      int64     `gorm:"column:gas_estimated"`
	FeesUgnot         int64     `gorm:"column:fees_ugnot"`
	StorageBytesDelta int64     `gorm:"column:storage_bytes_delta"`
}

// ListRealmUsageSeries returns the series of one realm over a range: one
// point per UTC hour with rows for a raw range (whatever the session time
// zone), one per day with rows for a daily range, oldest first. Buckets with
// no row are left out.
func ListRealmUsageSeries(db *gorm.DB, chainID string, r RealmUsageRange, pkgPath string) ([]RealmUsagePoint, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	args := r.args(chainID)
	args["path"] = pkgPath
	var q string
	if r.Raw {
		q = `
		SELECT COALESCE(m.bucket, s.bucket) AS bucket,
		  COALESCE(m.calls, 0) AS calls, COALESCE(m.calls_failed, 0) AS calls_failed,
		  ` + capBigint("m.gas_used") + ` AS gas_used, ` + capBigint("m.gas_estimated") + ` AS gas_estimated,
		  ` + capBigint("m.fees_ugnot") + ` AS fees_ugnot, ` + capBigint("s.bytes_delta") + ` AS storage_bytes_delta
		FROM (
		  SELECT date_trunc('hour', block_time AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS bucket,
		    COUNT(*) FILTER (WHERE msg_type IN (@call, @run))                 AS calls,
		    COUNT(*) FILTER (WHERE msg_type IN (@call, @run) AND NOT success) AS calls_failed,
		    SUM(gas_used_share)                                               AS gas_used,
		    COALESCE(SUM(gas_used_share) FILTER (WHERE gas_estimated), 0)     AS gas_estimated,
		    SUM(fee_ugnot)                                                    AS fees_ugnot
		  FROM realm_msgs
		  WHERE chain_id = @chain AND block_time >= @from AND block_time < @to AND pkg_path = @path
		  GROUP BY 1
		) m
		FULL OUTER JOIN (
		  SELECT date_trunc('hour', block_time AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS bucket, SUM(bytes_delta) AS bytes_delta
		  FROM realm_storage_events
		  WHERE chain_id = @chain AND block_time >= @from AND block_time < @to AND pkg_path = @path
		  GROUP BY 1
		) s ON s.bucket = m.bucket
		ORDER BY 1`
	} else {
		q = `
		SELECT day AS bucket, calls, calls_failed, gas_used, gas_estimated, fees_ugnot, storage_bytes_delta
		FROM realm_usage_daily
		WHERE chain_id = @chain AND day >= CAST(@from AS date) AND day < CAST(@to AS date) AND pkg_path = @path
		ORDER BY day`
	}
	out := []RealmUsagePoint{}
	if err := db.Raw(q, args).Scan(&out).Error; err != nil {
		return nil, fmt.Errorf("ListRealmUsageSeries(%s): %w", chainID, err)
	}
	for i := range out {
		out[i].Bucket = out[i].Bucket.UTC()
	}
	return out, nil
}

// RealmUsageFunc is the use of one function of a realm over a range.
type RealmUsageFunc struct {
	Func     string `gorm:"column:func"`
	Calls    int64  `gorm:"column:calls"`
	Failures int64  `gorm:"column:failures"`
}

// ListRealmUsageFuncs returns the most called functions of one realm over a
// range (most calls first, then by name), at most limit rows.
func ListRealmUsageFuncs(db *gorm.DB, chainID string, r RealmUsageRange, pkgPath string, limit int) ([]RealmUsageFunc, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	if err := checkReadLimit(limit); err != nil {
		return nil, err
	}
	args := r.args(chainID)
	args["path"], args["limit"] = pkgPath, limit
	var q string
	if r.Raw {
		q = `SELECT func, COUNT(*) AS calls, COUNT(*) FILTER (WHERE NOT success) AS failures
			FROM realm_msgs
			WHERE chain_id = @chain AND block_time >= @from AND block_time < @to
			  AND msg_type = @call AND pkg_path = @path
			GROUP BY func ORDER BY calls DESC, func ASC LIMIT @limit`
	} else {
		q = `SELECT func, ` + capBigint("SUM(calls)") + ` AS calls, ` + capBigint("SUM(failures)") + ` AS failures
			FROM realm_func_daily
			WHERE chain_id = @chain AND day >= CAST(@from AS date) AND day < CAST(@to AS date) AND pkg_path = @path
			GROUP BY func ORDER BY calls DESC, func ASC LIMIT @limit`
	}
	out := []RealmUsageFunc{}
	if err := db.Raw(q, args).Scan(&out).Error; err != nil {
		return nil, fmt.Errorf("ListRealmUsageFuncs(%s): %w", chainID, err)
	}
	return out, nil
}

// RealmUsageErrorKind counts the failed messages of one error kind.
type RealmUsageErrorKind struct {
	ErrorKind string `gorm:"column:error_kind"`
	Count     int64  `gorm:"column:count"`
}

// ListRealmUsageErrorKinds returns the most frequent error kinds of the
// failed calls and runs to one realm, from the raw rows with block_time in
// [from, to): error kinds are kept only in realm_msgs, so the caller must
// clamp from to the raw retention.
func ListRealmUsageErrorKinds(db *gorm.DB, chainID string, from, to time.Time, pkgPath string, limit int) ([]RealmUsageErrorKind, error) {
	r := RealmUsageRange{From: from, To: to, Raw: true}
	if err := r.check(); err != nil {
		return nil, err
	}
	if err := checkReadLimit(limit); err != nil {
		return nil, err
	}
	args := r.args(chainID)
	args["path"], args["limit"] = pkgPath, limit
	out := []RealmUsageErrorKind{}
	if err := db.Raw(`SELECT error_kind, COUNT(*) AS count
		FROM realm_msgs
		WHERE chain_id = @chain AND block_time >= @from AND block_time < @to
		  AND pkg_path = @path AND msg_type IN (@call, @run) AND NOT success AND error_kind <> ''
		GROUP BY error_kind ORDER BY count DESC, error_kind ASC LIMIT @limit`, args).Scan(&out).Error; err != nil {
		return nil, fmt.Errorf("ListRealmUsageErrorKinds(%s): %w", chainID, err)
	}
	return out, nil
}

// RealmUsageTxCounts counts the transactions with at least one message, and
// the failed ones, with block_time in [from, to). It reads realm_msgs (every
// message, bank sends included), so the caller must clamp from to the raw
// retention.
func RealmUsageTxCounts(db *gorm.DB, chainID string, from, to time.Time) (txs, failed int64, err error) {
	r := RealmUsageRange{From: from, To: to, Raw: true}
	if err := r.check(); err != nil {
		return 0, 0, err
	}
	var row struct {
		Txs    int64 `gorm:"column:txs"`
		Failed int64 `gorm:"column:failed"`
	}
	if err := db.Raw(`SELECT COUNT(*) AS txs, COUNT(*) FILTER (WHERE NOT success) AS failed
		FROM (
		  SELECT height, tx_index, bool_and(success) AS success
		  FROM realm_msgs
		  WHERE chain_id = @chain AND block_time >= @from AND block_time < @to
		  GROUP BY height, tx_index
		) t`, r.args(chainID)).Scan(&row).Error; err != nil {
		return 0, 0, fmt.Errorf("RealmUsageTxCounts(%s): %w", chainID, err)
	}
	return row.Txs, row.Failed, nil
}

// RealmUsageCaller counts the calls and runs of one caller. Caller addresses
// are admin-only (decision D3): only the admin API may return this type.
type RealmUsageCaller struct {
	Caller string `gorm:"column:caller"`
	Calls  int64  `gorm:"column:calls"`
}

// ListRealmUsageCallers returns the callers with the most calls and runs
// over a range (then by address), at most limit rows: to one realm when
// pkgPath is set, to every realm otherwise.
func ListRealmUsageCallers(db *gorm.DB, chainID string, r RealmUsageRange, pkgPath string, limit int) ([]RealmUsageCaller, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	if err := checkReadLimit(limit); err != nil {
		return nil, err
	}
	args := r.args(chainID)
	args["limit"] = limit
	filter := ""
	if pkgPath != "" {
		filter = pathFilter
		args["path"] = pkgPath
	}
	var q string
	if r.Raw {
		q = `SELECT caller, COUNT(*) AS calls FROM realm_msgs
			WHERE chain_id = @chain AND block_time >= @from AND block_time < @to
			  AND msg_type IN (@call, @run) AND pkg_path <> '' AND caller <> ''` + filter + `
			GROUP BY caller ORDER BY calls DESC, caller ASC LIMIT @limit`
	} else {
		q = `SELECT caller, ` + capBigint("SUM(calls)") + ` AS calls FROM realm_callers_daily
			WHERE chain_id = @chain AND day >= CAST(@from AS date) AND day < CAST(@to AS date)` + filter + `
			GROUP BY caller ORDER BY calls DESC, caller ASC LIMIT @limit`
	}
	out := []RealmUsageCaller{}
	if err := db.Raw(q, args).Scan(&out).Error; err != nil {
		return nil, fmt.Errorf("ListRealmUsageCallers(%s): %w", chainID, err)
	}
	return out, nil
}

// ListRealmPackages returns the packages of a chain whose latest change
// (submitted, enabled or rejected) is at a height >= sinceHeight, latest
// change first, then by path, at most limit rows. It never returns the
// creator: realm_packages.creator is an address, admin-only like callers
// (decision D3).
func ListRealmPackages(db *gorm.DB, chainID string, sinceHeight int64, limit int) ([]RealmPackage, error) {
	if err := checkReadLimit(limit); err != nil {
		return nil, err
	}
	if sinceHeight < 0 {
		return nil, fmt.Errorf("ListRealmPackages: negative since height %d", sinceHeight)
	}
	out := []RealmPackage{}
	if err := db.Raw(`SELECT chain_id, pkg_path, kind, submitted_height, enabled_height, rejected_height,
		  file_count, source_bytes
		FROM (
		  SELECT *, GREATEST(COALESCE(submitted_height, 0), COALESCE(enabled_height, 0), COALESCE(rejected_height, 0)) AS last_height
		  FROM realm_packages WHERE chain_id = ?
		) p
		WHERE last_height >= ?
		ORDER BY last_height DESC, pkg_path ASC LIMIT ?`, chainID, sinceHeight, limit).Scan(&out).Error; err != nil {
		return nil, fmt.Errorf("ListRealmPackages(%s): %w", chainID, err)
	}
	return out, nil
}

// CountRealmUsagePending counts the heights with block_time in [from, to)
// still pending (block_results not fetched yet).
func CountRealmUsagePending(db *gorm.DB, chainID string, from, to time.Time) (int64, error) {
	var n int64
	if err := db.Model(&RealmUsageBlock{}).
		Where("chain_id = ? AND status = ? AND block_time >= ? AND block_time < ?", chainID, RealmUsageBlockPending, from.UTC(), to.UTC()).
		Count(&n).Error; err != nil {
		return 0, fmt.Errorf("CountRealmUsagePending(%s): %w", chainID, err)
	}
	return n, nil
}
