package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/gnovalidator"
	"gorm.io/gorm"
)

// Realm usage read API (spec "realm usage", section 7). The public routes
// return counts only; caller addresses and package creators are admin-only
// (decision D3) and come out of GET /admin/realms/callers alone.

const realmUsageQueryTimeout = 10 * time.Second

// realmUsageMaxConcurrent caps the public realm usage requests running at
// once, across all clients: each runs several aggregates on the Postgres
// pool the alerting loop shares (20 connections), and the per-IP rate limit
// alone does not bound the total.
const realmUsageMaxConcurrent = 4

// Limits of the list parameters: default and maximum.
const (
	realmTopDefaultLimit      = 20
	realmTopMaxLimit          = 100
	realmPackagesDefaultLimit = 50
	realmPackagesMaxLimit     = 200
	realmCallersDefaultLimit  = 20
	realmCallersMaxLimit      = 100
	// realmDetailLimit caps the top functions and top error kinds of
	// /api/realms/realm.
	realmDetailLimit = 10
	// realmMaxPathBytes matches the cap the store puts on pkg_path.
	realmMaxPathBytes = 512
)

// realmPeriodDays maps the accepted periods to their length in days. 24h is
// a rolling window read from the raw tables; 7d and 30d are whole UTC days,
// today included, read from the daily tables.
var realmPeriodDays = map[string]int{"24h": 1, "7d": 7, "30d": 30}

const realmDefaultPeriod = "7d"

// errRealmBadRequest marks a parameter error, answered with 400.
type errRealmBadRequest struct{ msg string }

func (e errRealmBadRequest) Error() string { return e.msg }

func badRealmParam(format string, a ...any) error {
	return errRealmBadRequest{fmt.Sprintf(format, a...)}
}

// realmWindow is the resolved period of a request.
type realmWindow struct {
	period string
	// from and to bound the data the answer covers; to is the request time.
	from, to time.Time
	rng      database.RealmUsageRange
}

func resolveRealmWindow(period string, now time.Time) (realmWindow, error) {
	if period == "" {
		period = realmDefaultPeriod
	}
	days, ok := realmPeriodDays[period]
	if !ok {
		return realmWindow{}, badRealmParam("period must be one of 24h, 7d, 30d")
	}
	now = now.UTC()
	if period == "24h" {
		from := now.Add(-24 * time.Hour)
		return realmWindow{period: period, from: from, to: now,
			rng: database.RealmUsageRange{From: from, To: now, Raw: true}}, nil
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	from := today.AddDate(0, 0, -(days - 1))
	return realmWindow{period: period, from: from, to: now,
		rng: database.RealmUsageRange{From: from, To: today.AddDate(0, 0, 1)}}, nil
}

// realmRetention gives, for the current retention settings (decision D5),
// the first instant each kind of table still holds.
type realmRetention struct {
	raw, detail, daily time.Time
	t                  gnovalidator.Thresholds
}

func currentRealmRetention(now time.Time) realmRetention {
	t := gnovalidator.GetThresholds()
	now = now.UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	return realmRetention{
		raw:    database.RealmUsageRawCutoff(now, t.RealmUsageRawRetentionDays),
		detail: today.AddDate(0, 0, -t.RealmUsageDetailRetentionDays),
		daily:  today.AddDate(0, 0, -t.RealmUsageDailyRetentionDays),
		t:      t,
	}
}

// checkMain refuses a window the tables behind the main figures no longer
// fully hold: a period longer than their retention would return silently
// short data. Raw-only sections are clamped instead (see clampRaw).
func (rr realmRetention) checkMain(w realmWindow) error {
	if w.rng.Raw {
		if w.from.Before(rr.raw) {
			return badRealmParam("period %s is longer than the realm usage data retention (%d days)", w.period, rr.t.RealmUsageRawRetentionDays)
		}
		return nil
	}
	if w.from.Before(rr.daily) {
		return badRealmParam("period %s is longer than the realm usage data retention (%d days)", w.period, rr.t.RealmUsageDailyRetentionDays)
	}
	if w.from.Before(rr.detail) {
		return badRealmParam("period %s is longer than the realm usage data retention (%d days)", w.period, rr.t.RealmUsageDetailRetentionDays)
	}
	return nil
}

// clampRaw returns the start of a section read from the raw rows only (error
// kinds, transaction counts): the window start, or the raw retention cutoff
// when the window starts before it.
func (rr realmRetention) clampRaw(w realmWindow) (since time.Time, limited bool) {
	if w.from.Before(rr.raw) {
		return rr.raw, true
	}
	return w.from, false
}

// ---------------------------------------------------------------------------
// JSON shapes
// ---------------------------------------------------------------------------

type realmCoverageJSON struct {
	// Enabled is true while realm usage counts this chain.
	Enabled bool `json:"enabled"`
	// FirstEnabledAt is when counting first started: nothing before it is
	// counted (decision D2, no history import).
	FirstEnabledAt *time.Time `json:"first_enabled_at"`
	DisabledAt     *time.Time `json:"disabled_at,omitempty"`
	// StartsAfterWindow is true when counting started after the window
	// start: the window is only partly covered.
	StartsAfterWindow bool `json:"starts_after_window"`
	// EndsBeforeWindow is true when counting is off since before the window
	// end: the end of the window is not covered.
	EndsBeforeWindow bool `json:"ends_before_window"`
	// PartialDays lists the UTC days of the window with blocks never
	// counted (counting off for part of the day, heights dropped).
	PartialDays []string `json:"partial_days"`
	// UnrolledDays lists the UTC days of the window queued for the hourly
	// rollup and never rolled up yet: no daily figures for them so far.
	UnrolledDays []string `json:"unrolled_days"`
	// DailyAsOf is the oldest last rollup of the window days still queued
	// (a day stays queued until 2 hours after its end): the daily figures of
	// those days miss the blocks stored since then. Null when none is queued
	// or one was never rolled up (see UnrolledDays).
	DailyAsOf *time.Time `json:"daily_as_of"`
	// PendingHeights counts heights of the window not fetched yet: exact
	// for 24h, as of the last hourly rollup for whole days.
	PendingHeights int64 `json:"pending_heights"`
}

type realmWindowJSON struct {
	ChainID string    `json:"chain_id"`
	Period  string    `json:"period"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	// Source is "raw" (24h: rolling window, real time) or "daily" (whole UTC
	// days; the rows of today and yesterday are refreshed by the hourly
	// rollup).
	Source   string            `json:"source"`
	Coverage realmCoverageJSON `json:"coverage"`
}

type realmTotalsJSON struct {
	PkgPath     string `json:"pkg_path,omitempty"`
	Calls       int64  `json:"calls"`
	CallsFailed int64  `json:"calls_failed"`
	// FailureRate is calls_failed / calls, null without calls.
	FailureRate     *float64 `json:"failure_rate"`
	DistinctCallers int64    `json:"distinct_callers"`
	GasUsed         int64    `json:"gas_used"`
	// GasEstimated is the part of gas_used split evenly between the messages
	// of multi-message transactions (decision D6); GasIsEstimated is true
	// when that part is not zero.
	GasEstimated      int64 `json:"gas_estimated"`
	GasIsEstimated    bool  `json:"gas_is_estimated"`
	FeesUgnot         int64 `json:"fees_ugnot"`
	StorageBytesDelta int64 `json:"storage_bytes_delta"`
	DepositDeltaUgnot int64 `json:"deposit_delta_ugnot"`
	IndirectWrites    int64 `json:"indirect_writes"`
}

func toRealmTotalsJSON(t database.RealmUsageTotals) realmTotalsJSON {
	out := realmTotalsJSON{
		PkgPath: t.PkgPath, Calls: t.Calls, CallsFailed: t.CallsFailed,
		DistinctCallers: t.DistinctCallers, GasUsed: t.GasUsed, GasEstimated: t.GasEstimated,
		GasIsEstimated: t.GasEstimated != 0, FeesUgnot: t.FeesUgnot,
		StorageBytesDelta: t.StorageBytesDelta, DepositDeltaUgnot: t.DepositDeltaUgnot,
		IndirectWrites: t.IndirectWrites,
	}
	if t.Calls > 0 {
		rate := float64(t.CallsFailed) / float64(t.Calls)
		out.FailureRate = &rate
	}
	return out
}

type realmTopJSON struct {
	realmWindowJSON
	Sort   string            `json:"sort"`
	Limit  int               `json:"limit"`
	Realms []realmTotalsJSON `json:"realms"`
}

type realmPointJSON struct {
	Bucket            time.Time `json:"bucket"`
	Calls             int64     `json:"calls"`
	CallsFailed       int64     `json:"calls_failed"`
	GasUsed           int64     `json:"gas_used"`
	GasEstimated      int64     `json:"gas_estimated"`
	FeesUgnot         int64     `json:"fees_ugnot"`
	StorageBytesDelta int64     `json:"storage_bytes_delta"`
}

type realmFuncJSON struct {
	Func     string `json:"func"`
	Calls    int64  `json:"calls"`
	Failures int64  `json:"failures"`
}

type realmErrorKindJSON struct {
	ErrorKind string `json:"error_kind"`
	Count     int64  `json:"count"`
}

// realmRawSectionJSON is a section read from the raw rows only. Since is
// later than the window start when the raw retention is shorter than the
// period (RetentionLimited).
type realmRawSectionJSON struct {
	Since            time.Time `json:"since"`
	RetentionLimited bool      `json:"retention_limited"`
}

type realmErrorKindsJSON struct {
	realmRawSectionJSON
	Kinds []realmErrorKindJSON `json:"kinds"`
}

type realmDetailJSON struct {
	realmWindowJSON
	Totals realmTotalsJSON `json:"totals"`
	// SeriesBucket is "hour" for 24h, "day" otherwise. Buckets with no
	// activity are left out.
	SeriesBucket string              `json:"series_bucket"`
	Series       []realmPointJSON    `json:"series"`
	TopFunctions []realmFuncJSON     `json:"top_functions"`
	ErrorKinds   realmErrorKindsJSON `json:"top_error_kinds"`
}

type realmPackageJSON struct {
	PkgPath         string `json:"pkg_path"`
	Kind            string `json:"kind"`
	Status          string `json:"status"`
	SubmittedHeight *int64 `json:"submitted_height"`
	EnabledHeight   *int64 `json:"enabled_height"`
	RejectedHeight  *int64 `json:"rejected_height"`
	FileCount       int    `json:"file_count"`
	SourceBytes     int64  `json:"source_bytes"`
}

type realmPackagesJSON struct {
	ChainID  string             `json:"chain_id"`
	Since    int64              `json:"since"`
	Limit    int                `json:"limit"`
	Coverage realmCoverageJSON  `json:"coverage"`
	Packages []realmPackageJSON `json:"packages"`
}

type realmTxCountsJSON struct {
	realmRawSectionJSON
	Txs       int64    `json:"txs"`
	TxsFailed int64    `json:"txs_failed"`
	TxFailure *float64 `json:"tx_failure_rate"`
}

type realmSummaryJSON struct {
	realmWindowJSON
	Totals       realmTotalsJSON   `json:"totals"`
	ActiveRealms int64             `json:"active_realms"`
	Transactions realmTxCountsJSON `json:"transactions"`
}

type realmCallerJSON struct {
	Caller string `json:"caller"`
	Calls  int64  `json:"calls"`
}

type realmCallersJSON struct {
	realmWindowJSON
	PkgPath string            `json:"pkg_path,omitempty"`
	Limit   int               `json:"limit"`
	Callers []realmCallerJSON `json:"callers"`
}

// ---------------------------------------------------------------------------
// Parameters
// ---------------------------------------------------------------------------

// parseRealmLimit reads limit: def when absent, an integer in [1, max]
// otherwise.
func parseRealmLimit(r *http.Request, def, max int) (int, error) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > max {
		return 0, badRealmParam("limit must be an integer from 1 to %d", max)
	}
	return n, nil
}

// validRealmPath accepts a package path as the chain writes it
// (gno.land/r/demo/boards) or the pseudo-realm "run": ASCII letters, digits
// and ._-/ only, at most realmMaxPathBytes.
func validRealmPath(p string) bool {
	if p == "" || len(p) > realmMaxPathBytes {
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == '_', c == '-', c == '/':
		default:
			return false
		}
	}
	return true
}

func parseRealmPath(r *http.Request, required bool) (string, error) {
	p := r.URL.Query().Get("path")
	if p == "" && !required {
		return "", nil
	}
	if !validRealmPath(p) {
		return "", badRealmParam("path must be a package path (letters, digits, . _ - /) of at most %d bytes", realmMaxPathBytes)
	}
	return p, nil
}

func parseRealmSort(r *http.Request) (string, error) {
	s := r.URL.Query().Get("sort")
	if s == "" {
		return "calls", nil
	}
	if !database.IsRealmUsageSort(s) {
		return "", badRealmParam("sort must be one of calls, gas, fees, callers, storage, failures")
	}
	return s, nil
}

// ---------------------------------------------------------------------------
// Handlers
// ---------------------------------------------------------------------------

// realmUsageAPI serves the realm usage routes; now is replaceable in tests.
type realmUsageAPI struct {
	db  *gorm.DB
	now func() time.Time
	// slots bounds the public requests running at once.
	slots chan struct{}
}

// realmUsageNow is the clock every realmUsageAPI starts with. The admin
// caller route builds its realmUsageAPI per request, so tests pin its clock
// here rather than on an instance.
var realmUsageNow = time.Now

func newRealmUsageAPI(db *gorm.DB) *realmUsageAPI {
	return &realmUsageAPI{db: db, now: realmUsageNow, slots: make(chan struct{}, realmUsageMaxConcurrent)}
}

// registerRealmUsageRoutes adds the public realm usage routes through the
// public wrapper (per-IP rate limit, no auth).
func registerRealmUsageRoutes(public func(string, http.HandlerFunc), db *gorm.DB) {
	a := newRealmUsageAPI(db)
	public("/api/realms/top", a.public(a.top))
	public("/api/realms/realm", a.public(a.realm))
	public("/api/realms/packages", a.public(a.packages))
	public("/api/realms/summary", a.public(a.summary))
}

// realmQuery answers one request: a value to encode, or an error (a
// errRealmBadRequest is a 400, any other a 503).
type realmQuery func(db *gorm.DB, chainID string, r *http.Request) (any, error)

// public wraps a query with CORS, the method check and the chain check.
func (a *realmUsageAPI) public(q realmQuery) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		EnableCORS(w, r)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET, OPTIONS")
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		chainID, err := GetChainIDFromRequest(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// One deadline for the wait for a slot and the queries.
		ctx, cancel := context.WithTimeout(r.Context(), realmUsageQueryTimeout)
		defer cancel()
		select {
		case a.slots <- struct{}{}:
			defer func() { <-a.slots }()
		case <-ctx.Done():
			http.Error(w, "Realm usage data temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		a.run(ctx, w, r, chainID, q)
	}
}

// serve checks the chain and runs q under the query deadline. Admin routes
// call it directly: CORS, auth and the method are handled by the admin
// router.
func (a *realmUsageAPI) serve(w http.ResponseWriter, r *http.Request, q realmQuery) {
	chainID, err := GetChainIDFromRequest(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), realmUsageQueryTimeout)
	defer cancel()
	a.run(ctx, w, r, chainID, q)
}

// run executes q in one read-only REPEATABLE READ transaction, so every
// query of an answer sees the same snapshot even if the hourly rollup
// replaces a day's rows meanwhile, and writes the answer.
func (a *realmUsageAPI) run(ctx context.Context, w http.ResponseWriter, r *http.Request, chainID string, q realmQuery) {
	var out any
	err := a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var qerr error
		out, qerr = q(tx, chainID, r)
		return qerr
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	var bad errRealmBadRequest
	if errors.As(err, &bad) {
		http.Error(w, bad.msg, http.StatusBadRequest)
		return
	}
	if err != nil {
		log.Printf("[realm-usage][%s] %s: %v", chainID, r.URL.Path, err)
		http.Error(w, "Realm usage data temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// window resolves and checks the period of r and builds the common header
// of the answer.
func (a *realmUsageAPI) window(db *gorm.DB, chainID string, r *http.Request) (realmWindow, realmRetention, realmWindowJSON, error) {
	now := a.now().UTC()
	w, err := resolveRealmWindow(r.URL.Query().Get("period"), now)
	if err != nil {
		return realmWindow{}, realmRetention{}, realmWindowJSON{}, err
	}
	rr := currentRealmRetention(now)
	if err := rr.checkMain(w); err != nil {
		return realmWindow{}, realmRetention{}, realmWindowJSON{}, err
	}
	cov, err := realmCoverage(db, chainID, w.from, w.to, w.rng.Raw)
	if err != nil {
		return realmWindow{}, realmRetention{}, realmWindowJSON{}, err
	}
	source := "daily"
	if w.rng.Raw {
		source = "raw"
	}
	return w, rr, realmWindowJSON{ChainID: chainID, Period: w.period, From: w.from, To: w.to, Source: source, Coverage: cov}, nil
}

// realmCoverage tells how much of [from, to] realm usage counted. Partial
// days are whole UTC days; with exact set (a rolling window), pending heights
// are counted within [from, to) exactly rather than over whole days.
func realmCoverage(db *gorm.DB, chainID string, from, to time.Time, exact bool) (realmCoverageJSON, error) {
	cov := realmCoverageJSON{PartialDays: []string{}, UnrolledDays: []string{}}
	ch, err := database.GetRealmUsageChain(db, chainID)
	if err != nil {
		return cov, err
	}
	if ch == nil {
		return cov, nil
	}
	first := ch.FirstEnabledAt.UTC()
	cov.FirstEnabledAt = &first
	cov.Enabled = ch.DisabledAt == nil
	if ch.DisabledAt != nil {
		d := ch.DisabledAt.UTC()
		cov.DisabledAt = &d
	}
	cov.StartsAfterWindow = first.After(from)
	cov.EndsBeforeWindow = ch.DisabledAt != nil && ch.DisabledAt.Before(to)
	days, err := database.GetRealmUsageDays(db, chainID, from, to)
	if err != nil {
		return cov, err
	}
	for _, d := range days {
		day := d.Day.UTC().Format("2006-01-02")
		if d.Partial {
			cov.PartialDays = append(cov.PartialDays, day)
		}
		if d.NeedsRollup && !d.Sealed {
			if d.RolledUpAt == nil {
				cov.UnrolledDays = append(cov.UnrolledDays, day)
			} else if at := d.RolledUpAt.UTC(); cov.DailyAsOf == nil || at.Before(*cov.DailyAsOf) {
				cov.DailyAsOf = &at
			}
		}
		if !exact {
			cov.PendingHeights += d.PendingHeights
		}
	}
	if len(cov.UnrolledDays) > 0 {
		cov.DailyAsOf = nil
	}
	if exact {
		if cov.PendingHeights, err = database.CountRealmUsagePending(db, chainID, from, to); err != nil {
			return cov, err
		}
	}
	return cov, nil
}

func (a *realmUsageAPI) top(db *gorm.DB, chainID string, r *http.Request) (any, error) {
	sort, err := parseRealmSort(r)
	if err != nil {
		return nil, err
	}
	limit, err := parseRealmLimit(r, realmTopDefaultLimit, realmTopMaxLimit)
	if err != nil {
		return nil, err
	}
	w, _, head, err := a.window(db, chainID, r)
	if err != nil {
		return nil, err
	}
	rows, err := database.ListRealmUsageTop(db, chainID, w.rng, sort, limit)
	if err != nil {
		return nil, err
	}
	out := realmTopJSON{realmWindowJSON: head, Sort: sort, Limit: limit, Realms: make([]realmTotalsJSON, 0, len(rows))}
	for _, row := range rows {
		out.Realms = append(out.Realms, toRealmTotalsJSON(row))
	}
	return out, nil
}

func (a *realmUsageAPI) realm(db *gorm.DB, chainID string, r *http.Request) (any, error) {
	path, err := parseRealmPath(r, true)
	if err != nil {
		return nil, err
	}
	w, rr, head, err := a.window(db, chainID, r)
	if err != nil {
		return nil, err
	}
	totals, err := database.GetRealmUsageTotals(db, chainID, w.rng, path)
	if err != nil {
		return nil, err
	}
	series, err := database.ListRealmUsageSeries(db, chainID, w.rng, path)
	if err != nil {
		return nil, err
	}
	funcs, err := database.ListRealmUsageFuncs(db, chainID, w.rng, path, realmDetailLimit)
	if err != nil {
		return nil, err
	}
	since, limited := rr.clampRaw(w)
	kinds, err := database.ListRealmUsageErrorKinds(db, chainID, since, w.to, path, realmDetailLimit)
	if err != nil {
		return nil, err
	}
	out := realmDetailJSON{
		realmWindowJSON: head,
		Totals:          toRealmTotalsJSON(totals),
		SeriesBucket:    "day",
		Series:          make([]realmPointJSON, 0, len(series)),
		TopFunctions:    make([]realmFuncJSON, 0, len(funcs)),
		ErrorKinds: realmErrorKindsJSON{
			realmRawSectionJSON: realmRawSectionJSON{Since: since, RetentionLimited: limited},
			Kinds:               make([]realmErrorKindJSON, 0, len(kinds)),
		},
	}
	out.Totals.PkgPath = path
	if w.rng.Raw {
		out.SeriesBucket = "hour"
	}
	for _, p := range series {
		out.Series = append(out.Series, realmPointJSON(p))
	}
	for _, f := range funcs {
		out.TopFunctions = append(out.TopFunctions, realmFuncJSON(f))
	}
	for _, k := range kinds {
		out.ErrorKinds.Kinds = append(out.ErrorKinds.Kinds, realmErrorKindJSON(k))
	}
	return out, nil
}

// realmPackageStatus is the state of a package's latest change: the
// highest of its submitted, enabled and rejected heights (heights only move
// forward, so a package rejected then submitted again is "submitted"). On a
// tie, rejected wins over enabled, enabled over submitted.
func realmPackageStatus(p database.RealmPackage) string {
	status, best := "submitted", int64(-1)
	if p.SubmittedHeight != nil {
		best = *p.SubmittedHeight
	}
	if p.EnabledHeight != nil && *p.EnabledHeight >= best {
		status, best = "enabled", *p.EnabledHeight
	}
	if p.RejectedHeight != nil && *p.RejectedHeight >= best {
		status = "rejected"
	}
	return status
}

func (a *realmUsageAPI) packages(db *gorm.DB, chainID string, r *http.Request) (any, error) {
	var since int64
	if raw := r.URL.Query().Get("since"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			return nil, badRealmParam("since must be a block height (integer >= 0)")
		}
		since = n
	}
	limit, err := parseRealmLimit(r, realmPackagesDefaultLimit, realmPackagesMaxLimit)
	if err != nil {
		return nil, err
	}
	now := a.now().UTC()
	cov, err := realmCoverage(db, chainID, now, now, false)
	if err != nil {
		return nil, err
	}
	rows, err := database.ListRealmPackages(db, chainID, since, limit)
	if err != nil {
		return nil, err
	}
	out := realmPackagesJSON{ChainID: chainID, Since: since, Limit: limit, Coverage: cov,
		Packages: make([]realmPackageJSON, 0, len(rows))}
	for _, p := range rows {
		out.Packages = append(out.Packages, realmPackageJSON{
			PkgPath: p.PkgPath, Kind: p.Kind, Status: realmPackageStatus(p),
			SubmittedHeight: p.SubmittedHeight, EnabledHeight: p.EnabledHeight, RejectedHeight: p.RejectedHeight,
			FileCount: p.FileCount, SourceBytes: p.SourceBytes,
		})
	}
	return out, nil
}

func (a *realmUsageAPI) summary(db *gorm.DB, chainID string, r *http.Request) (any, error) {
	w, rr, head, err := a.window(db, chainID, r)
	if err != nil {
		return nil, err
	}
	totals, err := database.GetRealmUsageChainTotals(db, chainID, w.rng)
	if err != nil {
		return nil, err
	}
	since, limited := rr.clampRaw(w)
	txs, failed, err := database.RealmUsageTxCounts(db, chainID, since, w.to)
	if err != nil {
		return nil, err
	}
	out := realmSummaryJSON{
		realmWindowJSON: head,
		Totals:          toRealmTotalsJSON(totals.RealmUsageTotals),
		ActiveRealms:    totals.ActiveRealms,
		Transactions: realmTxCountsJSON{
			realmRawSectionJSON: realmRawSectionJSON{Since: since, RetentionLimited: limited},
			Txs:                 txs, TxsFailed: failed,
		},
	}
	if txs > 0 {
		rate := float64(failed) / float64(txs)
		out.Transactions.TxFailure = &rate
	}
	return out, nil
}

// callers serves GET /admin/realms/callers: the top caller addresses, to one
// realm when path is set. Admin only (decision D3).
func (a *realmUsageAPI) callers(db *gorm.DB, chainID string, r *http.Request) (any, error) {
	path, err := parseRealmPath(r, false)
	if err != nil {
		return nil, err
	}
	limit, err := parseRealmLimit(r, realmCallersDefaultLimit, realmCallersMaxLimit)
	if err != nil {
		return nil, err
	}
	w, _, head, err := a.window(db, chainID, r)
	if err != nil {
		return nil, err
	}
	rows, err := database.ListRealmUsageCallers(db, chainID, w.rng, path, limit)
	if err != nil {
		return nil, err
	}
	out := realmCallersJSON{realmWindowJSON: head, PkgPath: path, Limit: limit, Callers: make([]realmCallerJSON, 0, len(rows))}
	for _, c := range rows {
		out.Callers = append(out.Callers, realmCallerJSON(c))
	}
	return out, nil
}

// handleGetRealmCallers is the admin router entry of GET /admin/realms/callers.
func handleGetRealmCallers(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	a := newRealmUsageAPI(db)
	a.serve(w, r, a.callers)
}
