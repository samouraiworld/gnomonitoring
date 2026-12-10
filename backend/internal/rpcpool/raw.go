package rpcpool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	rpcclient "github.com/gnolang/gno/tm2/pkg/bft/rpc/client"
	rpchttp "github.com/gnolang/gno/tm2/pkg/bft/rpc/lib/client/http"
	rpctypes "github.com/gnolang/gno/tm2/pkg/bft/rpc/lib/types"
)

// rawCallTimeout bounds one raw call, as gno's typed client bounds its own
// calls (60s, its default request timeout).
const rawCallTimeout = 60 * time.Second

// rawMaxResponseBytes caps the body of a raw call: a /block_results answer
// from an untrusted endpoint must not exhaust memory. A gno block is far
// smaller than this.
const rawMaxResponseBytes = 64 << 20

// ErrRawCallUnsupported is returned by BlockResultsRaw when the endpoint's
// client cannot return a raw JSON-RPC result (a client built by a custom
// Dialer that does not implement RawCaller). It is not an endpoint error: the
// pool does not rotate on it.
var ErrRawCallUnsupported = errors.New("rpcpool: endpoint client does not support raw calls")

// RawCaller is implemented by endpoint clients that can return the raw JSON
// "result" of a JSON-RPC call, without amino decoding.
type RawCaller interface {
	RawCall(ctx context.Context, method string, params map[string]any) (json.RawMessage, error)
}

// httpConn is the endpoint client built by defaultDialer: gno's typed
// client, as before, plus a separate raw caller whose responses are capped
// at rawMaxResponseBytes.
type httpConn struct {
	*rpcclient.RPCClient
	caller *rpchttp.Client
}

func dialHTTP(endpoint string) (rpcclient.Client, error) {
	typed, err := rpcclient.NewHTTPClient(endpoint)
	if err != nil {
		return nil, err
	}
	caller, err := rpchttp.NewClient(endpoint, rpchttp.WithMaxResponseBytes(rawMaxResponseBytes))
	if err != nil {
		return nil, err
	}
	return &httpConn{RPCClient: typed, caller: caller}, nil
}

// RawCall sends one JSON-RPC request and returns its raw result.
func (c *httpConn) RawCall(ctx context.Context, method string, params map[string]any) (json.RawMessage, error) {
	req, err := rpctypes.MapToRequest(rpctypes.JSONRPCStringID(fmt.Sprintf("raw-%d", time.Now().UnixNano())), method, params)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, rawCallTimeout)
	defer cancel()
	resp, err := c.caller.SendRequest(ctx, req)
	if err != nil {
		// Same wording as gno's typed client, so isEndpointError classifies
		// both paths alike.
		return nil, fmt.Errorf("unable to call RPC method %s, %w", method, err)
	}
	if resp.Error != nil {
		return nil, resp.Error
	}
	if len(resp.Result) == 0 {
		return nil, fmt.Errorf("RPC method %s: empty result", method)
	}
	return resp.Result, nil
}

// BlockResultsRaw returns the raw JSON "result" of /block_results at height.
// The events are left undecoded, so an event type this binary does not know
// cannot fail the call.
//
// It is a quiet call (see callQuiet): it tries the endpoints from the active
// one on, but never moves the active endpoint and never reports an outage,
// so realm usage, a secondary feature, cannot switch the endpoint
// participation reads from or raise a false "every RPC endpoint is down"
// alert (a public node may refuse block_results more often than block).
func (c *Client) BlockResultsRaw(ctx context.Context, height int64) (json.RawMessage, error) {
	var result json.RawMessage
	err := c.callQuiet(ctx, func(conn rpcclient.Client) error {
		raw, ok := conn.(RawCaller)
		if !ok {
			return ErrRawCallUnsupported
		}
		var e error
		result, e = raw.RawCall(ctx, "block_results", map[string]any{"height": height})
		return e
	})
	return result, err
}

// callQuiet runs fn against the active endpoint and, on an endpoint-level
// failure, against the next ones in priority order, at most once each. Unlike
// call, it changes no pool state and notifies no observer. It stops when ctx
// ends.
func (c *Client) callQuiet(ctx context.Context, fn func(rpcclient.Client) error) error {
	c.mu.Lock()
	n := len(c.endpoints)
	start := c.activeIdx
	c.mu.Unlock()
	if n == 0 {
		return ErrNoEndpoints
	}
	var firstErr error
	for attempt := 0; attempt < n; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		idx := (start + attempt) % n
		c.mu.Lock()
		conn, err := c.connAt(idx)
		c.mu.Unlock()
		if err == nil {
			if err = fn(conn); err == nil {
				return nil
			}
			if !isEndpointError(err) {
				return err
			}
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return fmt.Errorf("%w: %d tried, first error: %w", ErrAllEndpointsFailed, n, firstErr)
}
