package internal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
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
	// recordTimeout bounds the write of one send's result.
	recordTimeout = 5 * time.Second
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
// text is the one the senders returned before it existed; reason, read from
// the answer's body, is never in it.
type webhookStatusError struct {
	service string // "discord" or "slack"
	status  int
	// reason names why the webhook refused, when the body says so: Discord's
	// JSON error code ("10015") or Slack's plain-text error ("no_service").
	reason string
}

func (e *webhookStatusError) Error() string {
	return fmt.Sprintf("%s webhook HTTP status: %d", e.service, e.status)
}

// maxErrorBodyBytes is how much of a failed answer's body is read for its
// reason.
const maxErrorBodyBytes = 512

// newWebhookStatusError reads the reason of service's failed answer resp
// from at most maxErrorBodyBytes of its body.
func newWebhookStatusError(service string, resp *http.Response) *webhookStatusError {
	e := &webhookStatusError{service: service, status: resp.StatusCode}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	switch service {
	case "discord":
		var v struct {
			Code int `json:"code"`
		}
		if json.Unmarshal(body, &v) == nil && v.Code != 0 {
			e.reason = strconv.Itoa(v.Code)
		}
	case "slack":
		e.reason = strings.TrimSpace(string(body))
	}
	return e
}

// Answers that prove the webhook itself is gone or refused, and will not
// heal: Discord's error codes 10015 "Unknown Webhook" (404) and 50027
// "Invalid Webhook Token" (401); Slack's incoming webhook errors for a
// deleted hook, channel or workspace, or a revoked token (403, 404, 410).
// Everything else, a bare 401/403/404 among it (a Cloudflare block of the
// server's IP answers 403 to every webhook), is transient.
var (
	discordGoneCodes = map[int]string{http.StatusNotFound: "10015", http.StatusUnauthorized: "50027"}
	slackGoneReasons = map[string]bool{
		"no_service": true, "no_team": true, "team_disabled": true, "invalid_token": true,
		"channel_not_found": true, "channel_is_archived": true,
	}
)

// permanent reports whether e proves the webhook is gone or refused.
func (e *webhookStatusError) permanent() bool {
	switch e.service {
	case "discord":
		code, ok := discordGoneCodes[e.status]
		return ok && e.reason == code
	case "slack":
		switch e.status {
		case http.StatusForbidden, http.StatusNotFound, http.StatusGone:
			return slackGoneReasons[e.reason]
		}
	}
	return false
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
// target's error in target order. Sends start in a random order, so when the
// deadline cuts a fan-out short it is not always the same (newest) webhooks
// that miss it. A send starts only before fanOutDeadline;
// the targets still waiting then get errFanOutDeadline, are counted in
// WebhookSendsUnsent and logged once, and are not retried. FanOut waits for
// every started send, so its callers keep their synchronous contract. When db
// is not nil, each result is recorded on the webhook row
// (recordWebhookDelivery), which may disable it; a send keeps its slot until
// its result is recorded, so a slow database slows the fan-out instead of
// piling up goroutines. A panic in send is recovered and returned as that
// target's error: callers' own recover does not reach these goroutines.
// what names the fan-out in the log line.
func FanOut(db *gorm.DB, what string, targets []WebhookTarget, send func(WebhookTarget) error) []error {
	errs := make([]error, len(targets))
	ctx, cancel := context.WithTimeout(context.Background(), fanOutDeadline)
	defer cancel()
	slots := webhookSendSlots

	var wg sync.WaitGroup
	order := rand.Perm(len(targets))
	for n, i := range order {
		t := targets[i]
		if !acquireSendSlot(ctx, slots) {
			unsent := order[n:]
			for _, j := range unsent {
				errs[j] = errFanOutDeadline
				WebhookSendsUnsent.WithLabelValues(string(targets[j].Kind)).Inc()
			}
			log.Printf("[webhook] %s: fan-out deadline %s reached, %d of %d webhooks not sent", what, fanOutDeadline, len(unsent), len(targets))
			break
		}
		wg.Add(1)
		go func(i int, t WebhookTarget) {
			defer wg.Done()
			defer func() { <-slots }()
			err := sendRecovered(what, t, send)
			errs[i] = err
			if db != nil {
				recordWebhookDelivery(db, t, err)
			}
		}(i, t)
	}
	wg.Wait()
	return errs
}

// errSendPanicked is the error of a send that panicked.
var errSendPanicked = errors.New("webhook send panicked")

// sendRecovered runs send(t), turning a panic into errSendPanicked (a
// transient failure).
func sendRecovered(what string, t WebhookTarget, send func(WebhookTarget) error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[webhook] %s: send to %s webhook %d panicked: %v", what, t.Kind, t.ID, r)
			err = errSendPanicked
		}
	}()
	return send(t)
}

// acquireSendSlot takes a slot of slots, or returns false once ctx is done.
// A done ctx wins over a free slot: when both are ready the select may take
// the slot, so ctx is checked again after it and the slot given back.
func acquireSendSlot(ctx context.Context, slots chan struct{}) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case slots <- struct{}{}:
		if ctx.Err() != nil {
			<-slots
			return false
		}
		return true
	case <-ctx.Done():
		return false
	}
}

// classifyWebhookFailure returns the HTTP status of a failed send, if the
// webhook answered, and whether the failure is permanent: only an answer
// whose body proves the webhook is gone or refused (webhookStatusError's
// permanent). Every webhook host is discord.com, discordapp.com or
// hooks.slack.com, so a failure that does not name the webhook, a DNS
// failure or a dial guard refusal among them, hits every webhook at once:
// those are transient, so an outage, a resolver failure or a block of the
// server's IP never disables every webhook.
func classifyWebhookFailure(err error) (status *int, permanent bool) {
	var se *webhookStatusError
	if errors.As(err, &se) {
		s := se.status
		return &s, se.permanent()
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
		// Always asked, whatever the count was when the row was loaded:
		// another fan-out may have added a failure since. The UPDATE matches
		// no row, and so writes nothing, when the count is already zero.
		res.OK = true
	} else {
		res.Status, res.Permanent = classifyWebhookFailure(sendErr)
	}
	// The write holds the send slot: bound it, so a row lock or a slow
	// database cannot keep the slot (and every fan-out waiting for it).
	ctx, cancel := context.WithTimeout(context.Background(), recordTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[webhook] recording delivery of %s webhook %d panicked: %v", t.Kind, t.ID, r)
		}
	}()
	disabled, err := database.RecordWebhookDelivery(db.WithContext(ctx), t.Kind.table(), t.ID, t.URL, res, webhookDisableThreshold)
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
