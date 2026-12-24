package database

import (
	"fmt"

	"gorm.io/gorm"
)

// Tables of the two webhook kinds.
const (
	TableWebhookGovDAO    = "webhook_gov_daos"
	TableWebhookValidator = "webhook_validators"
)

// DeliveryResult is the outcome of one webhook send.
type DeliveryResult struct {
	// OK is a delivered send.
	OK bool
	// Status is the HTTP status of a failed send's answer, nil when there
	// was none; ignored when OK.
	Status *int
	// Permanent is a failure that will not heal by itself (the webhook is
	// gone or refused); ignored when OK.
	Permanent bool
}

// RecordWebhookDelivery stores res, the result of a send to url, on webhook
// id of table (see WebhookDeliveryState) and returns true when this result
// disabled it, threshold being the permanent failures in a row that disable a
// webhook. A row whose URL changed since the send (a PUT) is left alone, so
// a late failure of the old URL never counts against the new one.
// Every time comes from PostgreSQL. A disabled row is not changed, so a send
// already in flight when the row was disabled cannot re-enable it or count
// twice; a success writes only when there is a count to reset, and keeps
// last_failure_at and last_status as a record of the last failure.
func RecordWebhookDelivery(db *gorm.DB, table string, id int, url string, res DeliveryResult, threshold int) (bool, error) {
	if table != TableWebhookGovDAO && table != TableWebhookValidator {
		return false, fmt.Errorf("unknown webhook table: %q", table)
	}
	switch {
	case res.OK:
		return false, db.Exec(`UPDATE `+table+` SET consecutive_failures = 0
			WHERE id = ? AND url = ? AND disabled_at IS NULL AND consecutive_failures <> 0`, id, url).Error
	case res.Permanent:
		var disabled []bool
		err := db.Raw(`UPDATE `+table+` SET
				consecutive_failures = consecutive_failures + 1,
				last_failure_at = now(),
				last_status = ?,
				disabled_at = CASE WHEN consecutive_failures + 1 >= ? THEN now() END
			WHERE id = ? AND url = ? AND disabled_at IS NULL
			RETURNING disabled_at IS NOT NULL`,
			res.Status, threshold, id, url).Scan(&disabled).Error
		return len(disabled) == 1 && disabled[0], err
	default:
		return false, db.Exec(`UPDATE `+table+` SET last_failure_at = now(), last_status = ?
			WHERE id = ? AND url = ? AND disabled_at IS NULL`,
			res.Status, id, url).Error
	}
}
