package api

import (
	"log"
	"sync"
	"time"

	"golang.org/x/time/rate"
	"gorm.io/gorm"

	"github.com/samouraiworld/gnomonitoring/backend/internal"
	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
)

// Budget of the sample proposal sent to a new GovDAO webhook. Creating,
// deleting and re-creating a webhook would otherwise make the server post to
// Discord or Slack once per request; enough of that gets the server's IP
// rate-limited by Discord, which would delay real alerts. The budget applies
// in every user_identity mode: per user it allows a few webhooks in a row,
// and the global bucket bounds many users (or many wallets) together.
const (
	samplePerUserBurst = 3
	samplePerUserEvery = 10 * time.Minute
	sampleGlobalBurst  = 20
	sampleGlobalEvery  = 30 * time.Second
)

// sampleLimiter decides whether a GovDAO sample may be sent now.
type sampleLimiter struct {
	// mu makes allow atomic, so a global refusal never costs a user token.
	mu           sync.Mutex
	perUser      *ipRateLimiter
	global       *rate.Limiter
	now          func() time.Time
	startCleanup sync.Once
}

// newSampleLimiter builds a sample budget reading the time from now.
func newSampleLimiter(now func() time.Time) *sampleLimiter {
	perUser := newIPRateLimiter(1/samplePerUserEvery.Seconds(), samplePerUserBurst, "")
	perUser.now = now
	return &sampleLimiter{
		perUser: perUser,
		global:  rate.NewLimiter(rate.Every(sampleGlobalEvery), sampleGlobalBurst),
		now:     now,
	}
}

// allow takes one token from userID's bucket, then one from the global
// bucket, and reports whether both had one. An empty global bucket is seen
// first, so it does not cost the user a token.
func (s *sampleLimiter) allow(userID string) bool {
	s.startCleanup.Do(func() { s.perUser.startCleanup(rateLimitCleanupInterval) })
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if s.global.TokensAt(now) < 1 {
		return false
	}
	if _, ok := s.perUser.allow(userID); !ok {
		return false
	}
	return s.global.AllowN(now, 1)
}

// available reports whether allow(userID) would succeed now, without taking
// a token: a cheap check before work that only a sample needs.
func (s *sampleLimiter) available(userID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.global.TokensAt(s.now()) >= 1 && s.perUser.hasToken(userID)
}

var (
	// govdaoSamples is the process-wide sample budget.
	govdaoSamples = newSampleLimiter(time.Now)
	// sendGovdaoSample posts the sample; tests replace it.
	sendGovdaoSample = internal.SendReportGovdao
)

// sendGovdaoSampleBestEffort posts the latest proposal of chainID to a newly
// created GovDAO webhook, when the sample budget allows it. The webhook
// exists already, so a skipped or failed sample is only logged. The budget is
// checked before the proposal lookup, so creates over the budget cost no
// query, and a token is only taken once the lookup succeeded.
func sendGovdaoSampleBestEffort(db *gorm.DB, userID, chainID, typ, url string) {
	if !govdaoSamples.available(userID) {
		logSampleSkipped(typ, chainID)
		return
	}
	last, err := database.GetLastGovDaoInfoByChain(db, chainID)
	if err != nil {
		log.Printf("[govdao] sample for %s: %s", chainID, database.ErrorSummary(err))
		return
	}
	if !govdaoSamples.allow(userID) {
		logSampleSkipped(typ, chainID)
		return
	}
	if err := sendGovdaoSample(chainID, last.Id, last.Title, last.Url, last.Tx, typ, url); err != nil {
		log.Printf("❌ SendReportGovdao: %v", err)
	}
}

func logSampleSkipped(typ, chainID string) {
	log.Printf("[govdao] sample to a new %s webhook on %s skipped: sample budget exhausted", typ, chainID)
}
