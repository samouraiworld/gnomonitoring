package gnovalidator

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	bfttypes "github.com/gnolang/gno/tm2/pkg/bft/types"
	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/realmusage"
	"github.com/samouraiworld/gnomonitoring/backend/internal/rpcpool"
	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"
)

// indexerServer is a fixture tx-indexer: it answers realmusage.IndexerQuery
// with a saved answer for a height, or else with the fixture's transactions
// of that height as blockResultsJSON reports them (success, same gas).
type indexerServer struct {
	t   *testing.T
	f   *realmUsageFixture
	srv *httptest.Server

	mu      sync.Mutex
	answers map[int64][]byte
	down    bool // answer HTTP 502
	drop    int  // leave out the last drop transactions (indexer behind)
	queries []int64
}

func newIndexerServer(t *testing.T, f *realmUsageFixture) *indexerServer {
	t.Helper()
	s := &indexerServer{t: t, f: f, answers: map[int64][]byte{}}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

// attach makes the fixture's runner use this server, with no rate limit.
func (s *indexerServer) attach() {
	x := newRealmUsageIndexer([]string{s.srv.URL + "/graphql/query"})
	x.limiter = rate.NewLimiter(rate.Inf, 1)
	s.f.runner.indexer = x
}

func (s *indexerServer) serve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query     string `json:"query"`
		Variables struct {
			Height int64 `json:"height"`
			Limit  int   `json:"limit"`
		} `json:"variables"`
	}
	if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil || req.Query != realmusage.IndexerQuery {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	h := req.Variables.Height
	s.mu.Lock()
	s.queries = append(s.queries, h)
	down, drop, saved := s.down, s.drop, s.answers[h]
	s.mu.Unlock()
	if down {
		http.Error(w, "bad gateway", http.StatusBadGateway)
		return
	}
	if saved != nil {
		_, _ = w.Write(saved)
		return
	}
	s.f.mu.Lock()
	txs := s.f.txs[h]
	s.f.mu.Unlock()
	if len(txs) > req.Variables.Limit {
		txs = txs[:req.Variables.Limit]
	}
	if drop > len(txs) {
		drop = len(txs)
	}
	txs = txs[:len(txs)-drop]
	out := make([]map[string]any, len(txs))
	for i, tx := range txs {
		out[i] = map[string]any{
			"index": i, "hash": base64.StdEncoding.EncodeToString(tx.Hash()), "success": true,
			"block_height": h, "gas_wanted": 100000, "gas_used": 50000,
			"response": map[string]any{"log": "", "error": "", "events": []any{}},
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"getTransactions": out}})
}

func (s *indexerServer) set(down bool, drop int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down, s.drop = down, drop
}

func (s *indexerServer) queryCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.queries)
}

// sources returns the distinct sources of the raw rows of the chain.
func (f *realmUsageFixture) sources() []string {
	f.t.Helper()
	var out []string
	require.NoError(f.t, f.db.Raw(`SELECT source FROM realm_msgs WHERE chain_id = ?
		UNION SELECT source FROM realm_storage_events WHERE chain_id = ? ORDER BY 1`, f.chainID, f.chainID).Scan(&out).Error)
	return out
}

// rowsWithoutChain returns the realm usage rows of the chain that depend on
// the block only: no chain_id, no source.
func (f *realmUsageFixture) rowsWithoutChain() map[string][]string {
	f.t.Helper()
	out := map[string][]string{}
	for _, table := range []string{"realm_msgs", "realm_storage_events", "realm_packages", "realm_usage_blocks"} {
		var rows []string
		require.NoError(f.t, f.db.Raw(`SELECT (to_jsonb(r) - 'chain_id' - 'source')::text FROM `+table+` r WHERE chain_id = ? ORDER BY 1`,
			f.chainID).Scan(&rows).Error)
		out[table] = rows
	}
	return out
}

// loadSavedBlock reads a gnoland-1 block saved for the decoder tests: its
// transactions, the result of its block_results and its tx-indexer answer.
func loadSavedBlock(t *testing.T, h int64) (txs []bfttypes.Tx, results, answer []byte) {
	t.Helper()
	dir := filepath.Join("..", "realmusage", "testdata", "gnoland-1")
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf(name, h)))
		require.NoError(t, err)
		return b
	}
	var b struct {
		Result struct {
			Block struct {
				Data struct {
					Txs [][]byte `json:"txs"`
				} `json:"data"`
			} `json:"block"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(read("block_%d.json"), &b))
	for _, tx := range b.Result.Block.Data.Txs {
		txs = append(txs, tx)
	}
	// The RPC client returns the "result" object of /block_results.
	var env struct {
		Result json.RawMessage `json:"result"`
	}
	require.NoError(t, json.Unmarshal(read("block_results_%d.json"), &env))
	return txs, env.Result, read("indexer_%d.json")
}

// savedHeights are the gnoland-1 blocks saved with their block_results and
// tx-indexer answer: failed txs (typed and string errors), storage events,
// package messages, and 2180636 (seven transactions).
var savedHeights = []int64{2158711, 2170606, 2171633, 2180636, 2182457, 2182738, 2182754, 2182874, 2186176}

// TestRealmUsageIndexerSameRowsAsNode: the same gnoland-1 blocks stored
// through the node on one chain and through the tx-indexer on another give
// the same rows, each with its source. With block_results working, the
// indexer is never asked.
func TestRealmUsageIndexerSameRowsAsNode(t *testing.T) {
	run := func(chainID string, nodeDown bool) (*realmUsageFixture, *indexerServer) {
		f := newRealmUsageFixture(t, chainID)
		idx := newIndexerServer(t, f)
		idx.attach()
		setRealmUsageFlag(t, chainID, true)
		f.sync(savedHeights[0]-1, savedHeights[0]-1) // enable height, no transactions
		f.drain()
		if nodeDown {
			f.setResultsErr(errFakeRPC)
		}
		f.fake.calls.reset()
		for _, h := range savedHeights {
			txs, results, answer := loadSavedBlock(t, h)
			f.setTxs(h, txs)
			f.mu.Lock()
			f.results[h] = results
			f.mu.Unlock()
			idx.answers[h] = answer
			f.sync(h, h)
			f.drain()
			require.Equal(t, database.RealmUsageBlockDone, f.blockStatus()[h], h)
			require.Equal(t, int64(1), f.participationRows(h))
		}
		n := len(savedHeights)
		require.Equal(t, n, f.fake.calls.count("block"))
		require.Equal(t, n, f.fake.calls.count("block_results"))
		require.Zero(t, f.fake.calls.count("abci_query"))
		return f, idx
	}

	node, nodeIdx := run("rup-idx-node", false)
	require.Zero(t, nodeIdx.queryCount(), "block_results worked: no indexer query")
	require.Equal(t, []string{database.RealmUsageSourceNode}, node.sources())

	indexer, idx := run("rup-idx-indexer", true)
	require.Equal(t, len(savedHeights), idx.queryCount())
	require.Equal(t, []string{database.RealmUsageSourceIndexer}, indexer.sources())

	want := node.rowsWithoutChain()
	for _, table := range []string{"realm_msgs", "realm_storage_events", "realm_packages"} {
		require.NotEmpty(t, want[table], table)
	}
	require.Equal(t, want, indexer.rowsWithoutChain())
	var failed int64
	require.NoError(t, indexer.db.Raw(`SELECT COUNT(DISTINCT error_kind) FROM realm_msgs WHERE chain_id = ? AND NOT success`,
		indexer.chainID).Scan(&failed).Error)
	require.Equal(t, int64(2), failed, "a typed error and a string error")
}

// TestRealmUsageIndexerBothDownLeavesPending: block_results and the indexer
// both fail: the height stays pending, participation is saved; the repair
// later stores it through whichever source answers.
func TestRealmUsageIndexerBothDownLeavesPending(t *testing.T) {
	f := newRealmUsageFixture(t, "rup-idx-down")
	idx := newIndexerServer(t, f)
	idx.attach()
	setRealmUsageFlag(t, f.chainID, true)
	f.setResultsErr(errFakeRPC)
	idx.set(true, 0)
	f.setTxs(7, callTxs(t, 3, 2))
	f.setTxs(8, callTxs(t, 1, 1))

	f.sync(7, 8)
	require.Equal(t, int64(1), f.participationRows(7))
	require.Equal(t, int64(1), f.participationRows(8))
	f.drain()
	require.Equal(t, map[int64]string{7: database.RealmUsageBlockPending, 8: database.RealmUsageBlockPending}, f.blockStatus())
	require.Zero(t, f.count(`SELECT COUNT(*) FROM realm_msgs WHERE chain_id = ?`))
	require.Equal(t, 2, f.fake.calls.count("block_results"))
	require.Equal(t, 2, idx.queryCount())

	// Node still down, indexer back: the repair stores both from it.
	idx.set(false, 0)
	require.Equal(t, 2, f.repair())
	require.Equal(t, map[int64]string{7: database.RealmUsageBlockDone, 8: database.RealmUsageBlockDone}, f.blockStatus())
	require.Equal(t, int64(4), f.count(`SELECT COUNT(*) FROM realm_msgs WHERE chain_id = ?`))
	require.Equal(t, []string{database.RealmUsageSourceIndexer}, f.sources())
	require.Equal(t, 4, f.fake.calls.count("block_results"))
	require.Equal(t, 4, idx.queryCount())
	require.Zero(t, f.fake.calls.count("abci_query"))
}

// TestRealmUsageIndexerFewerTxsLeavesPending: an indexer behind the chain
// answers fewer transactions than the block holds: the height stays
// pending, and is stored once the indexer has them all.
func TestRealmUsageIndexerFewerTxsLeavesPending(t *testing.T) {
	f := newRealmUsageFixture(t, "rup-idx-behind")
	idx := newIndexerServer(t, f)
	idx.attach()
	setRealmUsageFlag(t, f.chainID, true)
	f.setResultsErr(errFakeRPC)
	idx.set(false, 1)
	f.setTxs(5, callTxs(t, 3, 3))

	f.sync(5, 5)
	f.drain()
	require.Equal(t, map[int64]string{5: database.RealmUsageBlockPending}, f.blockStatus())
	require.Zero(t, f.count(`SELECT COUNT(*) FROM realm_msgs WHERE chain_id = ?`))
	require.Equal(t, int64(1), f.participationRows(5))

	idx.set(false, 0)
	require.Equal(t, 1, f.repair())
	require.Equal(t, map[int64]string{5: database.RealmUsageBlockDone}, f.blockStatus())
	require.Equal(t, int64(3), f.count(`SELECT COUNT(*) FROM realm_msgs WHERE chain_id = ? AND source = 'indexer'`))

	// The node back: a replay of the height stores it from the node.
	f.setResultsErr(nil)
	require.NoError(t, f.db.Exec(`UPDATE realm_usage_blocks SET status = 'pending' WHERE chain_id = ?`, f.chainID).Error)
	require.Equal(t, 1, f.repair())
	require.Equal(t, []string{database.RealmUsageSourceNode}, f.sources())
	require.Equal(t, 2, idx.queryCount())
}

// TestRealmUsageIndexerOutageStopsRepair: with every node endpoint and the
// indexer down, the repair still sees the outage and ends the pass after
// realmUsageRepairOutageStreak heights.
func TestRealmUsageIndexerOutageStopsRepair(t *testing.T) {
	f := newRealmUsageFixture(t, "rup-idx-outage")
	idx := newIndexerServer(t, f)
	idx.attach()
	setRealmUsageFlag(t, f.chainID, true)
	f.setResultsErr(fmt.Errorf("down: %w", rpcpool.ErrAllEndpointsFailed))
	idx.set(true, 0)
	for h := int64(20); h < 28; h++ {
		f.setTxs(h, callTxs(t, 1, 1))
	}
	f.sync(20, 27)
	f.drain()
	before, beforeIdx := f.fake.calls.count("block_results"), idx.queryCount()

	require.Zero(t, f.repair())
	require.Equal(t, realmUsageRepairOutageStreak, f.fake.calls.count("block_results")-before)
	require.Equal(t, realmUsageRepairOutageStreak, idx.queryCount()-beforeIdx)
}

func TestNewRealmUsageIndexerNeedsAnEndpoint(t *testing.T) {
	require.Nil(t, newRealmUsageIndexer(nil))
	require.Nil(t, newRealmUsageIndexer([]string{""}))
	x := newRealmUsageIndexer([]string{"", "https://indexer.example/graphql/query"})
	require.NotNil(t, x)
	require.Equal(t, []string{"https://indexer.example/graphql/query"}, x.endpoints)
	require.Equal(t, "indexer.example", endpointHost(x.endpoints[0]))
	require.Equal(t, "tx-indexer", endpointHost("not a url"))
}

// TestRealmUsageIndexerAsksNothingWhenItCannotHelp: realm usage off, or a
// block at the indexer's limit (completeness cannot be checked): no query.
func TestRealmUsageIndexerAsksNothingWhenItCannotHelp(t *testing.T) {
	f := newRealmUsageFixture(t, "rup-idx-none")
	idx := newIndexerServer(t, f)
	idx.attach()
	x := f.runner.indexer
	txs := callTxs(t, 2, 1)

	_, err := x.block(context.Background(), 5, txs, func() bool { return false })
	require.ErrorIs(t, err, errRealmUsageInactive)

	big := make([]bfttypes.Tx, realmusage.IndexerMaxLimit)
	for i := range big {
		big[i] = txs[0]
	}
	_, err = x.block(context.Background(), 5, big, func() bool { return true })
	require.Error(t, err)
	require.Zero(t, idx.queryCount())
}

// TestRealmUsageIndexerErrorsHideTheURL: a configured URL may carry a key;
// no error text repeats it, and a redirect to another host is refused.
func TestRealmUsageIndexerErrorsHideTheURL(t *testing.T) {
	const secret = "s3cr3t-key"
	x := newRealmUsageIndexer([]string{"http://127.0.0.1:1/graphql?key=" + secret, "http://bad host/?key=" + secret})
	x.limiter = rate.NewLimiter(rate.Inf, 1)
	_, err := x.block(context.Background(), 5, callTxs(t, 1, 1), func() bool { return true })
	require.Error(t, err)
	require.NotContains(t, err.Error(), secret)

	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("redirect to another host followed")
	}))
	t.Cleanup(other.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(other.URL, "127.0.0.1", "localhost", 1)+"/graphql?key="+secret, http.StatusPermanentRedirect)
	}))
	t.Cleanup(redirect.Close)
	x = newRealmUsageIndexer([]string{redirect.URL + "/graphql"})
	x.limiter = rate.NewLimiter(rate.Inf, 1)
	_, err = x.block(context.Background(), 5, callTxs(t, 1, 1), func() bool { return true })
	require.ErrorContains(t, err, "redirect refused")
	require.NotContains(t, err.Error(), secret)
}

// TestRealmUsageIndexerNotAskedForABadNodeAnswer: block_results answers but
// does not match the block (another height): the height stays pending and
// the indexer is not asked, so the problem stays visible.
func TestRealmUsageIndexerNotAskedForABadNodeAnswer(t *testing.T) {
	f := newRealmUsageFixture(t, "rup-idx-badnode")
	idx := newIndexerServer(t, f)
	idx.attach()
	setRealmUsageFlag(t, f.chainID, true)
	f.setTxs(5, callTxs(t, 2, 1))
	f.mu.Lock()
	f.results[5] = blockResultsJSON(6, 2)
	f.mu.Unlock()

	f.sync(5, 5)
	f.drain()
	require.Equal(t, map[int64]string{5: database.RealmUsageBlockPending}, f.blockStatus())
	require.Equal(t, 1, f.fake.calls.count("block_results"))
	require.Zero(t, idx.queryCount())
}
