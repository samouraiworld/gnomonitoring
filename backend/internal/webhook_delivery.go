package internal

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"gorm.io/gorm"

	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
)

// Bounds of the outbound webhook fan-outs (alerts, RESOLVED, chain notices,
// GovDAO proposals, daily reports). Sends were sequential before, so N dead
// webhooks held an alert loop for about N times the HTTP timeout.
const (
	// maxConcurrentWebhookSends is how many webhook sends the whole process
	// runs at once, across every fan-out.
	maxConcurrentWebhookSends = 16
	// defaultFanOutDeadline is how long one fan-out may start sends. A send
	// started before it ends within alertHTTPClient's own timeout.
	defaultFanOutDeadline = 60 * time.Second
	// webhookDisableThreshold is how many permanent failures in a row
	// disable a webhook (see classifyWebhookFailure).
	webhookDisableThreshold = 3
)

var (
	// webhookSendSlots is the process-wide send semaphore.
	webhookSendSlots = make(chan struct{}, maxConcurrentWebhookSends)
	// fanOutDeadline is defaultFanOutDeadline; tests shorten it.
	fanOutDeadline = defaultFanOutDeadline
)

// WebhookKind names the table a webhook row lives in, in metrics and logs.
type WebhookKind string

const (
	WebhookKindValidator WebhookKind = "validator"
	WebhookKindGovDAO    WebhookKind = "govdao"
)

// table returns the database table of the webhook kind.
func (k WebhookKind) table() string {
	if k == WebhookKindGovDAO {
		return database.TableWebhookGovDAO
	}
	return database.TableWebhookValidator
}

// Webhook metrics. They are registered with the other gnomonitoring metrics
// by gnovalidator.Init (this package cannot import gnovalidator).
var (
	// WebhookSendsUnsent counts the webhooks a fan-out did not send because
	// its deadline passed first. They are not retried.
	WebhookSendsUnsent = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "gnoland_webhook_sends_unsent_total",
			Help: "Webhook sends skipped because the fan-out deadline passed",
		},
		[]string{"kind"},
	)
	// WebhooksAutoDisabled counts the webhooks disabled after
	// webhookDisableThreshold permanent failures in a row.
	WebhooksAutoDisabled = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "gnoland_webhooks_auto_disabled_total",
			Help: "Webhooks disabled after repeated permanent delivery failures",
		},
		[]string{"kind"},
	)
	// WalletWebhooks is the number of webhooks owned by wallet addresses, as
	// last counted (each wallet webhook create and each prune tick). It
	// reaching the global wallet webhook ceiling means new wallet webhooks
	// are refused.
	WalletWebhooks = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: "gnoland_wallet_webhooks",
			Help: "Webhooks owned by wallet addresses (user_identity gno_address)",
		},
	)
)

// errFanOutDeadline marks a webhook a fan-out did not send in time.
var errFanOutDeadline = errors.New("webhook not sent: fan-out deadline reached")

// IsFanOutDeadline reports whether err is a send FanOut skipped at its
// deadline; FanOut has logged those already.
func IsFanOutDeadline(err error) bool { return errors.Is(err, errFanOutDeadline) }

// webhookStatusError is a webhook answer outside the success range. Its
// text is the one the senders returned before it existed.
type webhookStatusError struct {
	service string // "discord" or "slack"
	status  int
}

func (e *webhookStatusError) Error() string {
	return fmt.Sprintf("%s webhook HTTP status: %d", e.service, e.status)
}

// WebhookTarget is one webhook row a fan-out sends to.
type WebhookTarget struct {
	ID     int
	Kind   WebhookKind
	UserID string
	URL    string
	Type   string
}

// FanOut calls send for every target, in parallel but never more than
// maxConcurrentWebhookSends sends at once in the process, and returns each
// target's error in target order. A send starts only before fanOutDeadline;
// the targets still waiting then get errFanOutDeadline, are counted in
// WebhookSendsUnsent and logged once, and are not retried. FanOut waits for
// every started send, so its callers keep their synchronous contract. When db
// is not nil, each result is recorded on the webhook row
// (recordWebhookDelivery), which may disable it. what names the fan-out in
// the log line.
func FanOut(db *gorm.DB, what string, targets []WebhookTarget, send func(WebhookTarget) error) []error {
	errs := make([]error, len(targets))
	ctx, cancel := context.WithTimeout(context.Background(), fanOutDeadline)
	defer cancel()

	var wg sync.WaitGroup
	for i, t := range targets {
		if !acquireSendSlot(ctx) {
			unsent := targets[i:]
			for j := range unsent {
				errs[i+j] = errFanOutDeadline
				WebhookSendsUnsent.WithLabelValues(string(unsent[j].Kind)).Inc()
			}
			log.Printf("[webhook] %s: fan-out deadline %s reached, %d of %d webhooks not sent", what, fanOutDeadline, len(unsent), len(targets))
			break
		}
		wg.Add(1)
		go func(i int, t WebhookTarget) {
			defer wg.Done()
			err := send(t)
			<-webhookSendSlots
			errs[i] = err
			if db != nil {
				recordWebhookDelivery(db, t, err)
			}
		}(i, t)
	}
	wg.Wait()
	return errs
}

// acquireSendSlot takes a send slot, or returns false once ctx is done. A
// done ctx wins over a free slot.
func acquireSendSlot(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case webhookSendSlots <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// classifyWebhookFailure returns the HTTP status of a failed send, if the
// webhook answered, and whether the failure is permanent: the webhook is gone
// or refused (401, 403, 404 such as Discord's "Unknown Webhook", 410), its
// host does not exist (NXDOMAIN), or the dial guard refused its address.
// Anything else (5xx, 429, a timeout, a reset) is transient, so an outage
// of Discord or Slack never disables every webhook.
func classifyWebhookFailure(err error) (status *int, permanent bool) {
	var se *webhookStatusError
	if errors.As(err, &se) {
		s := se.status
		switch s {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone:
			return &s, true
		}
		return &s, false
	}
	if errors.Is(err, errRefusedAddress) {
		return nil, true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		return nil, true
	}
	return nil, false
}

// recordWebhookDelivery stores the result of one send on the webhook row:
// a success resets the failure count, a permanent failure adds one and
// disables the webhook at webhookDisableThreshold, a transient failure only
// updates last_failure_at and last_status. A deadline skip is no delivery
// and records nothing. Errors are logged without their text, which can
// quote the row.
func recordWebhookDelivery(db *gorm.DB, t WebhookTarget, sendErr error) {
	if errors.Is(sendErr, errFanOutDeadline) {
		return
	}
	var res database.DeliveryResult
	if sendErr == nil {
		res.OK = true
	} else {
		res.Status, res.Permanent = classifyWebhookFailure(sendErr)
	}
	disabled, err := database.RecordWebhookDelivery(db, t.Kind.table(), t.ID, res, webhookDisableThreshold)
	if err != nil {
		log.Printf("[webhook] recording delivery of %s webhook %d: %s", t.Kind, t.ID, database.ErrorSummary(err))
		return
	}
	if disabled {
		WebhooksAutoDisabled.WithLabelValues(string(t.Kind)).Inc()
		log.Printf("[webhook] %s webhook %d disabled after %d permanent failures in a row (last: %v); its owner re-enables it by editing it", t.Kind, t.ID, webhookDisableThreshold, sendErr)
	}
}

// LoadWebhookTargets returns the enabled webhooks of kind matching where.
func LoadWebhookTargets(db *gorm.DB, kind WebhookKind, where string, args ...any) ([]WebhookTarget, error) {
	var model any = &database.WebhookValidator{}
	if kind == WebhookKindGovDAO {
		model = &database.WebhookGovDAO{}
	}
	var targets []WebhookTarget
	err := db.Model(model).
		Select("id", "user_id", "url", "type").
		Where("("+where+") AND disabled_at IS NULL", args...).
		Order("id").
		Find(&targets).Error
	for i := range targets {
		targets[i].Kind = kind
	}
	return targets, err
}
