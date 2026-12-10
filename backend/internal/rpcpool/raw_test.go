package rpcpool

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	rpcclient "github.com/gnolang/gno/tm2/pkg/bft/rpc/client"
)

// rawServer answers every JSON-RPC request with body, after recording the
// method and params it got.
func rawServer(t *testing.T, status int, body func(id json.RawMessage) string, hits *atomic.Int32, seen *atomic.Value) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		bz, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.Unmarshal(bz, &req)
		if seen != nil {
			seen.Store(req.Method + " " + string(req.Params))
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body(req.ID))
	}))
	t.Cleanup(srv.Close)
	return srv
}

const rawResult = `{"height":"42","results":{"deliver_tx":[{"ResponseBase":{"Error":null,"Events":[{"@type":"/tm.NewEventTypeFromTheFuture","x":1}]}}]}}`

func TestBlockResultsRaw_FailsOverAndKeepsResultRaw(t *testing.T) {
	var downHits, upHits atomic.Int32
	var seen atomic.Value
	down := rawServer(t, http.StatusBadGateway, func(json.RawMessage) string { return "bad gateway" }, &downHits, nil)
	up := rawServer(t, http.StatusOK, func(id json.RawMessage) string {
		return `{"jsonrpc":"2.0","id":` + string(id) + `,"result":` + rawResult + `}`
	}, &upHits, &seen)

	pool := New([]string{down.URL, up.URL})
	got, err := pool.BlockResultsRaw(context.Background(), 42)
	if err != nil {
		t.Fatalf("BlockResultsRaw: %v", err)
	}
	if string(got) != rawResult {
		t.Fatalf("result changed:\n got %s\nwant %s", got, rawResult)
	}
	if downHits.Load() != 1 || upHits.Load() != 1 {
		t.Fatalf("hits: down %d, up %d; want 1 and 1", downHits.Load(), upHits.Load())
	}
	if s, _ := seen.Load().(string); s != `block_results {"height":"42"}` {
		t.Fatalf("request: %q", s)
	}
	// A quiet call: the active endpoint does not move.
	if pool.ActiveEndpoint() != down.URL {
		t.Fatalf("active endpoint %s, want %s", pool.ActiveEndpoint(), down.URL)
	}
}

func TestBlockResultsRaw_ChainErrorDoesNotRotate(t *testing.T) {
	var firstHits, secondHits atomic.Int32
	first := rawServer(t, http.StatusOK, func(id json.RawMessage) string {
		return `{"jsonrpc":"2.0","id":` + string(id) + `,"error":{"code":-32603,"message":"Internal error","data":"height 99 must be less than or equal to the current blockchain height 42"}}`
	}, &firstHits, nil)
	second := rawServer(t, http.StatusOK, func(json.RawMessage) string { return "{}" }, &secondHits, nil)

	pool := New([]string{first.URL, second.URL})
	if _, err := pool.BlockResultsRaw(context.Background(), 99); err == nil {
		t.Fatal("want the chain error")
	}
	if firstHits.Load() != 1 || secondHits.Load() != 0 {
		t.Fatalf("hits: first %d, second %d; want 1 and 0", firstHits.Load(), secondHits.Load())
	}
}

// TestBlockResultsRaw_AllDownIsQuiet: realm usage failing on every endpoint
// never reports an outage to the observer.
func TestBlockResultsRaw_AllDownIsQuiet(t *testing.T) {
	var hits atomic.Int32
	down := rawServer(t, http.StatusBadGateway, func(json.RawMessage) string { return "bad gateway" }, &hits, nil)
	var events atomic.Int32
	pool := New([]string{down.URL}, WithObserver(func(Event, string, error) { events.Add(1) }))
	_, err := pool.BlockResultsRaw(context.Background(), 1)
	if !errors.Is(err, ErrAllEndpointsFailed) {
		t.Fatalf("err = %v, want ErrAllEndpointsFailed", err)
	}
	if events.Load() != 0 {
		t.Fatalf("observer got %d events, want 0", events.Load())
	}
}

func TestBlockResultsRaw_UnsupportedClient(t *testing.T) {
	pool := New([]string{"http://unused"}, WithDialer(func(string) (rpcclient.Client, error) {
		return &fakeConn{}, nil
	}))
	if _, err := pool.BlockResultsRaw(context.Background(), 1); !errors.Is(err, ErrRawCallUnsupported) {
		t.Fatalf("err = %v, want ErrRawCallUnsupported", err)
	}
}
