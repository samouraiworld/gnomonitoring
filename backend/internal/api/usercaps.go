package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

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

// Global quota of the user routes with user_identity gno_address. The
// per-address caps do not stop one person with many free wallets (Sybil), so
// all wallet addresses together may create at most maxWalletCreatesPerWindow
// rows (webhooks of both kinds and alert contacts) per walletCreateWindow.
// Every validator webhook is an outbound alert target, so this also bounds
// how fast outbound alert work can grow.
const (
	maxWalletCreatesPerWindow = 200
	walletCreateWindow        = time.Hour
	// globalQuotaRetryAfter is the Retry-After hint sent with the 429; the
	// exact time a slot frees up is not computed.
	globalQuotaRetryAfter = 10 * time.Minute
	// globalQuotaLockClass and globalQuotaLockKey name the advisory lock
	// that serialises the global count and the insert.
	globalQuotaLockClass int32 = 0x67_71_74_61 // "gqta"
	globalQuotaLockKey   int32 = 0
)

// errCapReached is returned by insertWithinCap when the address is at its cap.
var errCapReached = errors.New("cap reached")

// errGlobalQuotaReached is returned by insertWithinCap when all wallet
// addresses together reached maxWalletCreatesPerWindow.
var errGlobalQuotaReached = errors.New("global quota reached")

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
		// The driver error may name tables or values: log it, never send it.
		log.Printf("[usercaps] counting %s: %v", c.what, err)
		http.Error(w, "Database error", http.StatusInternalServerError)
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
// it together. It then takes the global quota lock and returns
// errGlobalQuotaReached when all addresses together created
// maxWalletCreatesPerWindow rows in the last walletCreateWindow. Locks are
// always taken in this order (address, then global), so they cannot
// deadlock. Outside that mode it is insert(db), as before.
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
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(?, ?)`, globalQuotaLockClass, globalQuotaLockKey).Error; err != nil {
			return fmt.Errorf("lock global quota: %w", err)
		}
		recent, err := database.CountRowsCreatedSince(tx, time.Now().Add(-walletCreateWindow))
		if err != nil {
			return err
		}
		if recent >= maxWalletCreatesPerWindow {
			return errGlobalQuotaReached
		}
		return insert(tx)
	})
}

// writeInsertWithinCapError answers the refusals of insertWithinCap (409 at
// the address cap, 429 at the global quota) and returns true; for any other
// error, or none, it writes nothing and returns false.
func writeInsertWithinCapError(w http.ResponseWriter, err error, c userCap) bool {
	switch {
	case errors.Is(err, errCapReached):
		writeCapReached(w, c)
		return true
	case errors.Is(err, errGlobalQuotaReached):
		w.Header().Set("Access-Control-Expose-Headers", "Retry-After")
		w.Header().Set("Retry-After", strconv.Itoa(int(globalQuotaRetryAfter.Seconds())))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "global_quota_reached"})
		return true
	}
	return false
}

// writeCapReached answers 409 for cap c.
func writeCapReached(w http.ResponseWriter, c userCap) {
	http.Error(w, fmt.Sprintf("Limit reached: at most %d %s per address", c.limit, c.what), http.StatusConflict)
}
