package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// nativeSQLDB returns the underlying *sql.DB for db, for statements that need
// pgx v5's native placeholder binding instead of gorm's own db.Exec — e.g. a
// Go []string bound as a real Postgres array via `<> ALL($N)`. gorm's
// Statement.AddVar expands slice/array arguments into a scalar or IN-list
// substitution before the query reaches the driver, which silently breaks
// ALL($N) binding: a one-element []string{"g1bonded"} arrives as the bare
// text literal 'g1bonded' instead of the array literal '{g1bonded}', and
// Postgres then errors "malformed array literal" (the bug that motivated
// this escape hatch in the first place). Shared by ZeroDepartedVotingPower
// and CleanupTrailingGhostParticipations so the workaround lives in exactly
// one place.
func nativeSQLDB(db *gorm.DB, opName string) (*sql.DB, error) {
	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("%s: get sql.DB: %w", opName, err)
	}
	return sqlDB, nil
}

// ===================================State GovDao=====================================
// InsertGovdao stores a newly discovered proposal. statusSynced reports
// whether status was actually read from the chain; see Govdao.StatusSynced.
func InsertGovdao(db *gorm.DB, id int, chainID, url, title, tx, status string, statusSynced bool) error {
	govdao := Govdao{
		Id:           id,
		ChainID:      chainID,
		Url:          url,
		Title:        title,
		Tx:           tx,
		Status:       status,
		StatusSynced: statusSynced,
	}
	return db.Clauses(clause.OnConflict{DoNothing: true}).Create(&govdao).Error

}

func GetLastGovDaoInfo(db *gorm.DB) (Govdao, error) {
	var govdao Govdao

	err := db.
		Order("id DESC").
		Limit(1).
		Find(&govdao).Error

	return govdao, err
}

// GetLastGovDaoInfoByChain returns the most recent govdao proposal for a specific chain.
func GetLastGovDaoInfoByChain(db *gorm.DB, chainID string) (*Govdao, error) {
	var result Govdao
	query := `
		SELECT id, url, title, tx, status, chain_id
		FROM govdaos
		WHERE chain_id = ?
		ORDER BY id DESC
		LIMIT 1
	`
	err := db.Raw(query, chainID).Scan(&result).Error
	if err != nil {
		return nil, fmt.Errorf("GetLastGovDaoInfoByChain: %w", err)
	}
	return &result, nil
}

// // ==================================== GovDao ======================================

// InsertWebhook inserts a new GovDAO webhook. The optional chainID parameter
// scopes the webhook to a specific chain; pass nil (or omit) for chain-agnostic webhooks.
func InsertWebhook(userID, url, description, type_ string, args ...interface{}) error {
	webhook := WebhookGovDAO{
		UserID:      userID,
		URL:         url,
		Description: description,
		Type:        type_,
	}

	// args may be: (chainID *string, db *gorm.DB)  or  (db *gorm.DB)
	var db *gorm.DB
	for _, a := range args {
		switch v := a.(type) {
		case *string:
			webhook.ChainID = v
		case *gorm.DB:
			db = v
		}
	}
	if db == nil {
		return fmt.Errorf("InsertWebhook: db argument is required")
	}

	return db.Create(&webhook).Error
}

func LoadWebhooks(db *gorm.DB) ([]WebhookGovDAO, error) {
	var webhooks []WebhookGovDAO
	err := db.Find(&webhooks).Error
	return webhooks, err
}
func UpdateLastCheckedID(url string, newID int, db *gorm.DB) error {
	return db.Model(&WebhookGovDAO{}).
		Where("url = ?", url).
		Update("last_checked_id", newID).
		Error
}

// ListWebhooks returns GovDAO webhooks for a user. An optional chainID argument
// filters results to webhooks scoped to that chain or with no chain set (NULL).
func ListWebhooks(db *gorm.DB, userID string, chainID ...string) ([]WebhookGovDAO, error) {
	var list []WebhookGovDAO
	q := db.
		Select("id, description, user_id, url, type, last_checked_id, chain_id, "+deliveryStateColumns).
		Where("user_id = ?", userID)

	if len(chainID) > 0 && chainID[0] != "" {
		q = q.Where("chain_id = ? OR chain_id IS NULL", chainID[0])
	}

	err := q.Order("id ASC").Find(&list).Error
	if err != nil {
		return nil, err
	}
	return list, nil
}

func DeleteWebhook(id int, userID string, db *gorm.DB) error {
	err := db.
		Where("id = ? AND user_id = ?", id, userID).
		Delete(&WebhookGovDAO{}).
		Error

	return err
}

// // ==========================webhooks_validator ===============================================

func InsertMonitoringWebhook(userID, url, description, typ, chainID string, db *gorm.DB) error {
	wh := WebhookValidator{
		UserID:      userID,
		URL:         url,
		Description: description,
		Type:        typ,
	}
	if chainID != "" {
		wh.ChainID = &chainID
	}

	// The user usually has an hour_reports row already. Insert it only when
	// missing: a failed INSERT would abort the transaction the caller may run
	// this in (insertWithinCap), and the webhook insert with it.
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&HourReport{UserID: userID}).Error; err != nil {
		log.Printf("⚠️ createHourReport: %v", err)
	}

	return db.Create(&wh).Error
}

// DeleteMonitoringWebhook removes a validator webhook and, in the same
// transaction, any AlertContact rows that reference it — otherwise they'd
// linger with an id_webhook that matches nothing, permanently unable to
// fire a mention (see SendAllValidatorAlerts' id_webhook match in fonction.go).
func DeleteMonitoringWebhook(id int, userID string, db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		// NoWebhookLinked never identifies a real webhook, and matching it
		// against id_webhook would sweep up every contact the user
		// deliberately left unlinked, not just the ones tied to this webhook.
		if id != NoWebhookLinked {
			if err := tx.
				Where("id_webhook = ? AND user_id = ?", id, userID).
				Delete(&AlertContact{}).Error; err != nil {
				return err
			}
		}
		return tx.
			Where("id = ? AND user_id = ?", id, userID).
			Delete(&WebhookValidator{}).Error
	})
}

func ListMonitoringWebhooks(db *gorm.DB, userID string, chainID ...string) ([]WebhookValidator, error) {
	var result []WebhookValidator
	q := db.Select("id, description, user_id, url, type, chain_id, "+deliveryStateColumns).
		Where("user_id = ?", userID)
	if len(chainID) > 0 && chainID[0] != "" {
		q = q.Where("chain_id = ? OR chain_id IS NULL", chainID[0])
	}
	err := q.Order("id ASC").Find(&result).Error
	return result, err
}

// =============================== gnovalidator y Govdao ======================================

// deliveryStateColumns are the WebhookDeliveryState columns the list routes
// return to the owner.
const deliveryStateColumns = "consecutive_failures, last_failure_at, last_status, disabled_at"

// UpdateMonitoringWebhook updates the fields of a GovDAO or validator webhook row.
// chainID is optional (nil means do not update the chain_id column). tablename must
// be either "webhook_gov_daos" or "webhook_validators". Every update also
// re-enables the webhook and resets its failure count: editing a webhook is how
// its owner brings back one the fan-outs disabled (see WebhookDeliveryState).
func UpdateMonitoringWebhook(db *gorm.DB, id int, userID, description, newURL, newType string, chainID *string, tablename string) error {
	updates := map[string]interface{}{
		"url":                  newURL,
		"description":          description,
		"type":                 newType,
		"consecutive_failures": 0,
		"disabled_at":          nil,
	}
	if chainID != nil {
		updates["chain_id"] = chainID
	}

	switch tablename {
	case "webhook_gov_daos":
		return db.Model(&WebhookGovDAO{}).
			Where("id = ? AND user_id = ?", id, userID).
			Updates(updates).Error
	case "webhook_validators":
		return db.Model(&WebhookValidator{}).
			Where("id = ? AND user_id = ?", id, userID).
			Updates(updates).Error
	default:
		return fmt.Errorf("unknown table: %q", tablename)
	}
}

func GetWebhookByID(db *gorm.DB, userID, table string) (*WebhookValidator, error) {
	var wh WebhookValidator
	var query string
	switch table {
	case "webhook_gov_daos":
		query = "SELECT user_id, description, url, type FROM webhook_gov_daos WHERE user_id = ?"
	case "webhook_validators":
		query = "SELECT user_id, description, url, type FROM webhook_validators WHERE user_id = ?"
	default:
		return nil, fmt.Errorf("unknown table: %q", table)
	}
	err := db.Raw(query, userID).Scan(&wh).Error
	if err != nil {
		return nil, err
	}
	return &wh, nil
}

// GetUserWebhookChains returns the distinct chain IDs configured in webhook_validators
// for the given user. Returns nil (not an error) if the user has no webhooks.
func GetUserWebhookChains(db *gorm.DB, userID string) ([]string, error) {
	var chains []string
	err := db.Model(&WebhookValidator{}).
		Distinct("chain_id").
		Where("user_id = ? AND chain_id IS NOT NULL AND chain_id != ''", userID).
		Pluck("chain_id", &chains).Error
	return chains, err
}

// ============================== USERS ===================================================

func InsertUser(userID, email, name string, db *gorm.DB) error {
	return insertUser(db, User{UserID: userID, Email: &email, Name: &name})
}

// InsertWalletUser creates the users row of a wallet user (user_identity
// gno_address): keyed by the gno address, with no email and no name.
func InsertWalletUser(userID string, db *gorm.DB) error {
	return insertUser(db, User{UserID: userID})
}

// insertUser creates the users row and, in the same transaction, the user's
// hour_reports row unless one exists already: creating a validator webhook
// before POST /users makes that row first (InsertMonitoringWebhook).
func insertUser(db *gorm.DB, u User) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&u).Error; err != nil {
			return err
		}
		return createHourReport(tx, u.UserID)
	})
}

// CountUserWebhooks returns how many GovDAO and validator webhooks userID owns.
func CountUserWebhooks(db *gorm.DB, userID string) (int64, error) {
	var total int64
	for _, model := range []any{&WebhookGovDAO{}, &WebhookValidator{}} {
		var n int64
		if err := db.Model(model).Where("user_id = ?", userID).Count(&n).Error; err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// walletAddressPattern matches a canonical gno address (bech32, prefix g,
// 20-byte payload: 38 data and checksum characters), the only user id of
// user_identity gno_address. Clerk ids (user_...) and Keycloak subjects
// (UUIDs) never match it.
const walletAddressPattern = `^g1[qpzry9x8gf2tvdw0s3jn54khce6mua7l]{38}$`

// CountWalletWebhooks returns how many GovDAO and validator webhooks wallet
// addresses own, all together.
func CountWalletWebhooks(db *gorm.DB) (int64, error) {
	var total int64
	for _, model := range []any{&WebhookGovDAO{}, &WebhookValidator{}} {
		var n int64
		if err := db.Model(model).Where("user_id ~ ?", walletAddressPattern).Count(&n).Error; err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// PruneWalletCreateEvents deletes at most batch wallet create events older
// than window, by PostgreSQL time, and returns how many it deleted. Rows
// another transaction holds are skipped (FOR UPDATE SKIP LOCKED), so several
// instances can prune at once without waiting on each other.
func PruneWalletCreateEvents(db *gorm.DB, window time.Duration, batch int) (int64, error) {
	res := db.Exec(`DELETE FROM wallet_create_events WHERE id IN (
		SELECT id FROM wallet_create_events
		WHERE created_at < now() - make_interval(secs => ?)
		LIMIT ? FOR UPDATE SKIP LOCKED)`, window.Seconds(), batch)
	return res.RowsAffected, res.Error
}

// CountWalletCreateEvents returns how many wallet create events happened in
// the last window, by PostgreSQL time (the statement's, see
// InsertWalletCreateEvent): all addresses together, and userID alone.
func CountWalletCreateEvents(db *gorm.DB, window time.Duration, userID string) (total, user int64, err error) {
	row := struct {
		Total int64
		User  int64
	}{}
	err = db.Model(&WalletCreateEvent{}).
		Select("COUNT(*) AS total, COUNT(*) FILTER (WHERE user_id = ?) AS \"user\"", userID).
		Where("created_at >= statement_timestamp() - make_interval(secs => ?)", window.Seconds()).
		Scan(&row).Error
	return row.Total, row.User, err
}

// IsEstablishedUser reports whether userID owns an alert contact or an
// enabled webhook created more than minAge ago, by PostgreSQL time. The age
// is the row's, not the users row's: POST /users is free of any quota, and
// webhooks and contacts can exist without a users row. A webhook disabled
// after repeated failures does not count: a made-up URL ends that way.
func IsEstablishedUser(db *gorm.DB, userID string, minAge time.Duration) (bool, error) {
	var ok bool
	err := db.Raw(`WITH c AS (SELECT statement_timestamp() - make_interval(secs => @age) AS cutoff)
		SELECT EXISTS (SELECT 1 FROM webhook_validators, c
				WHERE user_id = @user AND disabled_at IS NULL AND created_at < c.cutoff)
			OR EXISTS (SELECT 1 FROM webhook_gov_daos, c
				WHERE user_id = @user AND disabled_at IS NULL AND created_at < c.cutoff)
			OR EXISTS (SELECT 1 FROM alert_contacts, c
				WHERE user_id = @user AND created_at < c.cutoff)`,
		sql.Named("user", userID), sql.Named("age", minAge.Seconds())).Scan(&ok).Error
	return ok, err
}

// InsertWalletCreateEvent records that userID created a row now, by
// PostgreSQL time: every instance then uses the same clock for the quota
// window. statement_timestamp(), not now() (the transaction start): the
// create transaction waits for its locks first, and events taken in lock
// order then get times in that order.
func InsertWalletCreateEvent(db *gorm.DB, userID string) error {
	return db.Exec(`INSERT INTO wallet_create_events (user_id, created_at) VALUES (?, statement_timestamp())`, userID).Error
}

// CountUserAlertContacts returns how many alert contacts userID owns.
func CountUserAlertContacts(db *gorm.DB, userID string) (int64, error) {
	var n int64
	err := db.Model(&AlertContact{}).Where("user_id = ?", userID).Count(&n).Error
	return n, err
}
func DeleteUser(userID string, db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		tables := []any{
			&WebhookGovDAO{}, &WebhookValidator{},
			&AlertContact{}, &HourReport{},
			&User{},
		}
		for _, model := range tables {
			if err := tx.Where("user_id = ?", userID).Delete(model).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
func UpdateUser(db *gorm.DB, name, email, userID string) error {
	return db.
		Model(&User{}).
		Where("user_id = ?", userID).
		Updates(map[string]interface{}{
			"nameuser": name,
			"email":    email,
		}).Error
}

// ClearUserProfile sets the email and name of userID to NULL: a wallet user
// keeps none (rows re-keyed at the cutover may still carry the Clerk-era ones).
func ClearUserProfile(db *gorm.DB, userID string) error {
	return db.Model(&User{}).
		Where("user_id = ?", userID).
		Updates(map[string]interface{}{"nameuser": nil, "email": nil}).Error
}

func GetUserById(db *gorm.DB, userID string) (*User, error) {
	var usr User
	err := db.
		Select("user_id, nameuser, email").
		Where("user_id = ?", userID).
		First(&usr).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &usr, nil
}

// ============================== Report Hour =============================================
func UpdateHeureReport(db *gorm.DB, h, m int, t, userID string) error {
	// Validate timezone
	if _, err := time.LoadLocation(t); err != nil {
		log.Printf("Invalid timezone '%s', defaulting to UTC", t)
		t = "UTC"
	}
	return db.
		Model(&HourReport{}).
		Where("user_id = ?", userID).
		Updates(map[string]interface{}{
			"daily_report_hour":   h,
			"daily_report_minute": m,
			"timezone":            t,
		}).Error
}
func GetHourReport(db *gorm.DB, userID string) (*HourReport, error) {
	var hr HourReport
	err := db.Model(&HourReport{}).
		Where("user_id = ?", userID).
		First(&hr).Error
	if err != nil {
		return nil, err
	}
	return &hr, nil
}
// createHourReport creates userID's hour_reports row with the default
// schedule, or leaves the existing row untouched.
func createHourReport(db *gorm.DB, userID string) error {
	return db.Clauses(clause.OnConflict{DoNothing: true}).Create(&HourReport{UserID: userID}).Error
}

// ============================== Alert_contact =============================================

// NoWebhookLinked is the AlertContact.IDwebhook value meaning "not attached to
// any webhook" — what the API stores when a caller omits id_webhook. Webhook
// IDs are autoIncrement and therefore always >= 1, so this can never collide
// with a real webhook.
const NoWebhookLinked = 0

func InsertAlertContact(db *gorm.DB, userID, moniker, namecontact, mentionTag string, idwebhook int) error {
	contact := AlertContact{
		UserID:      userID,
		Moniker:     moniker,
		NameContact: namecontact,
		MentionTag:  mentionTag,
		IDwebhook:   idwebhook,
	}
	return db.Create(&contact).Error
}

// GetAlertContact returns the caller's contact with this id, or (nil, nil)
// when no such row exists for that user.
func GetAlertContact(db *gorm.DB, id int, userID string) (*AlertContact, error) {
	var contact AlertContact
	err := db.
		Where("id = ? AND user_id = ?", id, userID).
		First(&contact).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &contact, nil
}

func ListAlertContacts(db *gorm.DB, userID string) ([]AlertContact, error) {
	var contacts []AlertContact
	err := db.
		Where("user_id = ?", userID).
		Order("id ASC").
		Find(&contacts).Error
	return contacts, err
}

// ErrAlertContactNotFound is returned by UpdateAlertContact when no row
// matches the given id + user_id — either the contact doesn't exist or it
// belongs to a different user.
var ErrAlertContactNotFound = errors.New("alert contact not found")

func UpdateAlertContact(db *gorm.DB, id int, userID, moniker, namecontact, mentionTag string, idwebhook int) error {
	res := db.
		Model(&AlertContact{}).
		Where("id = ? AND user_id = ?", id, userID).
		Updates(map[string]interface{}{
			"moniker":     moniker,
			"namecontact": namecontact,
			"mention_tag": mentionTag,
			"id_webhook":  idwebhook,
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrAlertContactNotFound
	}
	return nil
}
func DeleteAlertContact(db *gorm.DB, id int, userID string) error {
	return db.Where("id = ? AND user_id = ?", id, userID).Delete(&AlertContact{}).Error
}

// UpsertFirstActiveBlock sets first_active_block for a validator if it is
// still unset (-1 or NULL — NULL can occur from historical rows written
// before first_active_block tracking existed, or a past migration bug), or
// lowers it if block is earlier than what's persisted — mirroring
// SetFirstActiveBlockIfEarlier's in-memory guarantee that the stored value
// is always the minimal true-participation height seen so far, even when
// concurrent backfill workers discover it out of height order.
func UpsertFirstActiveBlock(db *gorm.DB, chainID, addr string, block int64) error {
	return db.Exec(`
		UPDATE addr_monikers SET first_active_block = ?
		WHERE chain_id = ? AND addr = ? AND (first_active_block = -1 OR first_active_block IS NULL OR first_active_block > ?)
	`, block, chainID, addr, block).Error
}

// UpsertAddrMoniker inserts or updates the moniker for a given validator address.
func UpsertAddrMoniker(db *gorm.DB, chainID, addr, moniker string) error {
	return db.Exec(`
		INSERT INTO addr_monikers (chain_id, addr, moniker)
		VALUES (?, ?, ?)
		ON CONFLICT(chain_id, addr) DO UPDATE SET moniker = excluded.moniker
	`, chainID, addr, moniker).Error
}

// UpsertAddrMonikerVP writes the latest voting power for a validator, inserting
// a row (with empty moniker) if none exists yet. Scoped to chain_id.
func UpsertAddrMonikerVP(db *gorm.DB, chainID, addr string, votingPower int64) error {
	return db.Exec(`
		INSERT INTO addr_monikers (chain_id, addr, moniker, voting_power)
		VALUES (?, ?, '', ?)
		ON CONFLICT(chain_id, addr) DO UPDATE SET voting_power = excluded.voting_power
	`, chainID, addr, votingPower).Error
}

// AddrVP pairs a validator address with its voting power for batch upserts.
type AddrVP struct {
	Addr        string
	VotingPower int64
}

// UpsertAddrMonikerVPBatch writes voting power for many validators in chunked
// multi-row upserts, inserting a row (empty moniker) when none exists. Same
// per-row semantics as UpsertAddrMonikerVP. Scoped to chain_id.
//
// joinHeight is the block height of the /validators snapshot rows came from.
// It is written to first_active_block on a fresh INSERT, recording "the
// block at which we first observed this address in the valset" — for an
// address that later turns out to never sign a single block, this is what
// lets RecordActivationOrSkip count its missed blocks from the real join
// point instead of skipping them forever as "activation still unknown". A
// validator that does go on to sign keeps this as an upper bound:
// UpsertFirstActiveBlock still lowers it if a true participation is found
// at an earlier height (e.g. the join snapshot slightly lagged the
// validator's actual first signature). Pass -1 if the snapshot height is
// unknown, to fall back to the addr_monikers default.
//
// The ON CONFLICT branch also heals a row still stuck at -1/NULL — e.g. one
// created before this join-height tracking existed, by any other insert
// path, or one this same guard left unset because the snapshot's own
// joinHeight was unknown — by applying the current joinHeight to it too. A
// row that already has a real value never gets overwritten. Without this,
// an address whose row already existed pre-fix, and that has never once
// signed (so RecordActivationOrSkip has never written a participation row
// for it either, leaving PopulateFirstActiveBlocks nothing to recover from),
// would stay stuck at -1 forever — never healed by a fresh INSERT because
// there is none.
func UpsertAddrMonikerVPBatch(db *gorm.DB, chainID string, rows []AddrVP, joinHeight int64) error {
	if len(rows) == 0 {
		return nil
	}
	const perRowBinds = 4 // chain_id, addr, voting_power, first_active_block (moniker is a literal '')
	const maxBinds = 990
	maxRows := maxBinds / perRowBinds
	for i := 0; i < len(rows); i += maxRows {
		j := i + maxRows
		if j > len(rows) {
			j = len(rows)
		}
		chunk := rows[i:j]
		q := `INSERT INTO addr_monikers (chain_id, addr, moniker, voting_power, first_active_block) VALUES `
		args := make([]any, 0, len(chunk)*perRowBinds)
		for k, r := range chunk {
			if k > 0 {
				q += ","
			}
			q += "(?, ?, '', ?, ?)"
			args = append(args, chainID, r.Addr, r.VotingPower, joinHeight)
		}
		q += ` ON CONFLICT(chain_id, addr) DO UPDATE SET
			voting_power = excluded.voting_power,
			first_active_block = CASE
				WHEN addr_monikers.first_active_block = -1 OR addr_monikers.first_active_block IS NULL
				THEN excluded.first_active_block
				ELSE addr_monikers.first_active_block
			END`
		if err := db.Exec(q, args...).Error; err != nil {
			return fmt.Errorf("UpsertAddrMonikerVPBatch(%s): %w", chainID, err)
		}
	}
	return nil
}

// ZeroDepartedVotingPower zeroes voting_power for every addr_monikers row of
// chainID whose address is absent from currentAddrs (the live /validators
// snapshot). This is what makes voting_power > 0 a reliable "currently in the
// valset" signal for the validator report roster filter — without it, a
// validator's last known VP would otherwise stay frozen at a stale nonzero
// value forever after it leaves, since UpsertAddrMonikerVPBatch only ever
// upserts currently-bonded addresses and never touches anyone else.
//
// currentAddrs is bounded by the live valset size (never grows with chain
// history), and the query is scoped by chain_id (the leading column of
// uniq_chain_addr) — this runs once per ~5-minute InitMonikerMap cycle
// against the small addr_monikers table, not a scan proportional to
// daily_participations/alert_logs history.
//
// A deliberately empty currentAddrs is a no-op (never zero out everyone —
// guards against a transient empty /validators response wiping all VP data).
// Uses nativeSQLDB so currentAddrs binds as a real Postgres array for
// <> ALL($2) — see that function's doc comment for why.
func ZeroDepartedVotingPower(ctx context.Context, db *gorm.DB, chainID string, currentAddrs []string) error {
	if len(currentAddrs) == 0 {
		return nil
	}
	sqlDB, err := nativeSQLDB(db, fmt.Sprintf("ZeroDepartedVotingPower(%s)", chainID))
	if err != nil {
		return err
	}
	if _, err := sqlDB.ExecContext(ctx, `
		UPDATE addr_monikers
		SET voting_power = 0
		WHERE chain_id = $1 AND addr <> ALL($2) AND voting_power <> 0
	`, chainID, currentAddrs); err != nil {
		return fmt.Errorf("ZeroDepartedVotingPower(%s): %w", chainID, err)
	}
	return nil
}

// GetMonikerByAddr returns the moniker for a given validator address.
// Returns an empty string (no error) if the address is not found.
func GetMonikerByAddr(db *gorm.DB, chainID, addr string) (string, error) {
	var result struct{ Moniker string }
	err := db.Table("addr_monikers").
		Select("moniker").
		Where("chain_id = ? AND addr = ?", chainID, addr).
		First(&result).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	return result.Moniker, err
}

// ==================================== Purge ==========================================
func PruneOldParticipationData(db *gorm.DB, keepDays int) error {
	cutoff := time.Now().AddDate(0, 0, -keepDays).Format("2006-01-02")
	res := db.
		Where("date < ?", cutoff).
		Delete(&DailyParticipation{})

	if res.Error != nil {
		return res.Error
	}

	log.Printf("🧹 Pruned %d old rows (before %s)", res.RowsAffected, cutoff)
	return nil
}

// ==================================== Missing Blocks View (for alert system) ==========================================
// CreateMissingBlocksView creates or recreates the daily_missing_series view, which identifies consecutive
// missed blocks per validator per chain. This view is used by the alert system (WatchValidatorAlerts)
// to detect and report block miss streaks.
func CreateMissingBlocksView(db *gorm.DB) error {
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("CreateMissingBlocksView: get sql.DB: %w", err)
	}

	// Drop existing view if it exists
	if _, err := sqlDB.Exec(`DROP VIEW IF EXISTS daily_missing_series`); err != nil {
		return fmt.Errorf("CreateMissingBlocksView: drop view: %w", err)
	}

	// Create the view with multi-chain support
	createViewSQL := `
		CREATE VIEW daily_missing_series AS
		WITH ranked AS (
			SELECT
				dp.chain_id,
				dp.addr,
				COALESCE(am.moniker, dp.addr) AS moniker,
				dp.date,
				dp.block_height,
				dp.participated,
				CASE
					WHEN dp.participated = false AND LAG(dp.participated) OVER
						(PARTITION BY dp.chain_id, dp.addr, dp.date::date ORDER BY dp.block_height) = true
					THEN 1
					WHEN dp.participated = false AND LAG(dp.participated) OVER
						(PARTITION BY dp.chain_id, dp.addr, dp.date::date ORDER BY dp.block_height) IS NULL
					THEN 1
					ELSE 0
				END AS new_seq
			FROM daily_participations dp
			LEFT JOIN addr_monikers am ON am.chain_id = dp.chain_id AND am.addr = dp.addr
			WHERE dp.date >= NOW() - INTERVAL '24 hours'
		),
		grouped AS (
			SELECT *,
				SUM(new_seq) OVER (PARTITION BY chain_id, addr, date::date ORDER BY block_height) AS seq_id
			FROM ranked
		)
		SELECT
			chain_id,
			addr,
			moniker,
			date::date AS date,
			date::time AS time_block,
			MIN(block_height) OVER (PARTITION BY chain_id, addr, date::date, seq_id) AS start_height,
			block_height AS end_height,
			SUM(1) OVER (
				PARTITION BY chain_id, addr, date::date, seq_id
				ORDER BY block_height
				ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW
			) AS missed
		FROM grouped
		WHERE participated = false
		ORDER BY chain_id, addr, date, seq_id, block_height;
	`

	if _, err := sqlDB.Exec(createViewSQL); err != nil {
		return fmt.Errorf("CreateMissingBlocksView: create view: %w", err)
	}

	log.Printf("✅ daily_missing_series view created/updated")
	return nil
}
