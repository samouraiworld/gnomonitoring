package gnovalidator

import (
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"gorm.io/gorm"
)

// Thresholds holds all tunable alert and monitoring parameters.
// Values are loaded from the admin_config DB table and cached in memory.
// Use GetThresholds() for thread-safe reads; call RefreshThresholds(db) after a write.
type Thresholds struct {
	WarningThreshold                 int
	CriticalThreshold                int
	AlertCriticalResendHours         int
	AlertWarningResendHours          int
	DeadValidatorSilenceDays         int
	StagnationFirstAlertSeconds      int
	StagnationRepeatMinutes          int
	RPCErrorCooldownMinutes          int
	NewValidatorScanMinutes          int
	AlertCheckIntervalSeconds        int
	RawRetentionDays                 int
	AggregatorPeriodMinutes          int
	RecentBlocksWindow               int
	GapReconciliationIntervalSeconds int
	GapReconciliationLookbackDays    int
	RPCHealthCheckSeconds            int
	RPCMaxLagBlocks                  int
	LatencyAlertEnabled              bool
	LatencyAlertCheckMinutes         int
	LatencyAlertWindowMinutes        int
	LatencyAlertMinLagMs             int
	LatencyAlertPeerFactor           float64
	LatencyAlertMinSamples           int
	LatencyAlertResendHours          int
	BFTAlertEnabled                  bool
	BFTAlertCheckMinutes             int
	BFTAlertWindowBlocks             int
	BFTAlertWarningLosses            int
	BFTAlertWarningMarginPct         float64
	BFTAlertCriticalMarginPct        float64
	// Realm usage retention in days (decision D5). Read from admin_config
	// with these defaults; the keys are not seeded.
	RealmUsageRawRetentionDays    int
	RealmUsageDetailRetentionDays int
	RealmUsageDailyRetentionDays  int
}

var (
	activeThresholds = Thresholds{
		WarningThreshold:                 5,
		CriticalThreshold:                30,
		AlertCriticalResendHours:         24,
		AlertWarningResendHours:          6,
		DeadValidatorSilenceDays:         7,
		StagnationFirstAlertSeconds:      20,
		StagnationRepeatMinutes:          30,
		RPCErrorCooldownMinutes:          10,
		NewValidatorScanMinutes:          5,
		AlertCheckIntervalSeconds:        20,
		RawRetentionDays:                 7,
		AggregatorPeriodMinutes:          60,
		RecentBlocksWindow:               50,
		GapReconciliationIntervalSeconds: 3600,
		GapReconciliationLookbackDays:    7,
		RPCHealthCheckSeconds:            60,
		RPCMaxLagBlocks:                  10,
		LatencyAlertEnabled:              true,
		LatencyAlertCheckMinutes:         5,
		LatencyAlertWindowMinutes:        60,
		LatencyAlertMinLagMs:             50,
		LatencyAlertPeerFactor:           3,
		LatencyAlertMinSamples:           300,
		LatencyAlertResendHours:          24,
		BFTAlertEnabled:                  true,
		BFTAlertCheckMinutes:             5,
		BFTAlertWindowBlocks:             100,
		BFTAlertWarningLosses:            1,
		BFTAlertWarningMarginPct:         10,
		BFTAlertCriticalMarginPct:        3,
		RealmUsageRawRetentionDays:       defaultRealmUsageRawRetentionDays,
		RealmUsageDetailRetentionDays:    defaultRealmUsageDetailRetentionDays,
		RealmUsageDailyRetentionDays:     defaultRealmUsageDailyRetentionDays,
	}
	thresholdsMu sync.RWMutex
)

// LoadThresholds reads all threshold values from the admin_config table and
// updates the in-memory cache. Called once at startup and after each admin write.
func LoadThresholds(db *gorm.DB) {
	thresholdsMu.Lock()
	defer thresholdsMu.Unlock()
	loaded := Thresholds{
		WarningThreshold:                 database.GetAdminConfigInt(db, "warning_threshold", 5),
		CriticalThreshold:                database.GetAdminConfigInt(db, "critical_threshold", 30),
		AlertCriticalResendHours:         database.GetAdminConfigInt(db, "alert_critical_resend_hours", 24),
		AlertWarningResendHours:          database.GetAdminConfigInt(db, "alert_warning_resend_hours", 6),
		DeadValidatorSilenceDays:         database.GetAdminConfigInt(db, "dead_validator_silence_days", 7),
		StagnationFirstAlertSeconds:      database.GetAdminConfigInt(db, "stagnation_first_alert_seconds", 20),
		StagnationRepeatMinutes:          database.GetAdminConfigInt(db, "stagnation_repeat_minutes", 30),
		RPCErrorCooldownMinutes:          database.GetAdminConfigInt(db, "rpc_error_cooldown_minutes", 10),
		NewValidatorScanMinutes:          database.GetAdminConfigInt(db, "new_validator_scan_minutes", 5),
		AlertCheckIntervalSeconds:        database.GetAdminConfigInt(db, "alert_check_interval_seconds", 20),
		RawRetentionDays:                 database.GetAdminConfigInt(db, "raw_retention_days", 7),
		AggregatorPeriodMinutes:          database.GetAdminConfigInt(db, "aggregator_period_minutes", 60),
		RecentBlocksWindow:               database.GetAdminConfigInt(db, "recent_blocks_window", 50),
		GapReconciliationIntervalSeconds: database.GetAdminConfigInt(db, "gap_reconciliation_interval_seconds", 3600),
		GapReconciliationLookbackDays:    database.GetAdminConfigInt(db, "gap_reconciliation_lookback_days", 7),
		RPCHealthCheckSeconds:            database.GetAdminConfigInt(db, "rpc_health_check_seconds", 60),
		RPCMaxLagBlocks:                  database.GetAdminConfigInt(db, "rpc_max_lag_blocks", 10),
		LatencyAlertEnabled:              database.GetAdminConfigBool(db, "latency_alert_enabled", true),
		LatencyAlertCheckMinutes:         database.GetAdminConfigInt(db, "latency_alert_check_minutes", 5),
		LatencyAlertWindowMinutes:        database.GetAdminConfigInt(db, "latency_alert_window_minutes", 60),
		LatencyAlertMinLagMs:             database.GetAdminConfigInt(db, "latency_alert_min_lag_ms", 50),
		LatencyAlertPeerFactor:           database.GetAdminConfigFloat(db, "latency_alert_peer_factor", 3),
		LatencyAlertMinSamples:           database.GetAdminConfigInt(db, "latency_alert_min_samples", 300),
		LatencyAlertResendHours:          database.GetAdminConfigInt(db, "latency_alert_resend_hours", 24),
		BFTAlertEnabled:                  database.GetAdminConfigBool(db, "bft_alert_enabled", true),
		BFTAlertCheckMinutes:             database.GetAdminConfigInt(db, "bft_alert_check_minutes", 5),
		BFTAlertWindowBlocks:             database.GetAdminConfigInt(db, "bft_alert_window_blocks", 100),
		BFTAlertWarningLosses:            database.GetAdminConfigInt(db, "bft_alert_warning_losses", 1),
		BFTAlertWarningMarginPct:         database.GetAdminConfigFloat(db, "bft_alert_warning_margin_pct", 10),
		BFTAlertCriticalMarginPct:        database.GetAdminConfigFloat(db, "bft_alert_critical_margin_pct", 3),
		RealmUsageRawRetentionDays:       database.GetAdminConfigInt(db, "realm_usage_retention_raw_days", defaultRealmUsageRawRetentionDays),
		RealmUsageDetailRetentionDays:    database.GetAdminConfigInt(db, "realm_usage_retention_detail_days", defaultRealmUsageDetailRetentionDays),
		RealmUsageDailyRetentionDays:     database.GetAdminConfigInt(db, "realm_usage_retention_daily_days", defaultRealmUsageDailyRetentionDays),
	}
	if enabledChains, err := database.GetRealmUsageEnabledChains(db); err != nil {
		// Keep the flags already loaded: a failed read must not turn realm
		// usage off (and record a disable) on every chain.
		log.Printf("[thresholds] realm usage flags not read, previous flags kept: %v", err)
	} else {
		realmUsageEnabledChains.Store(&enabledChains)
	}
	activeThresholds = sanitizeRealmUsageRetention(sanitizeBFTThresholds(sanitizeLatencyThresholds(loaded)))
	log.Printf("[thresholds] loaded: warning=%d critical=%d resend_critical=%dh resend_warning=%dh stagnation_first=%ds stagnation_repeat=%dmin",
		activeThresholds.WarningThreshold,
		activeThresholds.CriticalThreshold,
		activeThresholds.AlertCriticalResendHours,
		activeThresholds.AlertWarningResendHours,
		activeThresholds.StagnationFirstAlertSeconds,
		activeThresholds.StagnationRepeatMinutes,
	)
}

// realmUsageEnabledChains holds the chains whose admin flag
// realm_usage_enabled.<chain_id> is on (default off), loaded with the
// thresholds. Kept out of Thresholds so that struct stays comparable. The
// map is never changed after it is stored.
var realmUsageEnabledChains atomic.Pointer[map[string]bool]

// realmUsageFlag reports whether the realm usage flag of chainID is on, and
// whether the flags were ever loaded (known is false when every read of
// them failed since startup).
func realmUsageFlag(chainID string) (on, known bool) {
	m := realmUsageEnabledChains.Load()
	if m == nil {
		return false, false
	}
	return (*m)[chainID], true
}

// GetThresholds returns a snapshot of the current threshold values.
func GetThresholds() Thresholds {
	thresholdsMu.RLock()
	defer thresholdsMu.RUnlock()
	return activeThresholds
}

// RefreshThresholds reloads thresholds from DB. Called by admin PUT /admin/config/thresholds.
func RefreshThresholds(db *gorm.DB) {
	LoadThresholds(db)
}

// Helper methods to convert to time.Duration.

func (t Thresholds) StagnationFirstAlert() time.Duration {
	return time.Duration(t.StagnationFirstAlertSeconds) * time.Second
}

func (t Thresholds) StagnationRepeat() time.Duration {
	return time.Duration(t.StagnationRepeatMinutes) * time.Minute
}

func (t Thresholds) RPCErrorCooldown() time.Duration {
	return time.Duration(t.RPCErrorCooldownMinutes) * time.Minute
}

func (t Thresholds) AlertCheckInterval() time.Duration {
	return time.Duration(t.AlertCheckIntervalSeconds) * time.Second
}

func (t Thresholds) NewValidatorScan() time.Duration {
	return time.Duration(t.NewValidatorScanMinutes) * time.Minute
}

func (t Thresholds) AggregatorPeriod() time.Duration {
	return time.Duration(t.AggregatorPeriodMinutes) * time.Minute
}

func (t Thresholds) GapReconciliationInterval() time.Duration {
	return time.Duration(t.GapReconciliationIntervalSeconds) * time.Second
}

// RPCHealthCheckInterval is how often the RPC pool probes its endpoints to
// promote the highest-priority healthy one. Lower = faster return to the
// primary, at the cost of one extra /status call per endpoint per interval.
func (t Thresholds) RPCHealthCheckInterval() time.Duration {
	return time.Duration(t.RPCHealthCheckSeconds) * time.Second
}

// ResendHoursForLevel returns the minimum hours between two alerts of the same level
// for the same validator. CRITICAL: 24h, WARNING: 6h (configurable via admin_config).
func (t Thresholds) ResendHoursForLevel(level string) int {
	if level == "CRITICAL" {
		return t.AlertCriticalResendHours
	}
	return t.AlertWarningResendHours
}

// Realm usage retention defaults, in days (decision D5): raw rows 7, callers
// and functions 90, daily realm rows 400.
const (
	defaultRealmUsageRawRetentionDays    = 7
	defaultRealmUsageDetailRetentionDays = 90
	defaultRealmUsageDailyRetentionDays  = 400
)

// sanitizeRealmUsageRetention brings the realm usage retentions within the
// bounds database.PruneRealmUsage accepts: raw rows in [3, 90] days (the
// rollup rebuilds every day that still has raw rows each hour), callers,
// functions and daily rows in [raw + 1, 36 500] days, so the rollup never
// rebuilds daily rows the same pass would prune.
func sanitizeRealmUsageRetention(t Thresholds) Thresholds {
	clamp := func(key string, val *int, lo, hi int) {
		if c := min(max(*val, lo), hi); c != *val {
			log.Printf("[thresholds] %s = %d is out of [%d, %d], using %d", key, *val, lo, hi, c)
			*val = c
		}
	}
	clamp("realm_usage_retention_raw_days", &t.RealmUsageRawRetentionDays,
		database.RealmUsageMinRetentionDays, database.RealmUsageMaxRawRetentionDays)
	floor := t.RealmUsageRawRetentionDays + 1
	clamp("realm_usage_retention_detail_days", &t.RealmUsageDetailRetentionDays, floor, database.RealmUsageMaxRetentionDays)
	clamp("realm_usage_retention_daily_days", &t.RealmUsageDailyRetentionDays, floor, database.RealmUsageMaxRetentionDays)
	return t
}

// sanitizeLatencyThresholds replaces any non-positive latency-alert value with
// its default. A zero window or zero min-samples would make the alert fire on
// no data at all, and a zero peer factor would make every validator trigger.
func sanitizeLatencyThresholds(t Thresholds) Thresholds {
	if t.LatencyAlertCheckMinutes <= 0 {
		log.Printf("[thresholds] latency_alert_check_minutes <= 0, using default 5")
		t.LatencyAlertCheckMinutes = 5
	}
	if t.LatencyAlertWindowMinutes <= 0 {
		log.Printf("[thresholds] latency_alert_window_minutes <= 0, using default 60")
		t.LatencyAlertWindowMinutes = 60
	}
	if t.LatencyAlertMinLagMs <= 0 {
		log.Printf("[thresholds] latency_alert_min_lag_ms <= 0, using default 50")
		t.LatencyAlertMinLagMs = 50
	}
	if t.LatencyAlertPeerFactor <= 0 {
		log.Printf("[thresholds] latency_alert_peer_factor <= 0, using default 3")
		t.LatencyAlertPeerFactor = 3
	}
	if t.LatencyAlertMinSamples <= 0 {
		log.Printf("[thresholds] latency_alert_min_samples <= 0, using default 300")
		t.LatencyAlertMinSamples = 300
	}
	if t.LatencyAlertResendHours <= 0 {
		log.Printf("[thresholds] latency_alert_resend_hours <= 0, using default 24")
		t.LatencyAlertResendHours = 24
	}
	return t
}

// LatencyAlertCheckInterval is how often WatchLatencyAlerts evaluates signing
// latency. Read at the start of every cycle, so an admin edit takes effect on
// the next one.
func (t Thresholds) LatencyAlertCheckInterval() time.Duration {
	return time.Duration(t.LatencyAlertCheckMinutes) * time.Minute
}

// sanitizeBFTThresholds replaces any out-of-range BFT-alert value with its
// default. A zero window would hold no block, a huge window or a huge
// interval turns the check into a full-table scan or (once the duration
// overflows) a hot loop, and a negative threshold has no meaning. A warning margin
// below the critical one is kept: the critical check runs first, so the
// warning band is then simply empty.
func sanitizeBFTThresholds(t Thresholds) Thresholds {
	if t.BFTAlertCheckMinutes <= 0 || t.BFTAlertCheckMinutes > 1440 {
		log.Printf("[thresholds] bft_alert_check_minutes outside 1..1440, using default 5")
		t.BFTAlertCheckMinutes = 5
	}
	if t.BFTAlertWindowBlocks <= 0 || t.BFTAlertWindowBlocks > 10000 {
		log.Printf("[thresholds] bft_alert_window_blocks outside 1..10000, using default 100")
		t.BFTAlertWindowBlocks = 100
	}
	if t.BFTAlertWarningLosses < 0 {
		log.Printf("[thresholds] bft_alert_warning_losses < 0, using default 1")
		t.BFTAlertWarningLosses = 1
	}
	// The margin above 2/3 never exceeds 100/3 (every validator online): a
	// threshold above that would keep a fully healthy chain in alert.
	if t.BFTAlertWarningMarginPct < 0 || t.BFTAlertWarningMarginPct > 100.0/3 {
		log.Printf("[thresholds] bft_alert_warning_margin_pct outside 0..33.3, using default 10")
		t.BFTAlertWarningMarginPct = 10
	}
	if t.BFTAlertCriticalMarginPct < 0 || t.BFTAlertCriticalMarginPct > 100.0/3 {
		log.Printf("[thresholds] bft_alert_critical_margin_pct outside 0..33.3, using default 3")
		t.BFTAlertCriticalMarginPct = 3
	}
	return t
}

// BFTAlertCheckInterval is how often WatchBFTAlerts evaluates the BFT
// margin. Read at the start of every cycle, so an admin edit takes effect on
// the next one.
func (t Thresholds) BFTAlertCheckInterval() time.Duration {
	return time.Duration(t.BFTAlertCheckMinutes) * time.Minute
}
