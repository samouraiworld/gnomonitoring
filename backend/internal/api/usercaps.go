package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"github.com/samouraiworld/gnomonitoring/backend/internal"
	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
)

// Caps per wallet address on the user routes, with user_identity gno_address
// only: there an account costs a wallet, which anyone can create, so the rows
// one address can make are bounded. Clerk mode keeps today's behaviour.
const (
	// maxWebhooksPerAddress counts GovDAO and validator webhooks together.
	maxWebhooksPerAddress      = 10
	maxAlertContactsPerAddress = 30
	// maxWalletWebhooks is the ceiling on webhooks owned by all wallet
	// addresses together (database.CountWalletWebhooks). The create quota
	// bounds how fast they grow, not how many there are: rows do not expire.
	// It is a circuit breaker for the operator, not fairness: once reached,
	// every wallet webhook create is refused until rows are deleted.
	maxWalletWebhooks = 2000
)

// userCap is one per-address cap: what it counts, its limit and how to
// count. When countAll is set, all wallet addresses together may also own at
// most ceiling rows.
type userCap struct {
	what     string
	limit    int64
	count    func(*gorm.DB, string) (int64, error)
	ceiling  int64
	countAll func(*gorm.DB) (int64, error)
}

var (
	webhookCap = userCap{
		what: "webhooks", limit: maxWebhooksPerAddress, count: database.CountUserWebhooks,
		ceiling: maxWalletWebhooks, countAll: database.CountWalletWebhooks,
	}
	alertContactCap = userCap{what: "alert contacts", limit: maxAlertContactsPerAddress, count: database.CountUserAlertContacts}
)

// userCapLockClass is the first key of the per-address cap advisory lock.
const userCapLockClass int32 = 0x67_63_61_70 // "gcap"

// Create quota of the user routes with user_identity gno_address. The
// per-address caps bound how many rows an address owns, not how many it
// creates, and do not stop one person with many free wallets (Sybil). So every
// create (webhooks of both kinds and alert contacts) is recorded in
// wallet_create_events, which deleting the row does not empty, and within
// walletCreateWindow at most maxWalletCreatesPerWindow creates are allowed
// for all addresses together and maxWalletCreatesPerAddressWindow per address.
// The per-address share means one wallet alone cannot use up the global quota.
// The last reservedWalletCreatesPerWindow creates of the global quota are for
// established addresses only (database.IsEstablishedUser with
// establishedAddressAge), so many new wallets together cannot lock out the
// users who were there before them.
// Every validator webhook is an outbound alert target, so this also bounds how
// fast outbound alert work can grow.
const (
	maxWalletCreatesPerWindow        = 200
	reservedWalletCreatesPerWindow   = 50
	maxWalletCreatesPerAddressWindow = 20
	walletCreateWindow               = time.Hour
	// establishedAddressAge is how old an address's alert contact or enabled
	// webhook must be for it to use the reserved part of the global quota.
	establishedAddressAge = 7 * 24 * time.Hour
	// quotaRetryAfter is the Retry-After hint sent with a quota 429; the
	// exact time a slot frees up is not computed.
	quotaRetryAfter = 10 * time.Minute
	// quotaBusyRetryAfter is the Retry-After hint when the quota lock was
	// not obtained within quotaLockTimeout.
	quotaBusyRetryAfter = 5 * time.Second
	// quotaLockTimeout bounds the wait for either advisory lock, so a queue
	// of creates cannot hold pooled connections for long.
	quotaLockTimeout = "3s"
	// quotaStatementTimeout bounds each statement of the quota transaction.
	quotaStatementTimeout = "5s"
	// globalQuotaLockClass names the advisory lock that serialises the quota
	// count, the event insert and the row insert. Its second key is the hash
	// of the current schema: advisory locks are database-wide, and two
	// deployments (or test runs) in separate schemas must not share it.
	globalQuotaLockClass int32 = 0x67_71_74_61 // "gqta"
	// walletEventPruneInterval is how often wallet create events older than
	// walletCreateWindow are deleted, also when no create happens.
	walletEventPruneInterval = 10 * time.Minute
	// walletEventPruneBatch is the most events one prune statement deletes.
	walletEventPruneBatch = 1000
	// quotaLogInterval spaces the log lines of global quota refusals.
	quotaLogInterval = time.Minute
	// pgLockNotAvailable is the SQLSTATE of a lock_timeout expiry.
	pgLockNotAvailable = "55P03"
)

// errCapReached is returned by insertWithinCap when the address is at its cap.
var errCapReached = errors.New("cap reached")

// errGlobalCapReached is returned by insertWithinCap when all wallet
// addresses together own the cap's ceiling.
var errGlobalCapReached = errors.New("global cap reached")

// Returned by insertWithinCap at the create quota: all wallet addresses
// together (or the part of it open to this address), this address alone, or the quota lock not obtained in time.
var (
	errGlobalQuotaReached  = errors.New("global quota reached")
	errAddressQuotaReached = errors.New("address quota reached")
	errQuotaBusy           = errors.New("quota busy")
)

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
		log.Printf("[usercaps] counting %s: %s", c.what, database.ErrorSummary(err))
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
// it together. It then takes the global quota lock, counts the events of the
// last walletCreateWindow and returns errGlobalQuotaReached or
// errAddressQuotaReached at the create quota (for an address that is not
// established, the global quota without its reserved part); otherwise it records the create
// and runs insert, all in one transaction. Locks are always taken in this
// order (address, then global), so they cannot deadlock; waiting longer than
// quotaLockTimeout for either returns errQuotaBusy. Outside that mode it is
// insert(db), as before.
func insertWithinCap(db *gorm.DB, userID string, c userCap, insert func(*gorm.DB) error) error {
	if !walletIdentityMode.Load() {
		return insert(db)
	}
	walletWebhooks := int64(-1) // counted under the lock, when the cap has a ceiling
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`SET LOCAL lock_timeout = '` + quotaLockTimeout + `'`).Error; err != nil {
			return fmt.Errorf("set lock timeout: %w", err)
		}
		// lock_timeout bounds the waits only: this bounds each statement
		// (the counts scan whole tables) while the global lock is held.
		if err := tx.Exec(`SET LOCAL statement_timeout = '` + quotaStatementTimeout + `'`).Error; err != nil {
			return fmt.Errorf("set statement timeout: %w", err)
		}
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
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(?, hashtext(current_schema()))`, globalQuotaLockClass).Error; err != nil {
			return fmt.Errorf("lock global quota: %w", err)
		}
		// Under the global lock, so concurrent creates cannot pass the
		// ceiling together; before the quota, so a refusal spends none.
		if c.countAll != nil {
			all, err := c.countAll(tx)
			if err != nil {
				return err
			}
			walletWebhooks = all
			if all >= c.ceiling {
				logGlobalCapReached(c)
				return errGlobalCapReached
			}
		}
		// Times come from PostgreSQL, so instances with skewed clocks share
		// one window. Old events are pruned by startWalletCreateEventPruner,
		// not here, to keep this locked section short; the count only looks
		// at the window.
		total, mine, err := database.CountWalletCreateEvents(tx, walletCreateWindow, userID)
		if err != nil {
			return err
		}
		if total >= maxWalletCreatesPerWindow {
			logGlobalQuotaReached()
			return errGlobalQuotaReached
		}
		if mine >= maxWalletCreatesPerAddressWindow {
			return errAddressQuotaReached
		}
		// Looked up only once the open part is used up.
		if total >= maxWalletCreatesPerWindow-reservedWalletCreatesPerWindow {
			established, err := database.IsEstablishedUser(tx, userID, establishedAddressAge)
			if err != nil {
				return err
			}
			if !established {
				logOpenQuotaReached()
				return errGlobalQuotaReached
			}
		}
		if err := database.InsertWalletCreateEvent(tx, userID); err != nil {
			return err
		}
		return insert(tx)
	})
	// Set after the commit, outside the lock: concurrent creates may set it
	// out of order, one behind at most until the next count (create or
	// prune tick).
	switch {
	case err == nil && walletWebhooks >= 0:
		internal.WalletWebhooks.Set(float64(walletWebhooks + 1))
	case errors.Is(err, errGlobalCapReached):
		internal.WalletWebhooks.Set(float64(walletWebhooks))
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pgLockNotAvailable {
		return errQuotaBusy
	}
	return err
}

// lastQuotaLog, lastOpenQuotaLog and lastCapLog are the Unix times of the
// last global quota, open part and global cap log lines.
var lastQuotaLog, lastOpenQuotaLog, lastCapLog atomic.Int64

// logAtMostEveryInterval reports whether a log line spaced by
// quotaLogInterval may be written now, last holding the time of the previous
// one.
func logAtMostEveryInterval(last *atomic.Int64) bool {
	now := time.Now().Unix()
	prev := last.Load()
	return now-prev >= int64(quotaLogInterval.Seconds()) && last.CompareAndSwap(prev, now)
}

// logGlobalQuotaReached logs a global quota refusal, at most once per
// quotaLogInterval: a full quota for all wallet users is worth an operator's
// look (many wallets at once), but must not flood the log.
func logGlobalQuotaReached() {
	if logAtMostEveryInterval(&lastQuotaLog) {
		log.Printf("[usercaps] warning: global wallet create quota reached (%d per %s); wallet users' creates are refused", maxWalletCreatesPerWindow, walletCreateWindow)
	}
}

// logOpenQuotaReached logs a refusal of a new address because only the
// reserved part of the global quota is left, at most once per
// quotaLogInterval.
func logOpenQuotaReached() {
	if logAtMostEveryInterval(&lastOpenQuotaLog) {
		log.Printf("[usercaps] warning: open part of the global wallet create quota used up (%d of %d per %s); only established addresses can still create", maxWalletCreatesPerWindow-reservedWalletCreatesPerWindow, maxWalletCreatesPerWindow, walletCreateWindow)
	}
}

// logGlobalCapReached logs a global cap refusal, at most once per
// quotaLogInterval. Unlike the quota it does not clear by itself: an
// operator must look at what fills it.
func logGlobalCapReached(c userCap) {
	if logAtMostEveryInterval(&lastCapLog) {
		log.Printf("[usercaps] warning: wallet addresses own the global ceiling of %d %s; every new wallet one is refused until rows are deleted", c.ceiling, c.what)
	}
}

var startPrunerOnce sync.Once

// startWalletCreateEventPruner prunes wallet create events every
// walletEventPruneInterval, for the lifetime of the process, so they do not
// outlive the window by more than that interval.
func startWalletCreateEventPruner(db *gorm.DB) {
	startPrunerOnce.Do(func() {
		go func() {
			prune := func() {
				if _, err := pruneWalletCreateEvents(db); err != nil {
					log.Printf("[usercaps] pruning wallet create events: %s", database.ErrorSummary(err))
				}
				// The gauge also follows deletes, not only creates.
				if n, err := database.CountWalletWebhooks(db); err != nil {
					log.Printf("[usercaps] counting wallet webhooks: %s", database.ErrorSummary(err))
				} else {
					internal.WalletWebhooks.Set(float64(n))
				}
			}
			// Once at start too: a process restarted more often than the
			// interval would otherwise never prune.
			prune()
			ticker := time.NewTicker(walletEventPruneInterval)
			defer ticker.Stop()
			for range ticker.C {
				prune()
			}
		}()
	})
}

// pruneWalletCreateEvents deletes every wallet create event older than
// walletCreateWindow, walletEventPruneBatch rows at a time so no statement
// holds many row locks, and returns how many it deleted. It takes no lock of
// its own: two instances pruning together skip each other's rows.
func pruneWalletCreateEvents(db *gorm.DB) (int64, error) {
	var total int64
	for {
		n, err := database.PruneWalletCreateEvents(db, walletCreateWindow, walletEventPruneBatch)
		total += n
		if err != nil || n < walletEventPruneBatch {
			return total, err
		}
	}
}

// writeInsertWithinCapError answers the refusals of insertWithinCap (409 at
// the address cap or the global ceiling, 429 at the create quota) and
// returns true. For any other
// error it logs a summary of it (database.ErrorSummary: a driver error's text can
// quote row values, such as a webhook URL and its token) and answers a fixed
// 500; with no error it writes nothing and returns false.
func writeInsertWithinCapError(w http.ResponseWriter, err error, c userCap) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, errCapReached):
		writeCapReached(w, c)
	case errors.Is(err, errGlobalCapReached):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "global_cap_reached"})
	case errors.Is(err, errGlobalQuotaReached):
		writeQuota429(w, "global_quota_reached", quotaRetryAfter)
	case errors.Is(err, errAddressQuotaReached):
		writeQuota429(w, "address_quota_reached", quotaRetryAfter)
	case errors.Is(err, errQuotaBusy):
		writeQuota429(w, "quota_busy", quotaBusyRetryAfter)
	default:
		log.Printf("[usercaps] creating %s: %s", c.what, database.ErrorSummary(err))
		http.Error(w, "Database error", http.StatusInternalServerError)
	}
	return true
}

// writeQuota429 answers 429 {"error": code} with a Retry-After of retry.
func writeQuota429(w http.ResponseWriter, code string, retry time.Duration) {
	w.Header().Set("Access-Control-Expose-Headers", "Retry-After")
	w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

// writeCapReached answers 409 for cap c.
func writeCapReached(w http.ResponseWriter, c userCap) {
	http.Error(w, fmt.Sprintf("Limit reached: at most %d %s per address", c.limit, c.what), http.StatusConflict)
}
