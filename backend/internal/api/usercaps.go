package api

import (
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

// userCapReached answers 409 and returns true when userID already owns limit
// rows as counted by count. Outside user_identity gno_address it never
// refuses. A few concurrent creates may pass the cap together; the
// per-address rate limit bounds that.
func userCapReached(w http.ResponseWriter, db *gorm.DB, userID, what string, limit int64,
	count func(*gorm.DB, string) (int64, error)) bool {
	if !walletIdentityMode.Load() {
		return false
	}
	n, err := count(db, userID)
	if err != nil {
		http.Error(w, "Database error: "+err.Error(), http.StatusInternalServerError)
		return true
	}
	if n >= limit {
		http.Error(w, fmt.Sprintf("Limit reached: at most %d %s per address", limit, what), http.StatusConflict)
		return true
	}
	return false
}

// webhookCapReached is userCapReached for GovDAO and validator webhooks.
func webhookCapReached(w http.ResponseWriter, db *gorm.DB, userID string) bool {
	return userCapReached(w, db, userID, "webhooks", maxWebhooksPerAddress, database.CountUserWebhooks)
}

// alertContactCapReached is userCapReached for alert contacts.
func alertContactCapReached(w http.ResponseWriter, db *gorm.DB, userID string) bool {
	return userCapReached(w, db, userID, "alert contacts", maxAlertContactsPerAddress, database.CountUserAlertContacts)
}
