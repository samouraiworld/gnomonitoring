package gnovalidator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	bfttypes "github.com/gnolang/gno/tm2/pkg/bft/types"
	"github.com/samouraiworld/gnomonitoring/backend/internal/realmusage"
	"golang.org/x/time/rate"
)

// tx-indexer fallback of realm usage (spec "realm usage", section 5 step 5,
// decision D1). When block_results fails for a height, the runner asks the
// chain's tx-indexer (GraphQL, the chain's "graphqls" endpoints) for the
// transactions of that height: one getTransactions query, to the next
// endpoint only when one fails. The answer must hold exactly the block's
// transactions, same order and hashes, or the height stays pending.
const (
	// realmUsageIndexerQueriesPerSecond caps tx-indexer queries per chain,
	// as realmUsageCallsPerSecond caps block_results calls.
	realmUsageIndexerQueriesPerSecond = 5
	// realmUsageIndexerTimeout bounds one query.
	realmUsageIndexerTimeout = 10 * time.Second
	// realmUsageIndexerMaxBytes bounds one answer.
	realmUsageIndexerMaxBytes = 32 << 20
)

// realmUsageIndexer queries the tx-indexer endpoints of one chain.
type realmUsageIndexer struct {
	endpoints []string
	limiter   *rate.Limiter
	http      *http.Client
}

// newRealmUsageIndexer returns nil when the chain has no GraphQL endpoint:
// a failed block_results then leaves the height pending, as before.
func newRealmUsageIndexer(endpoints []string) *realmUsageIndexer {
	var eps []string
	for _, ep := range endpoints {
		if ep != "" {
			eps = append(eps, ep)
		}
	}
	if len(eps) == 0 {
		return nil
	}
	return &realmUsageIndexer{
		endpoints: eps,
		limiter:   rate.NewLimiter(rate.Limit(realmUsageIndexerQueriesPerSecond), 1),
		http: &http.Client{
			Timeout:       realmUsageIndexerTimeout,
			CheckRedirect: sameHostRedirect,
		},
	}
}

// sameHostRedirect follows a redirect only to the same host, never from
// https to http: the answer is trusted for its gas, errors and storage
// events, so it must come from the configured endpoint.
func sameHostRedirect(req *http.Request, via []*http.Request) error {
	first := via[0].URL
	if len(via) >= 3 || req.URL.Host != first.Host || (first.Scheme == "https" && req.URL.Scheme != "https") {
		return errors.New("redirect refused")
	}
	return nil
}

// block reads the records of height h, whose transactions are txs, from the
// first endpoint that answers for the whole block. active is checked before
// each query, so nothing is asked once realm usage is off.
func (x *realmUsageIndexer) block(ctx context.Context, h int64, txs []bfttypes.Tx, active func() bool) (*realmusage.Block, error) {
	if len(txs) >= realmusage.IndexerMaxLimit {
		// limit must be one more than the block holds, so an answer with
		// more transactions is seen: past the indexer's cap it cannot be.
		return nil, fmt.Errorf("%d txs: over the indexer's limit", len(txs))
	}
	limit := len(txs) + 1
	var errs []error
	for _, ep := range x.endpoints {
		if err := x.limiter.Wait(ctx); err != nil {
			return nil, err
		}
		if !active() {
			return nil, errRealmUsageInactive
		}
		answer, err := x.query(ctx, ep, h, limit)
		if err == nil {
			var b *realmusage.Block
			if b, err = realmusage.DecodeIndexerBlock(h, txs, answer); err == nil {
				return b, nil
			}
		}
		errs = append(errs, fmt.Errorf("%s: %w", endpointHost(ep), err))
		if ctx.Err() != nil {
			break
		}
	}
	return nil, errors.Join(errs...)
}

// query posts realmusage.IndexerQuery for height h to endpoint and returns
// the answer body.
func (x *realmUsageIndexer) query(ctx context.Context, endpoint string, h int64, limit int) ([]byte, error) {
	body, err := json.Marshal(map[string]any{
		"query":     realmusage.IndexerQuery,
		"variables": map[string]int64{"height": h, "limit": int64(limit)},
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, realmUsageIndexerTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		// Its text would carry the URL (see endpointHost).
		return nil, errors.New("invalid endpoint URL")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := x.http.Do(req)
	if err != nil {
		// Without the URL the client error carries (see endpointHost).
		var uerr *url.Error
		if errors.As(err, &uerr) {
			return nil, uerr.Err
		}
		return nil, err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, realmUsageIndexerMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if len(answer) > realmUsageIndexerMaxBytes {
		return nil, fmt.Errorf("answer over %d bytes", realmUsageIndexerMaxBytes)
	}
	return answer, nil
}

// endpointHost names an endpoint in logs by its host only: a configured URL
// may carry a key in its path or query.
func endpointHost(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return "tx-indexer"
	}
	return u.Host
}
