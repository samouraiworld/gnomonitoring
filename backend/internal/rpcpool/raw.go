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

// httpConn is the endpoint client built by defaultDialer: gno's typed client
// and the raw caller share one HTTP transport.
type httpConn struct {
	*rpcclient.RPCClient
	caller *rpchttp.Client
}

func dialHTTP(endpoint string) (rpcclient.Client, error) {
	caller, err := rpchttp.NewClient(endpoint)
	if err != nil {
		return nil, err
	}
	return &httpConn{RPCClient: rpcclient.NewRPCClient(caller), caller: caller}, nil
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

// BlockResultsRaw returns the raw JSON "result" of /block_results at height,
// with the pool's failover. The events are left undecoded, so an event type
// this binary does not know cannot fail the call.
func (c *Client) BlockResultsRaw(ctx context.Context, height int64) (json.RawMessage, error) {
	var result json.RawMessage
	err := c.call(func(conn rpcclient.Client) error {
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
