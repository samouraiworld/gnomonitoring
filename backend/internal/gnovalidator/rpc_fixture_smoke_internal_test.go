package gnovalidator

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/samouraiworld/gnomonitoring/backend/internal/chainquery"
	"github.com/samouraiworld/gnomonitoring/backend/internal/rpcpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The fixtures in testdata are raw JSON-RPC answers captured from the public
// gnoland-1 RPC (https://rpc.gno.land) on 2026-12-10, while it reported
// build_version v1.8.1. They pin the wire format the backend decodes, so a
// gno dependency bump that changes how status or block results are decoded
// fails here instead of in production.
var rpcFixtures = map[string]string{
	"status": "gnoland1_v1.8.1_status.json",
	"block":  "gnoland1_v1.8.1_block_2183589.json",
}

// newFixtureRPCServer answers JSON-RPC calls from the fixtures above, echoing
// the request id as the gno HTTP client requires.
func newFixtureRPCServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		name, ok := rpcFixtures[req.Method]
		if !ok {
			http.Error(w, "no fixture for method "+req.Method, http.StatusNotFound)
			return
		}
		raw, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		var resp map[string]json.RawMessage
		if err := json.Unmarshal(raw, &resp); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		resp["id"] = req.ID
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRPCFixtureSmoke_StatusAndBlockDecode(t *testing.T) {
	srv := newFixtureRPCServer(t)
	client := chainquery.Client{RPCClient: rpcpool.New([]string{srv.URL})}

	height, err := client.LatestBlockHeight()
	require.NoError(t, err)
	assert.Equal(t, int64(2183716), height)

	fb, ok := fetchBlockParticipation(client, 2183589)
	require.True(t, ok, "fetchBlockParticipation must decode the fixture block")

	assert.Equal(t, "g15t7f9q6km3ldt885duwl8xu5dncs98528amk4f", fb.ProposerAddr)
	assert.True(t, fb.HasTx, "the fixture block carries one transaction")
	assert.Equal(t, time.Date(2026, 12, 10, 14, 48, 33, 72914245, time.UTC), fb.Time.UTC())
	require.Len(t, fb.PrecommitAddrs, 17)
	assert.Equal(t, "g1rcl38epnygyxvq2ey068uxdcnptqmzk2wnmvx8", fb.PrecommitAddrs[0])
	// Every precommit in the fixture voted for the committed block, so all of
	// them count toward signing latency.
	require.Len(t, fb.Precommits, 17)
	assert.Equal(t, time.Date(2026, 12, 10, 14, 48, 33, 84837098, time.UTC), fb.Precommits[0].Timestamp.UTC())
}
