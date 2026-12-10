package database

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// realmUsageChainLocks holds, per chain, the lock that orders realm usage
// writes against a purge of the chain (PurgeChainAllData).
var realmUsageChainLocks sync.Map

func realmUsageChainLock(chainID string) *sync.RWMutex {
	v, _ := realmUsageChainLocks.LoadOrStore(chainID, &sync.RWMutex{})
	l, _ := v.(*sync.RWMutex) // the map holds only *sync.RWMutex
	return l
}

// WithRealmUsageWrite runs fn, a realm usage write or maintenance step of
// chainID, while no purge of the chain runs: a purge waits for fn to end,
// and fn waits for a purge in progress. fn must not call
// WithRealmUsageWrite or PurgeChainAllData.
func WithRealmUsageWrite(chainID string, fn func() error) error {
	l := realmUsageChainLock(chainID)
	l.RLock()
	defer l.RUnlock()
	return fn()
}

// RealmUsageEnabledKeyPrefix starts the admin_configs key of the per-chain
// realm usage flag, named like validator_report_enabled.<chain_id>. The key
// is RealmUsageEnabledKey(chainID); a missing key means off. It is not
// seeded.
const RealmUsageEnabledKeyPrefix = "realm_usage_enabled."

// RealmUsageEnabledKey is the admin_configs key of the realm usage flag of
// chainID.
func RealmUsageEnabledKey(chainID string) string {
	return RealmUsageEnabledKeyPrefix + chainID
}

// GetRealmUsageEnabledChains returns the chains whose realm usage flag is
// set to a true value. A value strconv.ParseBool cannot read counts as off.
func GetRealmUsageEnabledChains(db *gorm.DB) (map[string]bool, error) {
	var rows []AdminConfig
	// "_" is a LIKE wildcard: the prefix is checked again below.
	if err := db.Where("key LIKE ?", RealmUsageEnabledKeyPrefix+"%").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("GetRealmUsageEnabledChains: %w", err)
	}
	enabled := make(map[string]bool)
	for _, r := range rows {
		chainID, ok := strings.CutPrefix(r.Key, RealmUsageEnabledKeyPrefix)
		if !ok || chainID == "" {
			continue
		}
		if on, err := strconv.ParseBool(strings.TrimSpace(r.Value)); err == nil && on {
			enabled[chainID] = true
		}
	}
	return enabled, nil
}

// realmUsageDayOf is the UTC day of t, as Postgres reads a date literal.
func realmUsageDayOf(t time.Time) string {
	return t.UTC().Format("2006-01-02")
}

// touchRealmUsageDay queues the day of blockTime for a rollup and clears its
// completeness. A change to a sealed day never reaches its daily rows, so
// the day becomes partial.
func touchRealmUsageDay(tx *gorm.DB, chainID string, blockTime time.Time) error {
	err := tx.Exec(`
		INSERT INTO realm_usage_days (chain_id, day, needs_rollup, partial, sealed, pending_heights, complete)
		VALUES (?, CAST(? AS date), true, false, false, 0, false)
		ON CONFLICT (chain_id, day) DO UPDATE SET
			needs_rollup = NOT realm_usage_days.sealed,
			generation = realm_usage_days.generation + 1,
			partial = realm_usage_days.partial OR realm_usage_days.sealed,
			complete = false`,
		chainID, realmUsageDayOf(blockTime)).Error
	if err != nil {
		return fmt.Errorf("queue realm usage day: %w", err)
	}
	return nil
}

// maxRealmPartialSpanDays caps the days one MarkRealmUsageDaysPartial call
// writes, whatever block times an endpoint reported (older days are past
// any retention anyway).
const maxRealmPartialSpanDays = 3660

// MarkRealmUsageDaysPartial marks every UTC day from the day of from to the
// day of to (both included, at most maxRealmPartialSpanDays days back from
// to) as partial: some of its blocks were not counted.
func MarkRealmUsageDaysPartial(db *gorm.DB, chainID string, from, to time.Time) error {
	if chainID == "" || !validRealmBlockTime(from) || !validRealmBlockTime(to) {
		return fmt.Errorf("MarkRealmUsageDaysPartial: invalid chain %q or days %s..%s", chainID, from, to)
	}
	if to.Before(from) {
		from, to = to, from
	}
	if floor := to.AddDate(0, 0, -maxRealmPartialSpanDays); from.Before(floor) {
		from = floor
	}
	err := db.Exec(`
		INSERT INTO realm_usage_days (chain_id, day, needs_rollup, partial, sealed, pending_heights, complete)
		SELECT ?, CAST(d AS date), false, true, false, 0, false
		FROM generate_series(CAST(? AS date), CAST(? AS date), interval '1 day') AS d
		ON CONFLICT (chain_id, day) DO UPDATE SET partial = true, complete = false`,
		chainID, realmUsageDayOf(from), realmUsageDayOf(to)).Error
	if err != nil {
		return fmt.Errorf("MarkRealmUsageDaysPartial(%s): %w", chainID, err)
	}
	return nil
}

// MarkRealmUsageDayUncounted records that a block of the day of t was not
// counted (dropped, or older than the raw window): the day becomes partial,
// unless it is already complete (the block was then counted before).
func MarkRealmUsageDayUncounted(db *gorm.DB, chainID string, t time.Time) error {
	if chainID == "" || !validRealmBlockTime(t) {
		return fmt.Errorf("MarkRealmUsageDayUncounted: invalid chain %q or time %s", chainID, t)
	}
	err := db.Exec(`
		INSERT INTO realm_usage_days (chain_id, day, needs_rollup, partial, sealed, pending_heights, complete)
		VALUES (?, CAST(? AS date), false, true, false, 0, false)
		ON CONFLICT (chain_id, day) DO UPDATE SET partial = true, complete = false`,
		chainID, realmUsageDayOf(t)).Error
	if err != nil {
		return fmt.Errorf("MarkRealmUsageDayUncounted(%s): %w", chainID, err)
	}
	return nil
}

// GetRealmUsageChain returns the realm usage state of chainID, or nil when
// realm usage was never enabled for it.
func GetRealmUsageChain(db *gorm.DB, chainID string) (*RealmUsageChain, error) {
	var row RealmUsageChain
	err := db.Where("chain_id = ?", chainID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("GetRealmUsageChain(%s): %w", chainID, err)
	}
	return &row, nil
}

// EnableRealmUsageChain records that realm usage counts chainID from height
// on, observed at at. A chain already enabled is left unchanged. The day of
// at is partial (its earlier blocks are not counted), and so is every day
// since a previous disable.
func EnableRealmUsageChain(db *gorm.DB, chainID string, height int64, at time.Time) (*RealmUsageChain, error) {
	if chainID == "" || height <= 0 || !validRealmBlockTime(at) {
		return nil, fmt.Errorf("EnableRealmUsageChain: invalid chain %q, height %d or time %s", chainID, height, at)
	}
	at = at.UTC()
	var out RealmUsageChain
	err := db.Transaction(func(tx *gorm.DB) error {
		var row RealmUsageChain
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("chain_id = ?", chainID).Take(&row).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			row = RealmUsageChain{ChainID: chainID, FirstEnabledAt: at, EnabledHeight: height, EnabledAt: at}
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
				return err
			}
			// A concurrent enable won: keep its row.
			if err := tx.Where("chain_id = ?", chainID).Take(&row).Error; err != nil {
				return err
			}
			if err := MarkRealmUsageDaysPartial(tx, chainID, row.EnabledAt, row.EnabledAt); err != nil {
				return err
			}
		case err != nil:
			return err
		case row.DisabledAt != nil:
			if err := MarkRealmUsageDaysPartial(tx, chainID, *row.DisabledAt, at); err != nil {
				return err
			}
			if err := tx.Model(&RealmUsageChain{}).Where("chain_id = ?", chainID).Updates(map[string]any{
				"enabled_height": height, "enabled_at": at, "disabled_height": nil, "disabled_at": nil,
			}).Error; err != nil {
				return err
			}
			row.EnabledHeight, row.EnabledAt, row.DisabledHeight, row.DisabledAt = height, at, nil, nil
		}
		out = row
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("EnableRealmUsageChain(%s): %w", chainID, err)
	}
	return &out, nil
}

// DisableRealmUsageChain records that realm usage stopped for chainID at
// height (the first height not counted), observed at at. The day of at is partial. A chain never enabled,
// or already disabled, is left unchanged.
func DisableRealmUsageChain(db *gorm.DB, chainID string, height int64, at time.Time) error {
	if chainID == "" || height <= 0 || !validRealmBlockTime(at) {
		return fmt.Errorf("DisableRealmUsageChain: invalid chain %q, height %d or time %s", chainID, height, at)
	}
	at = at.UTC()
	err := db.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&RealmUsageChain{}).
			Where("chain_id = ? AND disabled_at IS NULL", chainID).
			Updates(map[string]any{"disabled_height": height, "disabled_at": at})
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		return MarkRealmUsageDaysPartial(tx, chainID, at, at)
	})
	if err != nil {
		return fmt.Errorf("DisableRealmUsageChain(%s): %w", chainID, err)
	}
	return nil
}

// ListRealmUsagePending returns up to limit pending heights of chainID with
// a block time from since to until, lowest height first, without their
// transactions.
func ListRealmUsagePending(db *gorm.DB, chainID string, since, until time.Time, limit int) ([]RealmUsageBlock, error) {
	var rows []RealmUsageBlock
	err := db.Select("chain_id", "height", "block_time", "status").
		Where("chain_id = ? AND status = ? AND block_time >= ? AND block_time <= ?", chainID, RealmUsageBlockPending, since.UTC(), until.UTC()).
		Order("height").Limit(limit).Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("ListRealmUsagePending(%s): %w", chainID, err)
	}
	return rows, nil
}

// GetRealmUsageDays returns the day states of chainID from the day of from
// to the day of to, oldest first.
func GetRealmUsageDays(db *gorm.DB, chainID string, from, to time.Time) ([]RealmUsageDay, error) {
	var rows []RealmUsageDay
	err := db.Where("chain_id = ? AND day >= CAST(? AS date) AND day <= CAST(? AS date)",
		chainID, realmUsageDayOf(from), realmUsageDayOf(to)).Order("day").Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("GetRealmUsageDays(%s): %w", chainID, err)
	}
	return rows, nil
}
