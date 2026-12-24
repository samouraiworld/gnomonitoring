package database

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

type Govdao struct {
	Id      int    `gorm:"primaryKey;autoIncrement:false;column:id"`
	ChainID string `gorm:"primaryKey;column:chain_id;not null;default:'betanet'"`
	Url     string `gorm:"column:url;" `
	Title   string `gorm:"column:title;" `
	Tx      string `gorm:"column:tx;" `
	Status  string `gorm:"column:status;" `
	// StatusSynced reports whether Status came from a successful on-chain
	// read. Rows written before the proposal-status parser was fixed default
	// to false: the old parser reported every rejected proposal as
	// "IN PROGRESS", so their stored status cannot be trusted. The watcher
	// reconciles such a row against the chain once, silently, before it starts
	// treating status changes as live events worth announcing.
	StatusSynced bool `gorm:"column:status_synced;not null;default:false"`
}
type Telegram struct {
	ChatID    int64  `gorm:"primaryKey;column:chat_id;"                                           json:"chat_id"`
	Type      string `gorm:"primaryKey;column:type;not null;check:type IN ('govdao','validator')" json:"chat_type"`
	ChainID   string `gorm:"column:chain_id;not null;default:'betanet'"                             json:"chain_id"`
	ChatTitle string `gorm:"column:chat_title;not null;default:''"                                json:"chat_title"`
}
type TelegramHourReport struct {
	ChatID            int64  `gorm:"primaryKey;column:chat_id;"                          json:"chat_id"`
	ChainID           string `gorm:"primaryKey;column:chain_id;not null;default:'betanet'" json:"chain_id"`
	DailyReportHour   int    `gorm:"column:daily_report_hour;default:9"                  json:"daily_report_hour"`
	DailyReportMinute int    `gorm:"column:daily_report_minute;default:0"                json:"daily_report_minute"`
	Activate          bool   `gorm:"column:activate;default:true"                        json:"activate"`
	Timezone          string `gorm:"column:timezone;default:'Europe/Paris'"                json:"timezone"`
}

type TelegramValidatorSub struct {
	ID        uint      `gorm:"primaryKey;autoIncrement"                                                                   json:"ID"`
	ChatID    int64     `gorm:"index:idx_tvs_chain_addr_chatid,unique,priority:3;not null"                                 json:"chat_id"`
	ChainID   string    `gorm:"column:chain_id;not null;default:'betanet';index:idx_tvs_chain_addr_chatid,unique,priority:1" json:"chain_id"`
	Moniker   string    `gorm:"size:64;index"                                                                              json:"moniker"`
	Addr      string    `gorm:"index:idx_tvs_chain_addr_chatid,unique,priority:2;not null"                                 json:"addr"`
	Activate  bool      `gorm:"default:true;index"                                                                         json:"activate"`
	CreatedAt time.Time `gorm:"autoCreateTime"                                                                             json:"-"`
}
type ParticipationRate struct {
	Addr              string  `json:"addr"`
	Moniker           string  `json:"moniker"`
	ParticipationRate float64 `json:"participationRate"`
}

// User is one alerts account. Name and Email are nil for a wallet user
// (user_identity gno_address): wallet users never give gnomonitoring an email.
// Both columns are nullable (ApplyUsersNullableIdentityMigration); a non-NULL
// email stays unique.
type User struct {
	UserID    string    `gorm:"primaryKey;column:user_id" json:"user_id"`
	Name      *string   `gorm:"column:nameuser" json:"name"`
	Email     *string   `gorm:"column:email;uniqueIndex" json:"email"`
	CreatedAt time.Time `gorm:"column:created_at;autoCreateTime" json:"created_at"`
}
type HourReport struct {
	UserID            string `gorm:"primaryKey;column:user_id;not null" `
	DailyReportHour   int    `gorm:"column:daily_report_hour;default:9" json:"daily_report_hour"`
	DailyReportMinute int    `gorm:"column:daily_report_minute;default:0" json:"daily_report_minute"`
	Timezone          string `gorm:"column:timezone;default:'Europe/Paris'" `
}

type AlertContact struct {
	ID          int       `gorm:"primaryKey;autoIncrement;column:id"`
	CreatedAt   time.Time `gorm:"column:created_at;autoCreateTime"`
	UserID      string    `gorm:"column:user_id;not null;index:idx_alert_contacts_user" `
	Moniker     string    `gorm:"column:moniker;not null" `
	NameContact string    `gorm:"column:namecontact;not null" `
	MentionTag  string    `gorm:"column:mention_tag" `
	IDwebhook   int       `gorm:"column:id_webhook" `
}

type WebhookGovDAO struct {
	ID            int       `gorm:"primaryKey;autoIncrement;column:id" `
	CreatedAt     time.Time `gorm:"column:created_at;autoCreateTime" `
	Description   string    `gorm:"column:description" `
	UserID        string    `gorm:"column:user_id;not null;index:idx_webhooks_govdao_user" `
	URL           string    `gorm:"column:url;not null" `
	Type          string    `gorm:"column:type;not null;check:type IN ('discord','slack')" `
	LastCheckedID int       `gorm:"column:last_checked_id;not null;default:-1" `
	ChainID       *string   `gorm:"column:chain_id;default:null" json:"chain_id"`
	WebhookDeliveryState
}
type WebhookValidator struct {
	ID          int       `gorm:"primaryKey;autoIncrement;column:id"`
	CreatedAt   time.Time `gorm:"column:created_at;autoCreateTime" `
	Description string    `gorm:"column:description" `
	UserID      string    `gorm:"column:user_id;not null;index:idx_webhooks_validator_user" `
	URL         string    `gorm:"column:url;not null" `
	Type        string    `gorm:"column:type;not null;check:type IN ('discord','slack')" `
	ChainID     *string   `gorm:"column:chain_id;default:null" json:"chain_id"`
	WebhookDeliveryState
}

// WebhookDeliveryState is the delivery health of a webhook row, shown to its
// owner. A permanent failure (the webhook is gone or refused) adds one to
// ConsecutiveFailures, a success resets it; at the threshold DisabledAt is
// set and the fan-outs skip the row until its owner edits it (PUT). A
// transient failure only updates LastFailureAt and LastStatus. LastStatus is
// the HTTP status the last failed send got, nil when it got no answer.
type WebhookDeliveryState struct {
	ConsecutiveFailures int        `gorm:"column:consecutive_failures;not null;default:0" json:"consecutive_failures"`
	LastFailureAt       *time.Time `gorm:"column:last_failure_at" json:"last_failure_at"`
	LastStatus          *int       `gorm:"column:last_status" json:"last_status"`
	DisabledAt          *time.Time `gorm:"column:disabled_at" json:"disabled_at"`
}

// WalletCreateEvent records one row created on a user route with
// user_identity gno_address (a webhook or an alert contact). The table is
// append-only apart from pruning events older than the quota window, so
// deleting the row an event records does not give its quota back.
type WalletCreateEvent struct {
	ID        int64     `gorm:"primaryKey;autoIncrement;column:id"`
	UserID    string    `gorm:"column:user_id;not null;index:idx_wallet_create_events_user_created,priority:1"`
	CreatedAt time.Time `gorm:"column:created_at;not null;index:idx_wallet_create_events_created;index:idx_wallet_create_events_user_created,priority:2"`
}

type DailyParticipation struct {
	ID             uint64    `gorm:"column:id;primaryKey;autoIncrement"`
	Date           time.Time `gorm:"column:date"`
	BlockHeight    int64     `gorm:"column:block_height;uniqueIndex:uniq_chain_addr_height,priority:3"`
	ChainID        string    `gorm:"column:chain_id;not null;default:'betanet';uniqueIndex:uniq_chain_addr_height,priority:1"`
	Moniker        string    `gorm:"column:moniker"`
	Addr           string    `gorm:"column:addr;not null;uniqueIndex:uniq_chain_addr_height,priority:2"`
	Participated   bool      `gorm:"column:participated;not null"`
	TxContribution bool      `gorm:"column:tx_contribution;not null"`
	Proposed       bool      `gorm:"column:proposed;not null;default:false"`
	// Signing latency of this validator's precommit for the commit carried by
	// this block (h-1). NULL when the validator did not sign it, and for rows
	// written before latency tracking existed.
	PrecommitLagMs *int64 `gorm:"column:precommit_lag_ms"`
	LateForQuorum  *bool  `gorm:"column:late_for_quorum"`
}

type DailyParticipationAgrega struct {
	ChainID             string `gorm:"column:chain_id;not null;primaryKey"`
	Addr                string `gorm:"column:addr;not null;primaryKey"`
	BlockDate           string `gorm:"column:block_date;not null;primaryKey"` // DATE string YYYY-MM-DD
	Moniker             string `gorm:"column:moniker"`
	ParticipatedCount   int    `gorm:"column:participated_count;not null"`
	MissedCount         int    `gorm:"column:missed_count;not null"`
	TxContributionCount int    `gorm:"column:tx_contribution_count;not null"`
	TotalBlocks         int    `gorm:"column:total_blocks;not null"`
	FirstBlockHeight    int64  `gorm:"column:first_block_height;not null"`
	LastBlockHeight     int64  `gorm:"column:last_block_height;not null"`
	ProposedCount       int    `gorm:"column:proposed_count;not null;default:0"`
	// Signing latency rolled up from daily_participations before raw rows are
	// pruned. LateForQuorumSamples is the denominator (rows with a known
	// late_for_quorum). The percentiles are NULL when no lag was recorded
	// that day, including every day before latency tracking existed.
	LateForQuorumCount   int      `gorm:"column:late_for_quorum_count;not null;default:0"`
	LateForQuorumSamples int      `gorm:"column:late_for_quorum_samples;not null;default:0"`
	PrecommitLagP50Ms    *float64 `gorm:"column:precommit_lag_p50_ms"`
	PrecommitLagP90Ms    *float64 `gorm:"column:precommit_lag_p90_ms"`
}

type AlertLog struct {
	ID          uint      `gorm:"primaryKey;autoIncrement;column:id"                              json:"ID"`
	ChainID     string    `gorm:"column:chain_id;not null;default:'betanet';index:idx_al_chain_addr,priority:1" json:"chain_id"`
	Addr        string    `gorm:"column:addr;not null;index:idx_al_chain_addr,priority:2"         json:"addr"`
	Moniker     string    `gorm:"column:moniker;not null"                                         json:"moniker"`
	Level       string    `gorm:"column:level;not null"                                           json:"level"`
	StartHeight int64     `gorm:"column:start_height;not null"                                    json:"start_height"`
	EndHeight   int64     `gorm:"column:end_height;not null"                                      json:"end_height"`
	Skipped     bool      `gorm:"column:skipped;not null"                                         json:"skipped"`
	Msg         string    `gorm:"column:msg"                                                      json:"msg"`
	SentAt      time.Time `gorm:"column:sent_at;autoCreateTime"                                   json:"sent_at"`
}

type AddrMoniker struct {
	ID               uint   `gorm:"primaryKey;autoIncrement;column:id"                                     json:"ID"`
	ChainID          string `gorm:"column:chain_id;not null;default:'betanet';uniqueIndex:uniq_chain_addr,priority:1" json:"chain_id"`
	Addr             string `gorm:"column:addr;not null;uniqueIndex:uniq_chain_addr,priority:2"            json:"addr"`
	Moniker          string `gorm:"column:moniker;not null"                                                json:"moniker"`
	FirstActiveBlock int64  `gorm:"column:first_active_block;default:-1"                                   json:"first_active_block"`
	VotingPower      int64  `gorm:"column:voting_power;not null;default:0"                                 json:"voting_power"`
}
type AlertSummary struct {
	Moniker     string    `json:"moniker"`
	Addr        string    `json:"addr"`
	Level       string    `json:"level"`
	StartHeight int64     `json:"startHeight"`
	EndHeight   int64     `json:"endHeight"`
	Msg         string    `json:"msg"`
	SentAt      time.Time `json:"sentAt"`
}
type UptimeMetrics struct {
	Moniker string  `json:"moniker"`
	Addr    string  `json:"addr"`
	Uptime  float64 `json:"uptime"`
}
type OperationTimeMetrics struct {
	Moniker      string  `json:"moniker"`
	Addr         string  `json:"addr"`
	LastDownDate string  `json:"lastDownDate"`
	LastUpDate   string  `json:"lastUpDate"`
	DaysDiff     float64 `json:"operationTime"`
}
type TxContribMetrics struct {
	Moniker   string  ` json:"moniker"`
	Addr      string  `json:"addr"`
	TxContrib float64 `json:"txContrib"`
}
type MissingBlockMetrics struct {
	Moniker      string ` json:"moniker"`
	Addr         string `json:"addr"`
	MissingBlock int    `json:"missingBlock"`
}
type FirstSeenMetrics struct {
	Addr      string `json:"addr"`
	Moniker   string `json:"moniker"`
	FirstSeen string `json:"firstSeen"`
}

type AdminConfig struct {
	Key   string `gorm:"primaryKey;column:key"`
	Value string `gorm:"column:value;not null"`
}

// ApplyUsersNullableIdentityMigration makes users.email and users.nameuser
// nullable, so wallet users, who give no email and no name, can be stored with
// NULL. The unique index on users.email is kept: Postgres treats NULLs as
// distinct, so any number of wallet users fit, and two accounts still cannot
// share a non-NULL email. Explicit because GORM AutoMigrate is not relied on
// for NOT NULL. Idempotent: a column already nullable is not altered, so a
// restart takes no ACCESS EXCLUSIVE lock on users.
func ApplyUsersNullableIdentityMigration(db *gorm.DB) error {
	for _, column := range []string{"email", "nameuser"} {
		var nullable string
		err := db.Raw(`
			SELECT is_nullable FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = 'users' AND column_name = ?`, column).
			Scan(&nullable).Error
		if err != nil {
			return fmt.Errorf("users.%s nullability check: %w", column, err)
		}
		if nullable == "YES" {
			continue
		}
		if err := db.Exec(`ALTER TABLE users ALTER COLUMN ` + column + ` DROP NOT NULL`).Error; err != nil {
			return fmt.Errorf("users.%s drop not null: %w", column, err)
		}
	}
	return nil
}

// ApplyMultiChainMigrations adds chain_id columns to existing tables when upgrading
// from a single-chain schema. It is idempotent: it checks for column existence first.
func ApplyMultiChainMigrations(db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("ApplyMultiChainMigrations: get sql.DB: %w", err)
	}

	// Check whether chain_id already exists in daily_participations.
	var count int
	row := sqlDB.QueryRow(`
		SELECT COUNT(*) FROM information_schema.columns
		WHERE table_schema = current_schema()
		  AND table_name = 'daily_participations'
		  AND column_name = 'chain_id'
	`)
	if err := row.Scan(&count); err != nil {
		return fmt.Errorf("ApplyMultiChainMigrations: information_schema check: %w", err)
	}

	// If chain_id already present, migrations have already been applied.
	if count > 0 {
		return nil
	}

	type alteration struct {
		table string
		stmt  string
	}
	alterations := []alteration{
		{"daily_participations", "ALTER TABLE daily_participations ADD COLUMN chain_id TEXT NOT NULL DEFAULT 'betanet'"},
		{"alert_logs", "ALTER TABLE alert_logs ADD COLUMN chain_id TEXT NOT NULL DEFAULT 'betanet'"},
		{"addr_monikers", "ALTER TABLE addr_monikers ADD COLUMN chain_id TEXT NOT NULL DEFAULT 'betanet'"},
		{"govdao", "ALTER TABLE govdao ADD COLUMN chain_id TEXT NOT NULL DEFAULT 'betanet'"},
		{"webhooks_validators", "ALTER TABLE webhooks_validators ADD COLUMN chain_id TEXT DEFAULT NULL"},
		{"webhooks_gov_d_a_os", "ALTER TABLE webhooks_gov_d_a_os ADD COLUMN chain_id TEXT DEFAULT NULL"},
		{"telegram_validator_subs", "ALTER TABLE telegram_validator_subs ADD COLUMN chain_id TEXT NOT NULL DEFAULT 'betanet'"},
	}

	for _, a := range alterations {
		if _, err := sqlDB.Exec(a.stmt); err != nil {
			return fmt.Errorf("ApplyMultiChainMigrations: alter %s: %w", a.table, err)
		}
	}

	return nil
}

// ApplyTelegramChainIDMigration adds chain_id column to the telegrams table.
// It is idempotent: it checks for column existence first.
func ApplyTelegramChainIDMigration(db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("ApplyTelegramChainIDMigration: get sql.DB: %w", err)
	}
	var count int
	if err := sqlDB.QueryRow(
		`SELECT COUNT(*) FROM information_schema.columns
		WHERE table_schema = current_schema()
		  AND table_name = 'telegrams'
		  AND column_name = 'chain_id'`,
	).Scan(&count); err != nil {
		return fmt.Errorf("ApplyTelegramChainIDMigration: information_schema check: %w", err)
	}
	if count > 0 {
		return nil
	}
	if _, err := sqlDB.Exec(
		`ALTER TABLE telegrams ADD COLUMN chain_id TEXT NOT NULL DEFAULT 'betanet'`,
	); err != nil {
		return fmt.Errorf("ApplyTelegramChainIDMigration: alter: %w", err)
	}
	return nil
}

// ApplyGovdaoCompositePrimaryKeyMigration changes the govdaos primary key from
// id alone to the composite (chain_id, id). Proposal IDs are per-chain
// sequential counters, so two chains inevitably reuse the same integer id;
// with id alone as the PK, InsertGovdao's ON CONFLICT DO NOTHING silently
// dropped every chain's row that collided with another chain's already-stored
// id. Idempotent: checks whether chain_id is already part of the primary key
// before altering. Safe on existing data: the old id-only PK already
// guaranteed at most one row per id, so no row can violate the new
// (chain_id, id) uniqueness.
func ApplyGovdaoCompositePrimaryKeyMigration(db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("ApplyGovdaoCompositePrimaryKeyMigration: get sql.DB: %w", err)
	}

	var count int
	if err := sqlDB.QueryRow(`
		SELECT COUNT(*)
		FROM information_schema.key_column_usage kcu
		JOIN information_schema.table_constraints tc
		  ON tc.constraint_name = kcu.constraint_name
		 AND tc.table_schema = kcu.table_schema
		WHERE tc.table_schema = current_schema()
		  AND tc.table_name = 'govdaos'
		  AND tc.constraint_type = 'PRIMARY KEY'
		  AND kcu.column_name = 'chain_id'
	`).Scan(&count); err != nil {
		return fmt.Errorf("ApplyGovdaoCompositePrimaryKeyMigration: check: %w", err)
	}
	if count > 0 {
		// chain_id is already part of the primary key.
		return nil
	}

	var pkName string
	if err := sqlDB.QueryRow(`
		SELECT constraint_name FROM information_schema.table_constraints
		WHERE table_schema = current_schema()
		  AND table_name = 'govdaos'
		  AND constraint_type = 'PRIMARY KEY'
	`).Scan(&pkName); err != nil {
		return fmt.Errorf("ApplyGovdaoCompositePrimaryKeyMigration: find existing pk: %w", err)
	}

	if _, err := sqlDB.Exec(fmt.Sprintf(`ALTER TABLE govdaos DROP CONSTRAINT %q`, pkName)); err != nil {
		return fmt.Errorf("ApplyGovdaoCompositePrimaryKeyMigration: drop old pk: %w", err)
	}
	if _, err := sqlDB.Exec(`ALTER TABLE govdaos ADD PRIMARY KEY (chain_id, id)`); err != nil {
		return fmt.Errorf("ApplyGovdaoCompositePrimaryKeyMigration: add composite pk: %w", err)
	}
	return nil
}

// CreateOrReplaceIndexes drops legacy single-chain indexes and creates new
// compound (chain_id, …) indexes suited for multi-chain queries.
func CreateOrReplaceIndexes(db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("CreateOrReplaceIndexes: get sql.DB: %w", err)
	}

	drops := []string{
		"DROP INDEX IF EXISTS idx_dp_addr",
		"DROP INDEX IF EXISTS idx_dp_block_height",
		"DROP INDEX IF EXISTS idx_dp_date",
		"DROP INDEX IF EXISTS idx_dp_addr_participated",
		"DROP INDEX IF EXISTS idx_dp_addr_date",
		"DROP INDEX IF EXISTS idx_tvs_addr_chatid",
		// Redundant with the unique index / covered by wider prefixes — see the
		// 2026-07-08 Postgres CPU plan. Dropping them cuts per-write index
		// maintenance without losing query coverage.
		"DROP INDEX IF EXISTS idx_dp_chain_addr_blockheight", // exact duplicate of the (chain_id, addr, block_height) unique index
		"DROP INDEX IF EXISTS idx_dp_chain_addr",             // left-prefix of the unique index and of idx_dp_chain_addr_participated
		"DROP INDEX IF EXISTS idx_dp_chain_date",             // left-prefix of idx_dp_chain_date_addr
	}
	for _, stmt := range drops {
		if _, err := sqlDB.Exec(stmt); err != nil {
			return fmt.Errorf("CreateOrReplaceIndexes: drop: %w", err)
		}
	}

	creates := []string{
		"CREATE INDEX IF NOT EXISTS idx_dp_chain_block_height ON daily_participations(chain_id, block_height)",
		"CREATE INDEX IF NOT EXISTS idx_dp_chain_addr_participated ON daily_participations(chain_id, addr, participated)",
		"CREATE INDEX IF NOT EXISTS idx_al_chain_addr ON alert_logs(chain_id, addr)",
		"CREATE UNIQUE INDEX IF NOT EXISTS idx_tvs_chain_addr_chatid ON telegram_validator_subs(chain_id, addr, chat_id)",
		// Index for date-range queries with addr grouping (TxContrib, MissingBlock, ParticipationRate).
		// The (chain_id, addr, block_height) covering index is redundant with the unique
		// index of the same columns, so it is intentionally not (re)created here.
		"CREATE INDEX IF NOT EXISTS idx_dp_chain_date_addr ON daily_participations(chain_id, date, addr)",
		// Index for alert_logs sent_at ordering (used by GetActiveAlertCount CTE)
		"CREATE INDEX IF NOT EXISTS idx_al_chain_addr_sentat ON alert_logs(chain_id, addr, sent_at)",
	}
	for _, stmt := range creates {
		if _, err := sqlDB.Exec(stmt); err != nil {
			return fmt.Errorf("CreateOrReplaceIndexes: create: %w", err)
		}
	}

	return nil
}

// CreatePartialIndexes adds Postgres partial indexes for the frequent filtered
// scans on daily_participations (missed vs. active). Partial indexes are smaller
// than full indexes and faster for the alert/metric queries that always filter
// on participated. Idempotent.
func CreatePartialIndexes(db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("CreatePartialIndexes: get sql.DB: %w", err)
	}

	creates := []string{
		// Serves GetMissedWindows, GetMissedBlocksWindow, MissingBlock, GetMissedBlocksLast24h.
		"CREATE INDEX IF NOT EXISTS idx_dp_chain_addr_missed ON daily_participations(chain_id, addr, date) WHERE participated = false",
		// Serves the dead-validator silence check in WatchValidatorAlerts and the
		// resume-height lookup in SendResolveAlerts.
		"CREATE INDEX IF NOT EXISTS idx_dp_chain_addr_active ON daily_participations(chain_id, addr, date) WHERE participated = true",
	}
	for _, stmt := range creates {
		if _, err := sqlDB.Exec(stmt); err != nil {
			return fmt.Errorf("CreatePartialIndexes: create: %w", err)
		}
	}

	return nil
}

// CreateAggregaIndexes creates covering indexes on daily_participation_agrega
// to speed up date-range and per-validator queries. Idempotent.
func CreateAggregaIndexes(db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("CreateAggregaIndexes: get sql.DB: %w", err)
	}

	creates := []string{
		"CREATE INDEX IF NOT EXISTS idx_dpa_chain_date      ON daily_participation_agregas(chain_id, block_date)",
		"CREATE INDEX IF NOT EXISTS idx_dpa_chain_addr_date ON daily_participation_agregas(chain_id, addr, block_date)",
	}
	for _, stmt := range creates {
		if _, err := sqlDB.Exec(stmt); err != nil {
			return fmt.Errorf("CreateAggregaIndexes: create: %w", err)
		}
	}

	return nil
}

// ensureUTCTimeZone appends a TimeZone=UTC parameter to dsn if the caller
// hasn't already set one. Every report query (see db_score.go) assumes block
// timestamps are bucketed into calendar days (via ::date casts on the
// timestamptz `date`/`block_date` columns) in UTC; without pinning the
// session timezone, a non-UTC default shifts that bucketing and desyncs it
// from the UTC period boundaries the report uses, silently double-counting
// or dropping blocks near midnight.
func ensureUTCTimeZone(dsn string) string {
	if strings.Contains(strings.ToLower(dsn), "timezone=") {
		return dsn
	}
	return strings.TrimSpace(dsn) + " TimeZone=UTC"
}

// ApplyDailyParticipationsVacuumTuning sets an aggressive per-table autovacuum
// policy on the hot, high-churn daily_participations table so vacuums run more
// often on smaller batches instead of rare, CPU-bursty full passes. The table
// takes continuous inserts and a periodic 7-day prune, so the default 0.2 scale
// factor lets dead tuples pile up before a heavy vacuum. Idempotent.
func ApplyDailyParticipationsVacuumTuning(db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("ApplyDailyParticipationsVacuumTuning: get sql.DB: %w", err)
	}
	if _, err := sqlDB.Exec(`
		ALTER TABLE daily_participations SET (
			autovacuum_vacuum_scale_factor  = 0.02,
			autovacuum_vacuum_threshold     = 5000,
			autovacuum_analyze_scale_factor = 0.02
		)`); err != nil {
		return fmt.Errorf("ApplyDailyParticipationsVacuumTuning: alter: %w", err)
	}
	return nil
}

// InitDB opens the PostgreSQL database, configures the connection pool, runs
// AutoMigrate, applies multi-chain schema migrations, rebuilds indexes and
// creates the missing-blocks view.
func InitDB(dsn string) (*gorm.DB, error) {
	dsn = ensureUTCTimeZone(dsn)
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		// Not logger.Default: it logs failed statements with their values.
		Logger: NewGormLogger(),
	})
	if err != nil {
		return nil, fmt.Errorf("DB opening error: %w", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		return nil, err
	}
	// Postgres handles concurrent writers natively (MVCC) — no single-connection
	// workaround needed. Size the pool for the realtime loop, aggregator,
	// Prometheus updater, scheduler and HTTP API running concurrently.
	sqlDB.SetMaxOpenConns(20)
	sqlDB.SetMaxIdleConns(5)
	sqlDB.SetConnMaxLifetime(time.Hour)

	err = db.AutoMigrate(
		&User{}, &AlertContact{}, &WebhookValidator{},
		&WebhookGovDAO{}, &HourReport{},
		&DailyParticipation{}, &DailyParticipationAgrega{}, &AlertLog{}, &AddrMoniker{}, &Govdao{}, &Telegram{}, &TelegramHourReport{}, &TelegramValidatorSub{},
		&AdminConfig{}, &WalletCreateEvent{},
	)
	if err != nil {
		return nil, err
	}

	// Realm usage tables: new tables only, no change to the tables above.
	if err := ApplyRealmUsageSourceMigration(db); err != nil {
		return nil, fmt.Errorf("ApplyRealmUsageSourceMigration: %w", err)
	}
	if err := db.AutoMigrate(realmUsageModels()...); err != nil {
		return nil, fmt.Errorf("AutoMigrate realm usage: %w", err)
	}

	if err := ApplyMultiChainMigrations(db); err != nil {
		return nil, fmt.Errorf("ApplyMultiChainMigrations: %w", err)
	}

	if err := ApplyUsersNullableIdentityMigration(db); err != nil {
		return nil, fmt.Errorf("ApplyUsersNullableIdentityMigration: %w", err)
	}

	if err := ApplyTelegramChainIDMigration(db); err != nil {
		return nil, fmt.Errorf("ApplyTelegramChainIDMigration: %w", err)
	}

	if err := ApplyGovdaoCompositePrimaryKeyMigration(db); err != nil {
		return nil, fmt.Errorf("ApplyGovdaoCompositePrimaryKeyMigration: %w", err)
	}

	if err := CreateOrReplaceIndexes(db); err != nil {
		return nil, fmt.Errorf("CreateOrReplaceIndexes: %w", err)
	}

	if err := CreatePartialIndexes(db); err != nil {
		return nil, fmt.Errorf("CreatePartialIndexes: %w", err)
	}

	if err := CreateAggregaIndexes(db); err != nil {
		return nil, fmt.Errorf("CreateAggregaIndexes: %w", err)
	}

	if err := ApplyDailyParticipationsVacuumTuning(db); err != nil {
		return nil, fmt.Errorf("ApplyDailyParticipationsVacuumTuning: %w", err)
	}

	if err := CreateMissingBlocksView(db); err != nil {
		return nil, fmt.Errorf("CreateMissingBlocksView: %w", err)
	}

	if err := SeedAdminConfig(db); err != nil {
		return nil, fmt.Errorf("SeedAdminConfig: %w", err)
	}

	if err := PopulateFirstActiveBlocks(db); err != nil {
		return nil, fmt.Errorf("PopulateFirstActiveBlocks: %w", err)
	}

	if err := CleanupSpuriousParticipations(db); err != nil {
		return nil, fmt.Errorf("CleanupSpuriousParticipations: %w", err)
	}

	return db, nil
}

// SeedAdminConfig inserts default values for all admin_config keys if they do not exist yet.
// Idempotent: uses FirstOrCreate so existing values are never overwritten.
func SeedAdminConfig(db *gorm.DB) error {
	defaults := map[string]string{
		"warning_threshold":                   "5",
		"critical_threshold":                  "30",
		"alert_critical_resend_hours":         "24",
		"alert_warning_resend_hours":          "6",
		"dead_validator_silence_days":         "7",
		"stagnation_first_alert_seconds":      "20",
		"stagnation_repeat_minutes":           "30",
		"rpc_error_cooldown_minutes":          "10",
		"rpc_health_check_seconds":            "60",
		"rpc_max_lag_blocks":                  "10",
		"new_validator_scan_minutes":          "5",
		"alert_check_interval_seconds":        "30",
		"raw_retention_days":                  "7",
		"aggregator_period_minutes":           "60",
		"gap_reconciliation_interval_seconds": "3600",
		"gap_reconciliation_lookback_days":    "7",
		"latency_alert_enabled":               "true",
		"latency_alert_check_minutes":         "5",
		"latency_alert_window_minutes":        "60",
		"latency_alert_min_lag_ms":            "50",
		"latency_alert_peer_factor":           "3",
		"latency_alert_min_samples":           "300",
		"latency_alert_resend_hours":          "24",
		"bft_alert_enabled":                   "true",
		"bft_alert_check_minutes":             "5",
		"bft_alert_window_blocks":             "100",
		"bft_alert_warning_losses":            "1",
		"bft_alert_warning_margin_pct":        "10",
		"bft_alert_critical_margin_pct":       "3",
		"halt_reminder_minutes":               "60",
		"halt_final_reminder_minutes":         "5",
	}
	for key, value := range defaults {
		row := AdminConfig{Key: key, Value: value}
		if err := db.Where(AdminConfig{Key: key}).FirstOrCreate(&row).Error; err != nil {
			return fmt.Errorf("SeedAdminConfig: seed %q: %w", key, err)
		}
	}
	return nil
}

// PopulateFirstActiveBlocks sets first_active_block for validators where it is still
// -1 or NULL (NULL is a legacy artifact of a past version of this function's COALESCE
// falling through with no fallback; kept in the WHERE clause so any pre-existing NULL
// rows self-heal on the next startup instead of staying stuck forever).
// Queries daily_participation_agregas first (historical data), then daily_participations
// as a fallback for recent validators within the 7-day retention window.
// Idempotent: only updates rows where first_active_block is -1 or NULL.
func PopulateFirstActiveBlocks(db *gorm.DB) error {
	var pending int64
	if err := db.Model(&AddrMoniker{}).Where("first_active_block = -1 OR first_active_block IS NULL").Count(&pending).Error; err != nil {
		return fmt.Errorf("PopulateFirstActiveBlocks: count: %w", err)
	}
	if pending == 0 {
		return nil
	}

	start := time.Now()
	result := db.Exec(`
		UPDATE addr_monikers
		SET first_active_block = COALESCE(
			(SELECT first_block_height
			 FROM daily_participation_agregas
			 WHERE addr = addr_monikers.addr
			   AND chain_id = addr_monikers.chain_id
			   AND participated_count > 0
			 ORDER BY block_date ASC
			 LIMIT 1),
			(SELECT MIN(block_height)
			 FROM daily_participations
			 WHERE addr = addr_monikers.addr
			   AND chain_id = addr_monikers.chain_id
			   AND participated = true),
			-- Neither table has a true-participation row for this validator
			-- (it may never have signed a single block). Fall back to the
			-- earliest height we have ANY record of it at, as the best proxy
			-- for "block it joined the valset". Without this fallback the
			-- COALESCE chain evaluates to NULL, which silently defeats every
			-- other query keyed on the -1/>0 sentinel (CleanupSpuriousParticipations,
			-- UpsertFirstActiveBlock, this WHERE clause itself on the next run)
			-- and, once scanned back into Go's int64 first_active_block field,
			-- reads as 0 — which RecordActivationOrSkip treats as "always
			-- active", the opposite of -1's "unknown, skip" meaning.
			--
			-- daily_participation_agregas.first_block_height is set for every
			-- aggregated day regardless of participated_count (see
			-- aggregateDayQuery), so it still has evidence for a validator
			-- whose entire raw daily_participations history has already aged
			-- past RawRetentionDays and been pruned — the agregas row survives
			-- that prune. MIN() across both tables (not just daily_participations
			-- alone) is needed to cover a validator with some days already
			-- aggregated/pruned and some still raw.
			(SELECT MIN(h) FROM (
				SELECT MIN(first_block_height) AS h
				FROM daily_participation_agregas
				WHERE addr = addr_monikers.addr AND chain_id = addr_monikers.chain_id
				UNION ALL
				SELECT MIN(block_height) AS h
				FROM daily_participations
				WHERE addr = addr_monikers.addr AND chain_id = addr_monikers.chain_id
			) any_observed),
			-1
		)
		WHERE first_active_block = -1 OR first_active_block IS NULL
	`)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected > 0 {
		log.Printf("[db] populated first_active_block for %d validators in %s", result.RowsAffected, time.Since(start).Round(time.Millisecond))
	}
	return nil
}

// CleanupSpuriousParticipations deletes participated=false rows that predate each
// validator's first_active_block from both daily_participations and daily_participation_agregas.
// Idempotent: safe to run on every startup (no-op once all spurious rows are removed).
func CleanupSpuriousParticipations(db *gorm.DB) error {
	start := time.Now()

	raw := db.Exec(`
		DELETE FROM daily_participations
		WHERE participated = false
		  AND EXISTS (
			  SELECT 1 FROM addr_monikers am
			  WHERE am.addr = daily_participations.addr
				AND am.chain_id = daily_participations.chain_id
				AND am.first_active_block > 0
				AND daily_participations.block_height < am.first_active_block
		  )
	`)
	if raw.Error != nil {
		return raw.Error
	}
	if raw.RowsAffected > 0 {
		log.Printf("[db] deleted %d spurious participated=false rows from daily_participations in %s",
			raw.RowsAffected, time.Since(start).Round(time.Millisecond))
	}

	agrega := db.Exec(`
		DELETE FROM daily_participation_agregas
		WHERE EXISTS (
			SELECT 1 FROM addr_monikers am
			WHERE am.addr = daily_participation_agregas.addr
			  AND am.chain_id = daily_participation_agregas.chain_id
			  AND am.first_active_block > 0
			  AND daily_participation_agregas.last_block_height < am.first_active_block
		)
	`)
	if agrega.Error != nil {
		return agrega.Error
	}
	if agrega.RowsAffected > 0 {
		log.Printf("[db] deleted %d spurious rows from daily_participation_agregas in %s",
			agrega.RowsAffected, time.Since(start).Round(time.Millisecond))
	}
	return nil
}

// CleanupTrailingGhostParticipations deletes participated=false rows written
// after a validator's real last participation, for any address that has
// history on this chain but is not part of the currently live valset
// (currentAddrs). Idempotent: safe to call on every chain startup and after
// every detected departure — WatchNewValidators does both (once at chain
// startup, then again on any cycle where classifyValsetChanges reports a
// ValidatorLeft/ValidatorAddressChanged event), so trailing ghost rows from
// a mid-uptime departure get cleaned within one refresh cycle instead of
// surviving until the next process restart. Unlike first_active_block, this
// value has no per-block hot-path reader — once MonikerMap is a true
// snapshot (see ReplaceMonikerMap), it alone stops future ghost writes, so
// "last true participation" is computed live via a correlated subquery
// instead of being persisted.
//
// currentAddrs empty is treated as "valset unknown" (e.g. the initial
// /validators fetch failed) and is a deliberate no-op: an empty exclusion
// list would otherwise make every address vacuously match "departed" via
// addr <> ALL(empty array), which is always true.
//
// The "last true" lookup (lastTrueCTE) is materialized once into a temp
// table shared by both DELETEs (rather than inlined twice), and both run in
// the same transaction on a context-aware connection so the whole operation
// is a single unit of work that respects caller cancellation (ctx) instead
// of running unconditionally to completion in the background.
//
// Deviation from the original plan: this deliberately bypasses gorm's
// db.Exec for the two DELETEs and drops to the underlying *sql.DB instead.
// gorm's Statement.AddVar expands any Go slice/array argument into a
// scalar (or an IN-list-style) substitution before the query ever reaches
// the driver, which defeats pgx/v5's native []string -> text[] array
// encoding: a one-element []string{"g1bonded"} arrived at Postgres as the
// bare text literal 'g1bonded' instead of the array literal '{g1bonded}',
// and ALL($1) then failed with "malformed array literal". Going through
// db.DB().ExecContext directly hands the []string to pgx/v5's own
// extended-protocol parameter encoding, which does bind it as a native
// Postgres array, exactly as the native-binding rationale for this
// approach intends. Shared with ZeroDepartedVotingPower via nativeSQLDB
// (db.go) so this workaround is implemented in exactly one place.
func CleanupTrailingGhostParticipations(ctx context.Context, db *gorm.DB, chainID string, currentAddrs []string) error {
	if len(currentAddrs) == 0 {
		return nil
	}

	sqlDB, err := nativeSQLDB(db, fmt.Sprintf("CleanupTrailingGhostParticipations(%s)", chainID))
	if err != nil {
		return err
	}

	start := time.Now()

	tx, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("CleanupTrailingGhostParticipations(%s): begin tx: %w", chainID, err)
	}
	defer func() { _ = tx.Rollback() }() // no-op once Commit succeeds

	// The daily_participation_agregas branch uses last_block_height (the
	// day's last RECORDED block, true or false — see AggregateChain) as a
	// proxy for "last true participation" whenever participated_count > 0,
	// which over-estimates last_true for a day that mixes true rows with a
	// trailing ghost tail. In practice this window is now closed for future
	// departures: WatchNewValidators calls this function within one refresh
	// cycle of detecting a departure (see doc comment above), so the ghost
	// rows are gone from daily_participations before AggregateChain (which
	// only rolls up days < CURRENT_DATE) ever aggregates that day. The
	// residual case is historical data already aggregated before this
	// cleanup existed, where the raw ghost rows may already be gone too
	// (pruned by retention) — there the agrega proxy is the only signal
	// left, so it's kept as a best-effort fallback rather than dropped.
	if _, err := tx.ExecContext(ctx, `
		CREATE TEMP TABLE last_true_block ON COMMIT DROP AS
		SELECT addr, MAX(block_height) AS last_true
		FROM (
			SELECT addr, block_height FROM daily_participations
			WHERE chain_id = $1 AND participated = true AND addr <> ALL($2)
			UNION ALL
			SELECT addr, last_block_height AS block_height FROM daily_participation_agregas
			WHERE chain_id = $1 AND participated_count > 0 AND addr <> ALL($2)
		) combined
		GROUP BY addr
	`, chainID, currentAddrs); err != nil {
		return fmt.Errorf("CleanupTrailingGhostParticipations(%s): materialize last_true_block: %w", chainID, err)
	}

	raw, err := tx.ExecContext(ctx, `
		DELETE FROM daily_participations dp
		USING last_true_block
		WHERE dp.chain_id = $1
		  AND dp.addr = last_true_block.addr
		  AND dp.participated = false
		  AND dp.block_height > last_true_block.last_true
	`, chainID)
	if err != nil {
		return fmt.Errorf("CleanupTrailingGhostParticipations(%s): daily_participations: %w", chainID, err)
	}
	if affected, err := raw.RowsAffected(); err == nil && affected > 0 {
		log.Printf("[db][%s] deleted %d trailing ghost rows from daily_participations in %s",
			chainID, affected, time.Since(start).Round(time.Millisecond))
	}

	agrega, err := tx.ExecContext(ctx, `
		DELETE FROM daily_participation_agregas dpa
		USING last_true_block
		WHERE dpa.chain_id = $1
		  AND dpa.addr = last_true_block.addr
		  AND dpa.first_block_height > last_true_block.last_true
	`, chainID)
	if err != nil {
		return fmt.Errorf("CleanupTrailingGhostParticipations(%s): daily_participation_agregas: %w", chainID, err)
	}
	if affected, err := agrega.RowsAffected(); err == nil && affected > 0 {
		log.Printf("[db][%s] deleted %d trailing ghost rows from daily_participation_agregas in %s",
			chainID, affected, time.Since(start).Round(time.Millisecond))
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("CleanupTrailingGhostParticipations(%s): commit: %w", chainID, err)
	}
	return nil
}
