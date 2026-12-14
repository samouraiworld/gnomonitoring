package database

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

// Realm usage tables (spec "realm usage", section 6). Every table is led by
// chain_id and keyed by a composite primary key. The daily tables also carry
// a (chain_id, pkg_path, day) index for the history of one realm.
//
// Raw tables (realm_msgs, realm_storage_events, realm_usage_blocks) keep
// realm_usage_retention_raw_days of data; the hourly aggregator rolls them
// up into the daily tables and prunes them (see RollupRealmUsage and
// PruneRealmUsage).

// Source values of the raw rows (realm_msgs, realm_storage_events): where
// the transaction results of the height came from.
const (
	// RealmUsageSourceNode is the node's /block_results. Rows written before
	// the source column existed have it.
	RealmUsageSourceNode = "node"
	// RealmUsageSourceIndexer is the chain's tx-indexer (GraphQL), asked
	// when /block_results failed for the height.
	RealmUsageSourceIndexer = "indexer"
)

// Block status values of realm_usage_blocks.
const (
	// RealmUsageBlockPending marks a height with transactions whose records
	// are not stored yet (for example block_results could not be fetched).
	RealmUsageBlockPending = "pending"
	// RealmUsageBlockDone marks a height whose records are stored.
	RealmUsageBlockDone = "done"
)

// RealmMsg is one transaction message. Messages with no realm (bank sends,
// unknown message types) are kept with an empty PkgPath; the rollup skips
// them.
type RealmMsg struct {
	ChainID   string    `gorm:"column:chain_id;primaryKey;index:idx_realm_msgs_chain_time,priority:1"`
	Height    int64     `gorm:"column:height;primaryKey;autoIncrement:false"`
	TxIndex   int       `gorm:"column:tx_index;primaryKey;autoIncrement:false"`
	MsgIndex  int       `gorm:"column:msg_index;primaryKey;autoIncrement:false"`
	BlockTime time.Time `gorm:"column:block_time;not null;index:idx_realm_msgs_chain_time,priority:2"`
	// MsgType is a realmusage.MsgKind: call, run, add_package, enable_package,
	// reject_package, send or unknown.
	MsgType string `gorm:"column:msg_type;not null"`
	// PkgPath is the attribution target: the called realm, "run" for
	// MsgRun, or the package path of a package message.
	PkgPath string `gorm:"column:pkg_path;not null"`
	Func    string `gorm:"column:func;not null"`
	Caller  string `gorm:"column:caller;not null"`
	// Success is the transaction's result: a failed transaction fails all
	// its messages.
	Success bool `gorm:"column:success;not null"`
	// GasUsedShare is this message's share of the transaction's gas used;
	// GasEstimated is true when the transaction has several messages and
	// the share comes from an even split (decision D6).
	GasUsedShare int64 `gorm:"column:gas_used_share;not null"`
	GasEstimated bool  `gorm:"column:gas_estimated;not null"`
	// FeeUgnot is this message's share of the gas fee, 0 when the fee is
	// not paid in ugnot.
	FeeUgnot int64 `gorm:"column:fee_ugnot;not null"`
	// ErrorKind is the transaction's error type, empty on success.
	ErrorKind string `gorm:"column:error_kind;not null"`
	// Source is RealmUsageSourceNode or RealmUsageSourceIndexer.
	Source string `gorm:"column:source;type:text;not null;default:'node'"`
}

func (RealmMsg) TableName() string { return "realm_msgs" }

// RealmStorageEvent is the storage change of one package in one
// transaction, summed over that transaction's Storage events (the decoder
// sums them per pkg_path, so the key carries pkg_path, not an event index).
type RealmStorageEvent struct {
	ChainID   string    `gorm:"column:chain_id;primaryKey;index:idx_realm_storage_events_chain_time,priority:1"`
	Height    int64     `gorm:"column:height;primaryKey;autoIncrement:false"`
	TxIndex   int       `gorm:"column:tx_index;primaryKey;autoIncrement:false"`
	PkgPath   string    `gorm:"column:pkg_path;primaryKey"`
	BlockTime time.Time `gorm:"column:block_time;not null;index:idx_realm_storage_events_chain_time,priority:2"`
	// BytesDelta is the storage growth in bytes (negative when freed).
	BytesDelta int64 `gorm:"column:bytes_delta;not null"`
	// DepositDeltaUgnot is the storage deposit locked (fee_delta minus
	// fee_refund), negative when released.
	DepositDeltaUgnot int64 `gorm:"column:deposit_delta_ugnot;not null"`
	// Indirect is true when the transaction holds a MsgRun or when PkgPath
	// is not the realm of any of its messages.
	Indirect bool `gorm:"column:indirect;not null"`
	// Source is RealmUsageSourceNode or RealmUsageSourceIndexer.
	Source string `gorm:"column:source;type:text;not null;default:'node'"`
}

func (RealmStorageEvent) TableName() string { return "realm_storage_events" }

// RealmUsageBlock records a height with transactions and whether its
// records are stored.
type RealmUsageBlock struct {
	ChainID   string    `gorm:"column:chain_id;primaryKey;index:idx_realm_usage_blocks_chain_time,priority:1"`
	Height    int64     `gorm:"column:height;primaryKey;autoIncrement:false"`
	BlockTime time.Time `gorm:"column:block_time;not null;index:idx_realm_usage_blocks_chain_time,priority:2"`
	Status    string    `gorm:"column:status;not null"`
	// Txs holds the raw transactions of a pending height (JSON array of
	// base64 strings), so a retry needs no block call. NULL once done, or
	// when the block was too large to keep.
	Txs []byte `gorm:"column:txs"`
}

func (RealmUsageBlock) TableName() string { return "realm_usage_blocks" }

// RealmUsageDaily sums one UTC day of usage for one realm. Calls count
// MsgCall and MsgRun messages (the pseudo-realm "run" only has runs); gas
// and fees count every message attributed to the realm, package messages
// included.
type RealmUsageDaily struct {
	ChainID         string    `gorm:"column:chain_id;primaryKey;index:idx_realm_usage_daily_chain_pkg_day,priority:1"`
	Day             time.Time `gorm:"column:day;primaryKey;type:date;index:idx_realm_usage_daily_chain_pkg_day,priority:3"`
	PkgPath         string    `gorm:"column:pkg_path;primaryKey;index:idx_realm_usage_daily_chain_pkg_day,priority:2"`
	Calls           int64     `gorm:"column:calls;not null"`
	CallsFailed     int64     `gorm:"column:calls_failed;not null"`
	DistinctCallers int64     `gorm:"column:distinct_callers;not null"`
	GasUsed         int64     `gorm:"column:gas_used;not null"`
	// GasEstimated is the part of GasUsed that comes from even splits of
	// multi-message transactions.
	GasEstimated      int64 `gorm:"column:gas_estimated;not null"`
	FeesUgnot         int64 `gorm:"column:fees_ugnot;not null"`
	StorageBytesDelta int64 `gorm:"column:storage_bytes_delta;not null"`
	DepositDeltaUgnot int64 `gorm:"column:deposit_delta_ugnot;not null"`
	IndirectWrites    int64 `gorm:"column:indirect_writes;not null"`
}

func (RealmUsageDaily) TableName() string { return "realm_usage_daily" }

// RealmCallerDaily counts one caller's calls and runs to one realm in one
// UTC day. Caller addresses are admin-only (decision D3).
type RealmCallerDaily struct {
	ChainID string    `gorm:"column:chain_id;primaryKey;index:idx_realm_callers_daily_chain_pkg_day,priority:1"`
	Day     time.Time `gorm:"column:day;primaryKey;type:date;index:idx_realm_callers_daily_chain_pkg_day,priority:3"`
	PkgPath string    `gorm:"column:pkg_path;primaryKey;index:idx_realm_callers_daily_chain_pkg_day,priority:2"`
	Caller  string    `gorm:"column:caller;primaryKey"`
	Calls   int64     `gorm:"column:calls;not null"`
}

func (RealmCallerDaily) TableName() string { return "realm_callers_daily" }

// RealmFuncDaily counts the calls to one realm function in one UTC day.
type RealmFuncDaily struct {
	ChainID  string    `gorm:"column:chain_id;primaryKey;index:idx_realm_func_daily_chain_pkg_day,priority:1"`
	Day      time.Time `gorm:"column:day;primaryKey;type:date;index:idx_realm_func_daily_chain_pkg_day,priority:3"`
	PkgPath  string    `gorm:"column:pkg_path;primaryKey;index:idx_realm_func_daily_chain_pkg_day,priority:2"`
	Func     string    `gorm:"column:func;primaryKey"`
	Calls    int64     `gorm:"column:calls;not null"`
	Failures int64     `gorm:"column:failures;not null"`
}

func (RealmFuncDaily) TableName() string { return "realm_func_daily" }

// RealmPackage describes one package seen in a successful MsgAddPackage,
// MsgEnablePackage or MsgRejectPackage. Never pruned.
type RealmPackage struct {
	ChainID string `gorm:"column:chain_id;primaryKey"`
	PkgPath string `gorm:"column:pkg_path;primaryKey"`
	// Kind is the path segment after the domain: "r" for a realm, "p" for a
	// pure package.
	Kind            string `gorm:"column:kind;not null"`
	Creator         string `gorm:"column:creator;not null;default:''"`
	SubmittedHeight *int64 `gorm:"column:submitted_height"`
	EnabledHeight   *int64 `gorm:"column:enabled_height"`
	RejectedHeight  *int64 `gorm:"column:rejected_height"`
	FileCount       int    `gorm:"column:file_count;not null;default:0"`
	SourceBytes     int64  `gorm:"column:source_bytes;not null;default:0"`
}

func (RealmPackage) TableName() string { return "realm_packages" }

// RealmUsageDay is the state of one UTC day of realm usage for one chain:
// whether its daily rows must be rebuilt, and whether they cover every block
// of the day. A row exists for every day with a block with transactions, and
// for every day marked partial.
type RealmUsageDay struct {
	ChainID string    `gorm:"column:chain_id;primaryKey"`
	Day     time.Time `gorm:"column:day;primaryKey;type:date"`
	// NeedsRollup is the queue of days to recompute: set when a block of the
	// day is stored or marked pending, cleared by the rollup of the day.
	NeedsRollup bool `gorm:"column:needs_rollup;not null;default:false"`
	// Generation counts the changes that queued the day. A rollup clears
	// NeedsRollup only if no change came during its rebuild, so a rollup
	// that fails or stops midway leaves the day queued.
	Generation int64 `gorm:"column:generation;not null;default:0"`
	// Partial is set when some block of the day was never counted: realm
	// usage was off for part of the day, a pending height was pruned before
	// it could be fetched, a block came too late for its day, or a block was
	// older than the raw window. It is never cleared.
	Partial bool `gorm:"column:partial;not null;default:false"`
	// Sealed is set when the raw rows of the day are pruned: the day is
	// never rebuilt again, even if the raw retention is raised later.
	Sealed bool `gorm:"column:sealed;not null;default:false"`
	// PendingHeights counts the heights of the day still pending at the last
	// rollup.
	PendingHeights int64 `gorm:"column:pending_heights;not null;default:0"`
	// Complete is true when the daily rows count every block of the day: set
	// by the rollup (not partial, no pending height), cleared by any change
	// to the day.
	Complete   bool       `gorm:"column:complete;not null;default:false"`
	RolledUpAt *time.Time `gorm:"column:rolled_up_at"`
}

func (RealmUsageDay) TableName() string { return "realm_usage_days" }

// RealmUsageChain records when realm usage was enabled for a chain (decision
// D2: counting starts at the enable height, no history import).
type RealmUsageChain struct {
	ChainID string `gorm:"column:chain_id;primaryKey"`
	// FirstEnabledAt is when realm usage was first enabled: no day before it
	// is covered.
	FirstEnabledAt time.Time `gorm:"column:first_enabled_at;not null"`
	// EnabledHeight is the first height counted since the last enable.
	EnabledHeight int64     `gorm:"column:enabled_height;not null"`
	EnabledAt     time.Time `gorm:"column:enabled_at;not null"`
	// DisabledHeight (the first height not counted) and DisabledAt are set
	// while realm usage is off.
	DisabledHeight *int64     `gorm:"column:disabled_height"`
	DisabledAt     *time.Time `gorm:"column:disabled_at"`
}

func (RealmUsageChain) TableName() string { return "realm_usage_chains" }

// ApplyRealmUsageSourceMigration adds the source column to the raw realm
// usage tables of a database created before it. Existing rows all came from
// block_results, so the column defaults to RealmUsageSourceNode. Postgres
// adds a column with a constant default without rewriting the table. A
// database without the tables (new, or before realm usage) is left to
// AutoMigrate, which creates them with the column. Idempotent. Schema only:
// it reads and writes no row, so no chain_id scoping applies.
func ApplyRealmUsageSourceMigration(db *gorm.DB) error {
	for _, table := range []string{"realm_msgs", "realm_storage_events"} {
		// Checked first: ALTER TABLE locks the table even when the column
		// is already there.
		var missing bool
		if err := db.Raw(`SELECT to_regclass(current_schema() || '.' || ?) IS NOT NULL
			AND NOT EXISTS (SELECT 1 FROM information_schema.columns
				WHERE table_schema = current_schema() AND table_name = ? AND column_name = 'source')`,
			table, table).Scan(&missing).Error; err != nil {
			return fmt.Errorf("%s: %w", table, err)
		}
		if !missing {
			continue
		}
		// Bounded wait for the table lock: a long query on the table fails
		// the start with an error instead of stalling it and every query
		// queued behind the ALTER.
		if err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec(`SET LOCAL lock_timeout = '10s'`).Error; err != nil {
				return err
			}
			return tx.Exec(`ALTER TABLE ` + table +
				` ADD COLUMN IF NOT EXISTS source TEXT NOT NULL DEFAULT 'node'`).Error
		}); err != nil {
			return fmt.Errorf("%s: %w", table, err)
		}
	}
	return nil
}

// realmUsageModels lists the realm usage tables for AutoMigrate.
func realmUsageModels() []any {
	return []any{
		&RealmMsg{}, &RealmStorageEvent{}, &RealmUsageBlock{},
		&RealmUsageDaily{}, &RealmCallerDaily{}, &RealmFuncDaily{}, &RealmPackage{},
		&RealmUsageDay{}, &RealmUsageChain{},
	}
}
