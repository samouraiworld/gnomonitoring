package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/samouraiworld/gnomonitoring/backend/internal"
	"github.com/samouraiworld/gnomonitoring/backend/internal/clerkauth"
	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/gnovalidator"
	"github.com/samouraiworld/gnomonitoring/backend/internal/keycloakauth"
	"github.com/samouraiworld/gnomonitoring/backend/internal/scheduler"
	"gorm.io/gorm"
)

// allowedWebhookHosts maps a webhook "type" to the exact hostnames the
// server is willing to POST alerts to. This is registration-time defense
// against SSRF: without it, any authenticated user could register an
// internal/loopback URL and have the server fire outbound requests at it on
// every alert. See also the send-time DialContext guard in
// internal/fonction.go, which additionally defends against DNS rebinding.
var allowedWebhookHosts = map[string][]string{
	"discord": {"discord.com", "discordapp.com"},
	"slack":   {"hooks.slack.com"},
}

// requireChainID validates that chainID is present, non-empty, and names a
// currently configured chain. Webhook registration (validator and GovDAO)
// requires chain_id: a webhook_validators/webhook_gov_daos row with no
// chain_id makes chain-scoping ambiguous across dispatch paths — e.g. the
// daily-report webhook dispatch treats a NULL chain_id as "every chain" while
// the plain-text alert path filters strictly by chain_id and never matches a
// NULL row, so the same webhook would silently receive different reports
// depending on which code path fires.
func requireChainID(chainID *string) error {
	if chainID == nil || *chainID == "" {
		return fmt.Errorf("chain_id is required")
	}
	return internal.Config.ValidateChainID(*chainID)
}

func validateWebhookURL(webhookType, rawURL string) error {
	hosts, ok := allowedWebhookHosts[webhookType]
	if !ok {
		return fmt.Errorf("unsupported webhook type: %s", webhookType)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid webhook URL: %w", err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("webhook URL must use https")
	}
	host := strings.ToLower(u.Hostname())
	for _, h := range hosts {
		if host == h {
			return nil
		}
	}
	return fmt.Errorf("webhook URL host %q is not allowed for type %q", host, webhookType)
}

// GetChainIDFromRequest extracts and validates chainID from query parameter
// Returns default chain if not specified
func GetChainIDFromRequest(r *http.Request) (string, error) {
	chainID := r.URL.Query().Get("chain")
	if chainID == "" {
		if internal.Config.DefaultChain != "" {
			chainID = internal.Config.DefaultChain
		} else {
			return "", fmt.Errorf("no chains enabled")
		}
	}
	if err := internal.Config.ValidateChainID(chainID); err != nil {
		return "", err
	}
	return chainID, nil
}

// authUserIDFromContext returns the user id the request is authenticated as.
//
// It checks Keycloak claims before Clerk ones rather than branching on
// Config.AuthProvider, because in Keycloak mode the general routes accept both
// token types (see dualAccept in auth.go) and only the context says which one
// this particular request presented. Keycloak claims resolve through
// EffectiveUserID, which returns the original clerk_user_id for every migrated
// user — so a row written under Clerk is still found after the cutover.
func authUserIDFromContext(r *http.Request) (string, error) {
	// Development mode: allow bypassing auth when explicitly enabled
	if internal.Config.DevMode {
		if uid := r.Header.Get("X-Debug-UserID"); uid != "" {
			return uid, nil
		}
		// If no debug header provided, use a default local user ID
		return "local-dev-user", nil
	}

	// user_identity gno_address: the user id is the address the wallet proof
	// guard proved, and nothing else. A request that reached a handler
	// without passing the guard has no user id.
	if walletIdentityMode.Load() {
		if addr, ok := walletAddressFromContext(r.Context()); ok {
			return addr, nil
		}
		return "", fmt.Errorf("unauthorized: missing wallet proof")
	}

	if kcClaims, ok := keycloakauth.ClaimsFromContext(r.Context()); ok {
		return kcClaims.EffectiveUserID(), nil
	}

	claims, ok := clerkauth.ClaimsFromContext(r.Context())
	if !ok {
		return "", fmt.Errorf("unauthorized: missing session claims")
	}

	return claims.Subject, nil
}

// ========== GOVDAO ==========

func ListWebhooksHandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)
	userID, err := authUserIDFromContext(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Optional chain filter: if ?chain= is provided and valid, filter by it.
	chainID := r.URL.Query().Get("chain")
	if chainID != "" {
		if err := internal.Config.ValidateChainID(chainID); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}

	webhooks, err := database.ListWebhooks(db, userID, chainID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if len(webhooks) == 0 {
		json.NewEncoder(w).Encode(map[string]string{"message": "no webhook found"})
		return
	}

	json.NewEncoder(w).Encode(webhooks)
}

func CreateWebhookHandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)

	var webhook database.WebhookGovDAO
	err := json.NewDecoder(r.Body).Decode(&webhook)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	userID, err := authUserIDFromContext(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	webhook.UserID = userID

	if webhook.UserID == "" || webhook.URL == "" || webhook.Type == "" || webhook.Description == "" {
		http.Error(w, "Missing required fields", http.StatusBadRequest)
		return
	}
	if err := validateWebhookURL(webhook.Type, webhook.URL); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// chain_id is required: see requireChainID's doc comment for why an
	// unscoped webhook is no longer allowed.
	if err := requireChainID(webhook.ChainID); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Check if webhook exist
	var exists bool
	err = db.Model(&database.WebhookGovDAO{}).
		Select("count(*) > 0").
		Where("user_id = ? AND url = ? AND type = ?", webhook.UserID, webhook.URL, webhook.Type).
		Find(&exists).Error

	if err != nil {
		http.Error(w, "Database error: "+err.Error(), http.StatusInternalServerError)
		return
	}

	if exists {
		// webhook exist → return 409
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte("Webhook already exists"))
		return
	}
	if capReached(w, db, webhook.UserID, webhookCap) {
		return
	}

	// Send a sample proposal for the webhook's chain (chain_id is required, see above).
	chainIDForSample := *webhook.ChainID

	govdaolist, err := database.GetLastGovDaoInfoByChain(db, chainIDForSample)
	if err != nil {
		http.Error(w, "error get lastID GovDao: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := internal.SendReportGovdao(chainIDForSample, govdaolist.Id, govdaolist.Title, govdaolist.Url, govdaolist.Tx, webhook.Type, webhook.URL); err != nil {
		log.Printf("❌ SendReportGovdao: %v", err)
	}

	// If not exist insert (with chain_id support).
	err = insertWithinCap(db, webhook.UserID, webhookCap, func(tx *gorm.DB) error {
		return database.InsertWebhook(webhook.UserID, webhook.URL, webhook.Description, webhook.Type, webhook.ChainID, tx)
	})
	if errors.Is(err, errCapReached) {
		writeCapReached(w, webhookCap)
		return
	}
	if err != nil {
		log.Println("Insert error:", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusCreated)
	w.Write([]byte("Webhook created successfully"))
}

func DeleteWebhookHandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)
	idStr := r.URL.Query().Get("id")
	userID, err := authUserIDFromContext(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	id, err := strconv.Atoi(idStr)
	if err != nil {
		http.Error(w, "Invalid id", http.StatusBadRequest)
		return
	}

	err = database.DeleteWebhook(id, userID, db)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func UpdateWebhookHandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	var webhook database.WebhookGovDAO
	EnableCORS(w, r)
	err := json.NewDecoder(r.Body).Decode(&webhook)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	userID, err := authUserIDFromContext(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	webhook.UserID = userID
	if err := validateWebhookURL(webhook.Type, webhook.URL); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// chain_id is required on update too: a client can't clear it back to
	// unscoped. Omitting the field entirely (nil) leaves the existing,
	// already-required chain_id untouched — see UpdateMonitoringWebhook.
	if webhook.ChainID != nil {
		if err := requireChainID(webhook.ChainID); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}

	err = database.UpdateMonitoringWebhook(db, webhook.ID, webhook.UserID, webhook.Description, webhook.URL, webhook.Type, webhook.ChainID, "webhook_gov_daos")
	if err != nil {
		log.Println(err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// ========== VALIDATOR ==========

func ListMonitoringWebhooksHandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)
	userID, err := authUserIDFromContext(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Optional chain filter: if ?chain= is provided and valid, filter by it.
	chainID := r.URL.Query().Get("chain")
	if chainID != "" {
		if err := internal.Config.ValidateChainID(chainID); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	webhooks, err := database.ListMonitoringWebhooks(db, userID, chainID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if len(webhooks) == 0 {
		json.NewEncoder(w).Encode(map[string]string{"message": "no webhook found"})
		return
	}

	json.NewEncoder(w).Encode(webhooks)
}

func CreateMonitoringWebhookHandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)

	var webhook database.WebhookValidator
	err := json.NewDecoder(r.Body).Decode(&webhook)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// here
	userID, err := authUserIDFromContext(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	webhook.UserID = userID

	// ✅ Check Required fileds
	if webhook.UserID == "" || webhook.URL == "" || webhook.Type == "" {
		http.Error(w, "Missing required fields", http.StatusBadRequest)
		return
	}
	if err := validateWebhookURL(webhook.Type, webhook.URL); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// chain_id is required: see requireChainID's doc comment for why an
	// unscoped webhook is no longer allowed.
	if err := requireChainID(webhook.ChainID); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	chainID := *webhook.ChainID

	// ✅ Check if webhook exist
	var exists bool
	err = db.Model(&database.WebhookValidator{}).
		Select("count(*) > 0").
		Where("user_id = ? AND url = ? AND type = ?", webhook.UserID, webhook.URL, webhook.Type).
		Find(&exists).Error

	if err != nil {
		http.Error(w, "Database error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if exists {
		// ✅ Webhook  present → retourne 409
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte("Webhook already exists"))
		return
	}
	// ✅ If not exist insert
	err = insertWithinCap(db, webhook.UserID, webhookCap, func(tx *gorm.DB) error {
		return database.InsertMonitoringWebhook(webhook.UserID, webhook.URL, webhook.Description, webhook.Type, chainID, tx)
	})
	if errors.Is(err, errCapReached) {
		writeCapReached(w, webhookCap)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusCreated)
	w.Write([]byte("Webhook created successfully"))
}

func DeleteMonitoringWebhookHandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)
	idStr := r.URL.Query().Get("id")
	// for get userid with apiclerk
	userID, err := authUserIDFromContext(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	id, err := strconv.Atoi(idStr)
	if err != nil {
		http.Error(w, "Invalid id", http.StatusBadRequest)
		return
	}

	err = database.DeleteMonitoringWebhook(id, userID, db)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func UpdateMonitoringWebhookHandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)
	var webhook database.WebhookValidator
	err := json.NewDecoder(r.Body).Decode(&webhook)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// for get userid with apiclerk
	userID, err := authUserIDFromContext(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	webhook.UserID = userID
	if err := validateWebhookURL(webhook.Type, webhook.URL); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// chain_id is required on update too: a client can't clear it back to
	// unscoped. Omitting the field entirely (nil) leaves the existing,
	// already-required chain_id untouched — see UpdateMonitoringWebhook.
	if webhook.ChainID != nil {
		if err := requireChainID(webhook.ChainID); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}

	err = database.UpdateMonitoringWebhook(db, webhook.ID, webhook.UserID, webhook.Description, webhook.URL, webhook.Type, webhook.ChainID, "webhook_validators")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// =======================USER==========================================func CreateUserhandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
func CreateUserhandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)

	var users struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	err := json.NewDecoder(r.Body).Decode(&users)
	if err != nil {
		http.Error(w, "Invalid JSON body: "+err.Error(), http.StatusBadRequest)
		return
	}
	// for get userid with apiclerk
	userID, err := authUserIDFromContext(r)
	if err != nil {
		http.Error(w, "Missing or invalid user_id", http.StatusBadRequest)
		return
	}

	// check if user exist
	var exists bool
	err = db.Model(&database.User{}).
		Select("count(*) > 0").
		Where("user_id = ?", userID).
		Find(&exists).Error

	if err != nil {
		http.Error(w, "Database error: "+err.Error(), http.StatusInternalServerError)
		return
	}

	if exists {
		http.Error(w, "User already exists", http.StatusConflict) // 409
		return
	}

	// Insertion
	if walletIdentityMode.Load() {
		// Wallet users give gnomonitoring no email and no name: whatever the
		// body holds is ignored.
		err = database.InsertWalletUser(userID, db)
	} else {
		err = database.InsertUser(userID, users.Email, users.Name, db)
	}
	if err != nil {
		http.Error(w, "Insert error: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusCreated) // 201
}

func DeleteUserHandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)
	if r.Method != http.MethodDelete {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// for get userid with apiclerk
	userID, err := authUserIDFromContext(r)
	if err != nil {
		http.Error(w, "Missing or invalid user_id", http.StatusBadRequest)
		return
	}

	err = database.DeleteUser(userID, db)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to delete user: %v", err), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func GetUserHandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	userID, err := authUserIDFromContext(r)
	if err != nil {
		http.Error(w, "Unauthorized: "+err.Error(), http.StatusUnauthorized)
		return
	}

	user, err := database.GetUserById(db, userID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to get user: %v", err), http.StatusInternalServerError)
		return
	}
	if user == nil {
		http.Error(w, "User not found", http.StatusNotFound)
		return
	}

	json.NewEncoder(w).Encode(user)
}
func UpdateUserHandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)

	if r.Method != http.MethodPut {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var user struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	}

	err := json.NewDecoder(r.Body).Decode(&user)
	if err != nil {
		http.Error(w, "Invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	// for get userid with apiclerk
	userID, err := authUserIDFromContext(r)
	if err != nil {
		http.Error(w, "Unauthorized: "+err.Error(), http.StatusUnauthorized)
		return
	}

	if walletIdentityMode.Load() {
		// A wallet user has no email and no name here: whatever the body
		// holds is ignored, and any left from before the cutover is erased.
		if err := database.ClearUserProfile(db, userID); err != nil {
			http.Error(w, "Failed to update user: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	err = database.UpdateUser(db, user.Name, user.Email, userID)
	if err != nil {
		http.Error(w, "Failed to update user: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

// =====================Hour Report ================================
func UpdateReportHourHandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)
	if r.Method != http.MethodPut {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var payload struct {
		Hour     int    `json:"hour"`
		Minute   int    `json:"minute"`
		Timezone string `json:"timezone"`
		UserID   string `json:"user_id"`
	}
	err := json.NewDecoder(r.Body).Decode(&payload)
	if err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}
	// for get userid with apiclerk
	userID, err := authUserIDFromContext(r)
	if err != nil {
		http.Error(w, "Unauthorized: "+err.Error(), http.StatusUnauthorized)
		return
	}

	err = database.UpdateHeureReport(db, payload.Hour, payload.Minute, payload.Timezone, userID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to update report hour: %v", err), http.StatusInternalServerError)
		return
	}
	if err := scheduler.Schedulerinstance.ReloadForUser(userID, db); err != nil {
		log.Printf("❌ ReloadForUser: %v", err)
	}
	w.WriteHeader(http.StatusOK)
}
func GetReportHourHandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// for get userid with apiclerk
	userID, err := authUserIDFromContext(r)
	if err != nil {
		http.Error(w, "Unauthorized: "+err.Error(), http.StatusUnauthorized)
		return
	}
	hr, err := database.GetHourReport(db, userID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to get report hour: %v", err), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(hr)
}

// ======================Alert Contact ================================

func InsertAlertContactHandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var input struct {
		UserID      string `json:"user_id"`
		Moniker     string `json:"moniker"`
		NameContact string `json:"namecontact"`
		MentionTag  string `json:"mention_tag"`
		IDwebhook   int    `json:"id_webhook"`
	}

	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}
	// for get userid with apiclerk
	userID, err := authUserIDFromContext(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	input.UserID = userID
	if input.UserID == "" || input.Moniker == "" || input.NameContact == "" {
		http.Error(w, "Missing required fields", http.StatusBadRequest)
		return
	}

	// F6: mention_tag must be a numeric user ID, &<id> for a role, or empty
	input.MentionTag, err = internal.NormalizeMentionTag(input.MentionTag)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// F7: verify the referenced webhook belongs to the calling user
	if input.IDwebhook != database.NoWebhookLinked {
		var count int64
		if err := db.Model(&database.WebhookValidator{}).
			Where("id = ? AND user_id = ?", input.IDwebhook, userID).
			Count(&count).Error; err != nil {
			http.Error(w, fmt.Sprintf("Failed to verify webhook: %v", err), http.StatusInternalServerError)
			return
		}
		if count == 0 {
			http.Error(w, "Webhook not found", http.StatusBadRequest)
			return
		}
	}

	err = insertWithinCap(db, input.UserID, alertContactCap, func(tx *gorm.DB) error {
		return database.InsertAlertContact(tx, input.UserID, input.Moniker, input.NameContact, input.MentionTag, input.IDwebhook)
	})
	if errors.Is(err, errCapReached) {
		writeCapReached(w, alertContactCap)
		return
	}
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to insert alert contact: %v", err), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]string{"status": "success"})
}

func GetAlertContactsHandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// for get userid with apiclerk
	userID, err := authUserIDFromContext(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	contacts, err := database.ListAlertContacts(db, userID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to list alert contacts: %v", err), http.StatusInternalServerError)
		return
	}

	json.NewEncoder(w).Encode(contacts)
}
func UpdateAlertContactHandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {

	EnableCORS(w, r)
	if r.Method != http.MethodPut {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var data struct {
		ID          int    `json:"id"`
		UserID      string `json:"user_id"`
		Moniker     string `json:"moniker"`
		NameContact string `json:"namecontact"`
		MentionTag  string `json:"mention_tag"`
		IDwebhook   int    `json:"id_webhook"`
	}
	if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
		http.Error(w, "Invalid JSON body", http.StatusBadRequest)
		return
	}
	userID, err := authUserIDFromContext(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if data.Moniker == "" || data.NameContact == "" {
		http.Error(w, "Missing required fields", http.StatusBadRequest)
		return
	}

	// F6: mention_tag must be a numeric user ID, &<id> for a role, or empty
	data.MentionTag, err = internal.NormalizeMentionTag(data.MentionTag)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// F7: verify the referenced webhook belongs to the calling user
	if data.IDwebhook != database.NoWebhookLinked {
		var count int64
		if err := db.Model(&database.WebhookValidator{}).
			Where("id = ? AND user_id = ?", data.IDwebhook, userID).
			Count(&count).Error; err != nil {
			http.Error(w, fmt.Sprintf("Failed to verify webhook: %v", err), http.StatusInternalServerError)
			return
		}
		if count == 0 {
			http.Error(w, "Webhook not found", http.StatusBadRequest)
			return
		}
	}

	existing, err := database.GetAlertContact(db, data.ID, userID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to load alert contact: %v", err), http.StatusInternalServerError)
		return
	}
	if existing == nil {
		http.Error(w, "Alert contact not found", http.StatusNotFound)
		return
	}

	// UpdateAlertContact writes through Updates(map[...]), which persists zero
	// values: an omitted id_webhook would unlink the contact from its webhook
	// and stop it from ever matching an alert again (SendAllValidatorAlerts
	// joins on id_webhook). Refuse rather than silently clear. mention_tag is
	// deliberately left clearable — an empty tag is a legal state that POST
	// also accepts, and blanking it only drops the ping, it doesn't break the
	// match.
	if data.IDwebhook == database.NoWebhookLinked && existing.IDwebhook != database.NoWebhookLinked {
		http.Error(w, "id_webhook is required: refusing to unlink the contact from its webhook", http.StatusBadRequest)
		return
	}

	err = database.UpdateAlertContact(db, data.ID, userID, data.Moniker, data.NameContact, data.MentionTag, data.IDwebhook)
	if errors.Is(err, database.ErrAlertContactNotFound) {
		http.Error(w, "Alert contact not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to update alert contact: %v", err), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte("Alert contact updated"))
}
func DeleteAlertContactHandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)
	if r.Method != http.MethodDelete {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	userID, err := authUserIDFromContext(r)
	if err != nil {
		http.Error(w, "Unauthorized: "+err.Error(), http.StatusUnauthorized)
		return
	}

	idStr := r.URL.Query().Get("id")
	if idStr == "" {
		http.Error(w, "Missing id", http.StatusBadRequest)
		return
	}

	id, err := strconv.Atoi(idStr)
	if err != nil {
		http.Error(w, "Invalid id", http.StatusBadRequest)
		return
	}

	err = database.DeleteAlertContact(db, id, userID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to delete alert contact: %v", err), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	w.Write([]byte("Alert contact deleted"))
}

// ====================== Block Height ============
func Getblockheight(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return

	}
	chainID, err := GetChainIDFromRequest(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	lastStored, err := gnovalidator.GetLastStoredHeight(db, chainID)
	if err != nil {
		log.Printf("❌ Failed to get latest block height: %v", err)
		return
	}
	json.NewEncoder(w).Encode(map[string]int64{"last_stored": lastStored})
}

// ======================last incident ==================================
func Getlastincident(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	period := r.URL.Query().Get("period")
	if period == "" {
		http.Error(w, "Missing period", http.StatusBadRequest)
		return
	}
	chainID, err := GetChainIDFromRequest(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	q, err := parseAlertLogQuery(r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	incident, err := database.GetAlertLogFiltered(db, chainID, period, q)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(incident)
}

// parseAlertLogQuery reads the optional `addr` and `limit` parameters of
// /latest_incidents. Absent parameters keep the endpoint's original behaviour.
// A parameter that is present but empty is rejected rather than treated as
// absent: `addr=` would otherwise answer a request about one validator with
// the chain-wide list. An out-of-range limit is rejected rather than clamped,
// so a client never silently receives fewer rows than it asked for.
func parseAlertLogQuery(v url.Values) (database.AlertLogQuery, error) {
	var q database.AlertLogQuery
	if v.Has("addr") {
		addr := v.Get("addr")
		if !isAlertLogAddr(addr) {
			return q, fmt.Errorf("invalid addr: lowercase letters and digits only, at most 64")
		}
		if isReservedAlertLogAddr(addr) {
			return q, fmt.Errorf("invalid addr: %q is reserved for chain-wide alerts", addr)
		}
		q.Addr = addr
	}
	if v.Has("limit") {
		n, err := strconv.Atoi(v.Get("limit"))
		if err != nil || n < 1 || n > database.MaxAlertLogLimit {
			return q, fmt.Errorf("limit must be an integer between 1 and %d", database.MaxAlertLogLimit)
		}
		q.Limit = n
	}
	return q, nil
}

// isAlertLogAddr accepts lowercase letters and digits only, at most 64. This is
// wider than the bech32 character set and is not an address validator — the
// query is parameterised either way — it only stops input that cannot be an
// address from reaching the database.
func isAlertLogAddr(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// isReservedAlertLogAddr reports the pseudo-addresses `alert_logs` uses for
// chain-wide rows: `all` (chain stagnation), `rpc` (RPC outage/recovery),
// `bft` (BFT margin) and `halt` (GovDAO-voted chain halt notices). The first
// two embed raw client errors and endpoint names, so a per-validator query
// must not be able to page through them; none of them is a validator. Every
// validator-scoped query in db_score.go excludes them for the same reason.
func isReservedAlertLogAddr(s string) bool {
	return s == "all" || s == "rpc" || s == "bft" || s == "halt"
}

// ============================ Participation Rate ========================
func Getarticipation(w http.ResponseWriter, r *http.Request, db *gorm.DB) {

	EnableCORS(w, r)
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	period := r.URL.Query().Get("period")
	if period == "" {
		http.Error(w, "Missing period", http.StatusBadRequest)
		return
	}
	chainID, err := GetChainIDFromRequest(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	aggregatedThrough, err := database.GetAggregatedThrough(db, chainID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to get aggregation watermark: %v", err), http.StatusInternalServerError)
		return
	}
	part, err := database.GetCurrentPeriodParticipationRate(db, chainID, period, aggregatedThrough)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to get participation rate: %v", err), http.StatusInternalServerError)
		return
	}

	json.NewEncoder(w).Encode(part)
}

// =========================== Get uptime metrics =============================
func GetUptime(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return

	}
	chainID, err := GetChainIDFromRequest(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	aggregatedThrough, err := database.GetAggregatedThrough(db, chainID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to get aggregation watermark: %v", err), http.StatusInternalServerError)
		return
	}
	uptime, err := database.UptimeMetricsaddr(db, chainID, aggregatedThrough)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to get Uptime metrics: %v", err), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(uptime)

}

// =========================== Get Operation time metrics =============================
func GetOperationtime(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return

	}
	chainID, err := GetChainIDFromRequest(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	aggregatedThrough, err := database.GetAggregatedThrough(db, chainID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to get aggregation watermark: %v", err), http.StatusInternalServerError)
		return
	}
	uptime, err := database.OperationTimeMetricsaddr(db, chainID, aggregatedThrough)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to get Operation time  metrics: %v", err), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(uptime)

}

// =========================== Get First Seen metrics =============================
func GetFirstSeen(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	chainID, err := GetChainIDFromRequest(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	aggregatedThrough, err := database.GetAggregatedThrough(db, chainID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to get aggregation watermark: %v", err), http.StatusInternalServerError)
		return
	}
	firstSeen, err := database.GetFirstSeen(db, chainID, aggregatedThrough)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to get First Seen metrics: %v", err), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(firstSeen)
}

// ========================= Get tx_contrib
func GetTxContrib(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	period := r.URL.Query().Get("period")
	if period == "" {
		http.Error(w, "Missing period", http.StatusBadRequest)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return

	}
	chainID, err := GetChainIDFromRequest(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	aggregatedThrough, err := database.GetAggregatedThrough(db, chainID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to get aggregation watermark: %v", err), http.StatusInternalServerError)
		return
	}
	txcontrib, err := database.TxContrib(db, chainID, period, aggregatedThrough)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to get TxContrib metrics: %v", err), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(txcontrib)

}

// =========================== Missing Block
// ========================= Get tx_contrib
func GetMissingBlock(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	period := r.URL.Query().Get("period")
	if period == "" {
		http.Error(w, "Missing period", http.StatusBadRequest)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return

	}
	chainID, err := GetChainIDFromRequest(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	aggregatedThrough, err := database.GetAggregatedThrough(db, chainID)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to get aggregation watermark: %v", err), http.StatusInternalServerError)
		return
	}
	txcontrib, err := database.MissingBlock(db, chainID, period, aggregatedThrough)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to get Missing Block metrics: %v", err), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(txcontrib)

}

// =========================Info of  rpc gnoweb use ====================

func GetInfo(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	type ChainInfo struct {
		RPCEndpoints     []string `json:"rpc_endpoints"`
		GraphqlEndpoints []string `json:"graphqls"`
		GnowebEndpoints  []string `json:"gnowebs"`
	}
	type InfoResponse struct {
		EnabledChains  []string             `json:"enabled_chains"`
		DisabledChains []string             `json:"disabled_chains"`
		Chains         map[string]ChainInfo `json:"chains"`
	}
	info := InfoResponse{
		EnabledChains: internal.EnabledChains,
		Chains:        make(map[string]ChainInfo),
	}
	for _, chainID := range internal.EnabledChains {
		cfg, err := internal.Config.GetChainConfig(chainID)
		if err != nil {
			continue
		}
		info.Chains[chainID] = ChainInfo{
			RPCEndpoints:     cfg.RPCEndpoints,
			GraphqlEndpoints: cfg.GraphqlEndpoints,
			GnowebEndpoints:  cfg.GnowebEndpoints,
		}
	}
	// Chains still present in config.yaml but soft-disabled (enabled: false).
	// Lets clients tell "temporarily disabled, still a valid chain_id" apart
	// from "fully removed from config" without exposing their endpoints.
	for chainID, cfg := range internal.Config.Chains {
		if cfg != nil && !cfg.Enabled {
			info.DisabledChains = append(info.DisabledChains, chainID)
		}
	}
	sort.Strings(info.DisabledChains)
	json.NewEncoder(w).Encode(info)
}

// ======================ADDR MONIKER====================================
func GetAddrMonikerHandler(w http.ResponseWriter, r *http.Request, db *gorm.DB) {
	EnableCORS(w, r)
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	addr := r.URL.Query().Get("addr")
	if addr == "" {
		http.Error(w, "Missing addr parameter", http.StatusBadRequest)
		return
	}
	chainID, err := GetChainIDFromRequest(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	moniker, err := database.GetMonikerByAddr(db, chainID, addr)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to get moniker: %v", err), http.StatusInternalServerError)
		return
	}
	if moniker == "" {
		http.Error(w, "Address not found", http.StatusNotFound)
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"addr": addr, "moniker": moniker})
}

// =========================== Chain Health Snapshot ==============================

type chainHealthValidatorJSON struct {
	Address     string `json:"address"`
	VotingPower int64  `json:"voting_power"`
	KeepRunning bool   `json:"keep_running"`
	ServerType  string `json:"server_type"`
}

type chainHealthValsetChangeJSON struct {
	BlockNum int64  `json:"block_num"`
	Address  string `json:"address"`
	NewPower int64  `json:"new_power"`
}

type chainHealthResponse struct {
	RPCReachable      bool                          `json:"rpc_reachable"`
	IsStuck           bool                          `json:"is_stuck"`
	IsDisabled        bool                          `json:"is_disabled"`
	LatestBlockHeight int64                         `json:"latest_block_height"`
	LatestBlockTime   string                        `json:"latest_block_time,omitempty"`
	ConsensusRound    int                           `json:"consensus_round"`
	PeerCount         int                           `json:"peer_count"`
	MempoolTxCount    int                           `json:"mempool_tx_count"`
	MempoolTotalBytes int64                         `json:"mempool_total_bytes"`
	ValidatorSet      []chainHealthValidatorJSON    `json:"validator_set,omitempty"`
	ValsetChanges     []chainHealthValsetChangeJSON `json:"valset_changes,omitempty"`
	PrecommitBitmap   map[string]bool               `json:"precommit_bitmap,omitempty"`
}

func GetChainHealth(w http.ResponseWriter, r *http.Request, db *gorm.DB, chainID string) {
	EnableCORS(w, r)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := internal.Config.ValidateChainID(chainID); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	type snapResult struct {
		snap gnovalidator.ChainHealthSnapshot
	}
	ch := make(chan snapResult, 1)
	go func() {
		ch <- snapResult{snap: gnovalidator.FetchChainHealthSnapshot(db, chainID)}
	}()
	var snap gnovalidator.ChainHealthSnapshot
	select {
	case res := <-ch:
		snap = res.snap
	case <-time.After(20 * time.Second):
		http.Error(w, "health snapshot timed out", http.StatusGatewayTimeout)
		return
	}

	resp := chainHealthResponse{
		RPCReachable:      snap.RPCReachable,
		IsStuck:           snap.IsStuck,
		IsDisabled:        snap.IsDisabled,
		LatestBlockHeight: snap.LatestBlockHeight,
		ConsensusRound:    snap.ConsensusRound,
		PeerCount:         snap.PeerCount,
		MempoolTxCount:    snap.MempoolTxCount,
		MempoolTotalBytes: snap.MempoolTotalBytes,
		PrecommitBitmap:   snap.PrecommitBitmap,
	}
	if !snap.LatestBlockTime.IsZero() {
		resp.LatestBlockTime = snap.LatestBlockTime.UTC().Format(time.RFC3339)
	}
	if len(snap.ValidatorSet) > 0 {
		vs := make([]chainHealthValidatorJSON, 0, len(snap.ValidatorSet))
		for _, vi := range snap.ValidatorSet {
			vs = append(vs, chainHealthValidatorJSON{
				Address:     vi.Address,
				VotingPower: vi.VotingPower,
				KeepRunning: vi.KeepRunning,
				ServerType:  vi.ServerType,
			})
		}
		resp.ValidatorSet = vs
	}
	if len(snap.ValsetChanges) > 0 {
		vc := make([]chainHealthValsetChangeJSON, 0, len(snap.ValsetChanges))
		for _, c := range snap.ValsetChanges {
			vc = append(vc, chainHealthValsetChangeJSON{
				BlockNum: c.BlockNum,
				Address:  c.Address,
				NewPower: c.NewPower,
			})
		}
		resp.ValsetChanges = vc
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// ======================CORS=============================================

// EnableCORS sets the CORS response headers. Access-Control-Allow-Origin is
// sent only when the request's Origin exactly matches an entry of
// allow_origin, or as "*" when allow_origin lists "*" (dev setups). The
// request Origin is never echoed without a match, whatever the number of
// configured origins. Vary: Origin is always set, because the response depends
// on the request Origin. No Access-Control-Allow-Credentials: credentials
// travel only in the Authorization header.
func EnableCORS(w http.ResponseWriter, r ...*http.Request) {
	origin := ""
	if len(r) > 0 && r[0] != nil {
		origin = r[0].Header.Get("Origin")
	}

	h := w.Header()
	if allowed := allowedOrigin(origin); allowed != "" {
		h.Set("Access-Control-Allow-Origin", allowed)
	}
	addVaryOrigin(h)
	h.Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Forwarded-Proto, X-Forwarded-Host")
	h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
}

// allowedOrigin returns the Access-Control-Allow-Origin value for a request
// Origin, or "" when none must be sent.
func allowedOrigin(origin string) string {
	for _, ao := range internal.AllowedOriginsSnapshot() {
		if ao == "*" {
			return "*"
		}
		if origin != "" && ao == origin {
			return origin
		}
	}
	return ""
}

// addVaryOrigin adds "Origin" to the Vary header once: EnableCORS can run
// more than once for one request (corsThenAuth, then the handler itself).
func addVaryOrigin(h http.Header) {
	for _, v := range h.Values("Vary") {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "Origin") {
				return
			}
		}
	}
	h.Add("Vary", "Origin")
}

// corsThenAuth runs EnableCORS and short-circuits OPTIONS preflight with
// 200 OK before the auth middleware runs. This is required because
// the Clerk middleware returns 403 for preflight requests
// (browsers never send Authorization on OPTIONS), which would otherwise
// prevent EnableCORS from running and break CORS for the real request.
func corsThenAuth(next http.Handler, protect func(http.Handler) http.Handler) http.Handler {
	authed := protect(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		EnableCORS(w, r)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		authed.ServeHTTP(w, r)
	})
}

// ======================== Start API =====================================
func StartWebhookAPI(db *gorm.DB) {
	auth, err := buildAuthSetup(context.Background())
	if err != nil {
		log.Fatalf("auth setup: %v", err)
	}

	mux := http.NewServeMux()

	// ====================== Admin routes ===================================
	registerAdminRoutes(mux, db, auth)

	// ====================== User routes ====================================
	registerUserRoutes(mux, db, auth)

	// ====================== Dashboard =================
	// Unauthenticated routes, rate-limited per client IP: several of them run
	// heavy aggregates on the Postgres instance the alerting loop shares.
	// Authenticated and admin routes above are deliberately not limited.
	limiter := newIPRateLimiter(internal.Config.RateLimitPerSecond, internal.Config.RateLimitBurst, internal.Config.TrustedProxyHeader)
	limiter.startCleanup(rateLimitCleanupInterval)
	log.Printf("Public API rate limit: %.2f req/s, burst %d per IP (trusted proxy header: %q)",
		float64(limiter.limit), limiter.burst, limiter.trustedHeader)
	public := func(pattern string, handler http.HandlerFunc) {
		mux.Handle(pattern, limiter.middleware(handler))
	}

	public("/block_height", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {

		case http.MethodGet:
			Getblockheight(w, r, db)
		case http.MethodOptions:
			EnableCORS(w, r)
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)

		}

	})
	public("/latest_incidents", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {

		case http.MethodGet:
			Getlastincident(w, r, db)
		case http.MethodOptions:
			EnableCORS(w, r)
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)

		}

	})
	public("/Participation", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {

		case http.MethodGet:
			Getarticipation(w, r, db)
		case http.MethodOptions:
			EnableCORS(w, r)
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)

		}

	})
	public("/uptime", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {

		case http.MethodGet:
			GetUptime(w, r, db)
		case http.MethodOptions:
			EnableCORS(w, r)
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)

		}

	})
	public("/operation_time", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {

		case http.MethodGet:
			GetOperationtime(w, r, db)
		case http.MethodOptions:
			EnableCORS(w, r)
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)

		}

	})

	public("/first_seen", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {

		case http.MethodGet:
			GetFirstSeen(w, r, db)
		case http.MethodOptions:
			EnableCORS(w, r)
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)

		}

	})

	public("/tx_contrib", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {

		case http.MethodGet:
			GetTxContrib(w, r, db)
		case http.MethodOptions:
			EnableCORS(w, r)
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)

		}

	})
	public("/missing_block", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {

		case http.MethodGet:
			GetMissingBlock(w, r, db)
		case http.MethodOptions:
			EnableCORS(w, r)
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)

		}

	})

	public("/api/reports/consensus", newConsensusReportHandler(db).ServeHTTP)

	public("/api/reports/validators", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			GetValidatorReportHandler(w, r, db)
		case http.MethodOptions:
			EnableCORS(w, r)
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	})

	public("/info", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {

		case http.MethodGet:
			GetInfo(w, r, db)
		case http.MethodOptions:
			EnableCORS(w, r)
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)

		}

	})
	public("/addr_moniker", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			GetAddrMonikerHandler(w, r, db)
		case http.MethodOptions:
			EnableCORS(w, r)
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	})

	// Realm usage, counts only: /api/realms/top, /realm, /packages, /summary.
	registerRealmUsageRoutes(public, db)

	// /api/chain/<chainID>/health
	public("/api/chain/", func(w http.ResponseWriter, r *http.Request) {
		// Expected path: /api/chain/<chainID>/health
		// Strip the prefix "/api/chain/" to get "<chainID>/health"
		rest := strings.TrimPrefix(r.URL.Path, "/api/chain/")
		parts := strings.SplitN(rest, "/", 2)
		if len(parts) != 2 || parts[1] != "health" {
			http.NotFound(w, r)
			return
		}
		chainID := parts[0]
		if chainID == "" {
			http.Error(w, "Missing chain ID", http.StatusBadRequest)
			return
		}
		GetChainHealth(w, r, db, chainID)
	})

	// Starting the HTTP server -
	addr := ":" + internal.Config.BackendPort

	log.Printf("Starting Webhook API server on %s\n", addr)

	srv := &http.Server{
		Addr:         addr,
		Handler:      mux,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  90 * time.Second,
	}
	if err := srv.ListenAndServe(); err != nil {
		log.Fatalf("Failed to start HTTP server: %v", err)
	}

}

// userRoutePaths are the routes that hold a user's own rows, keyed by the user
// id (authUserIDFromContext). They are all protected by authSetup.general: with
// user_identity gno_address, that is the wallet proof guard. A new route that
// keys data by a user or a wallet belongs here (registerUserRoutes checks the
// list against its handlers, and the tests check every path is guarded).
var userRoutePaths = []string{
	"/webhooks/govdao",
	"/webhooks/validator",
	"/users",
	"/alert-contacts",
	"/usersH",
}

// registerUserRoutes registers the user routes on mux, behind auth.general
// (no protection in dev_mode).
func registerUserRoutes(mux *http.ServeMux, db *gorm.DB, auth *authSetup) {
	// Create handler wrapper function
	webhookGovDAOHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			ListWebhooksHandler(w, r, db)
		case http.MethodPost:
			CreateWebhookHandler(w, r, db)
		case http.MethodPut:
			UpdateWebhookHandler(w, r, db)
		case http.MethodDelete:
			DeleteWebhookHandler(w, r, db)
		case http.MethodOptions:
			EnableCORS(w, r)
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	})

	webhookValidatorHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			ListMonitoringWebhooksHandler(w, r, db)
		case http.MethodPost:
			CreateMonitoringWebhookHandler(w, r, db)
		case http.MethodPut:
			UpdateMonitoringWebhookHandler(w, r, db)
		case http.MethodDelete:
			DeleteMonitoringWebhookHandler(w, r, db)
		case http.MethodOptions:
			EnableCORS(w, r)
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	})

	userHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			GetUserHandler(w, r, db)
		case http.MethodDelete:
			DeleteUserHandler(w, r, db)
		case http.MethodPut:
			UpdateUserHandler(w, r, db)
		case http.MethodPost:
			CreateUserhandler(w, r, db)
		case http.MethodOptions:
			EnableCORS(w, r)
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	})

	alertContactsHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			InsertAlertContactHandler(w, r, db)
		case http.MethodGet:
			GetAlertContactsHandler(w, r, db)
		case http.MethodPut:
			UpdateAlertContactHandler(w, r, db)
		case http.MethodDelete:
			DeleteAlertContactHandler(w, r, db)
		case http.MethodOptions:
			EnableCORS(w, r)
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	})

	usersHHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			UpdateReportHourHandler(w, r, db)
		case http.MethodGet:
			GetReportHourHandler(w, r, db)
		case http.MethodOptions:
			EnableCORS(w, r)
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	})

	handlers := map[string]http.Handler{
		"/webhooks/govdao":    webhookGovDAOHandler,
		"/webhooks/validator": webhookValidatorHandler,
		"/users":              userHandler,
		"/alert-contacts":     alertContactsHandler,
		"/usersH":             usersHHandler,
	}
	if len(handlers) != len(userRoutePaths) {
		panic("registerUserRoutes: userRoutePaths is out of date")
	}
	for _, path := range userRoutePaths {
		if handlers[path] == nil {
			panic("registerUserRoutes: no handler for " + path)
		}
	}

	if internal.Config.DevMode {
		// In development mode, don't protect these routes at all
		for path, h := range handlers {
			mux.Handle(path, h)
		}
	} else {
		// In production mode, protect with the configured provider.
		// CORS headers (and OPTIONS preflight short-circuit) must be applied
		// before the auth check, since RequireHeaderAuthorization (and the
		// Keycloak middleware, which mirrors it) reject preflight requests and
		// would otherwise prevent EnableCORS from ever running.
		for path, h := range handlers {
			mux.Handle(path, corsThenAuth(h, auth.general))
		}
	}
}
