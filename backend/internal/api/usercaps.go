package api

import (
	"errors"
	"fmt"
	"net/http"

	"gorm.io/gorm"

	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
)

// Caps per wallet address on the user routes, with user_identity gno_address
// only: there an account costs a wallet, which anyone can create, so the rows
// one address can make are bounded. Clerk mode keeps today's behaviour.
const (
	// maxWebhooksPerAddress counts GovDAO and validator webhooks together.
	maxWebhooksPerAddress      = 50
	maxAlertContactsPerAddress = 100
)

// userCap is one per-address cap: what it counts, its limit and how to count.
type userCap struct {
	what  string
	limit int64
	count func(*gorm.DB, string) (int64, error)
}

var (
	webhookCap      = userCap{"webhooks", maxWebhooksPerAddress, database.CountUserWebhooks}
	alertContactCap = userCap{"alert contacts", maxAlertContactsPerAddress, database.CountUserAlertContacts}
)

// userCapLockClass is the first key of the per-address cap advisory lock.
const userCapLockClass int32 = 0x67_63_61_70 // "gcap"

// errCapReached is returned by insertWithinCap when the address is at its cap.
var errCapReached = errors.New("cap reached")

// capReached answers 409 and returns true when userID already owns c.limit
// rows. Outside user_identity gno_address it never refuses. It is a fast
// early check (e.g. before a sample message is sent); insertWithinCap is the
// one that holds under concurrent requests.
func capReached(w http.ResponseWriter, db *gorm.DB, userID string, c userCap) bool {
	if !walletIdentityMode.Load() {
		return false
	}
	n, err := c.count(db, userID)
	if err != nil {
		http.Error(w, "Database error: "+err.Error(), http.StatusInternalServerError)
		return true
	}
	if n >= c.limit {
		writeCapReached(w, c)
		return true
	}
	return false
}

// insertWithinCap runs insert. With user_identity gno_address it first takes
// a transaction-scoped lock for userID, counts again and returns
// errCapReached at the cap, so concurrent creates of one address cannot pass
// it together. Outside that mode it is insert(db), as before.
func insertWithinCap(db *gorm.DB, userID string, c userCap, insert func(*gorm.DB) error) error {
	if !walletIdentityMode.Load() {
		return insert(db)
	}
	return db.Transaction(func(tx *gorm.DB) error {
		// Two-key form: its own lock space, apart from the single-key
		// advisory locks used elsewhere (realm usage).
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(?, hashtext(?))`, userCapLockClass, userID).Error; err != nil {
			return fmt.Errorf("lock user cap: %w", err)
		}
		n, err := c.count(tx, userID)
		if err != nil {
			return err
		}
		if n >= c.limit {
			return errCapReached
		}
		return insert(tx)
	})
}

// writeCapReached answers 409 for cap c.
func writeCapReached(w http.ResponseWriter, c userCap) {
	http.Error(w, fmt.Sprintf("Limit reached: at most %d %s per address", c.limit, c.what), http.StatusConflict)
}
