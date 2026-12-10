package rpcpool

import (
	"context"

	rpcclient "github.com/gnolang/gno/tm2/pkg/bft/rpc/client"
	ctypes "github.com/gnolang/gno/tm2/pkg/bft/rpc/core/types"
	"github.com/gnolang/gno/tm2/pkg/bft/types"
)

// ABCIQuery implements rpcclient.Client.
func (c *Client) ABCIQuery(ctx context.Context, path string, data []byte) (*ctypes.ResultABCIQuery, error) {
	var result *ctypes.ResultABCIQuery
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.ABCIQuery(ctx, path, data)
		return e
	})
	return result, err
}

// ABCIQueryWithOptions implements rpcclient.Client.
func (c *Client) ABCIQueryWithOptions(ctx context.Context, path string, data []byte, opts rpcclient.ABCIQueryOptions) (*ctypes.ResultABCIQuery, error) {
	var result *ctypes.ResultABCIQuery
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.ABCIQueryWithOptions(ctx, path, data, opts)
		return e
	})
	return result, err
}

// BroadcastTxCommit implements rpcclient.Client.
func (c *Client) BroadcastTxCommit(ctx context.Context, tx types.Tx) (*ctypes.ResultBroadcastTxCommit, error) {
	var result *ctypes.ResultBroadcastTxCommit
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.BroadcastTxCommit(ctx, tx)
		return e
	})
	return result, err
}

// BroadcastTxAsync implements rpcclient.Client.
func (c *Client) BroadcastTxAsync(ctx context.Context, tx types.Tx) (*ctypes.ResultBroadcastTx, error) {
	var result *ctypes.ResultBroadcastTx
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.BroadcastTxAsync(ctx, tx)
		return e
	})
	return result, err
}

// BroadcastTxSync implements rpcclient.Client.
func (c *Client) BroadcastTxSync(ctx context.Context, tx types.Tx) (*ctypes.ResultBroadcastTx, error) {
	var result *ctypes.ResultBroadcastTx
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.BroadcastTxSync(ctx, tx)
		return e
	})
	return result, err
}

// UnconfirmedTxs implements rpcclient.Client.
func (c *Client) UnconfirmedTxs(ctx context.Context, limit int) (*ctypes.ResultUnconfirmedTxs, error) {
	var result *ctypes.ResultUnconfirmedTxs
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.UnconfirmedTxs(ctx, limit)
		return e
	})
	return result, err
}

// NumUnconfirmedTxs implements rpcclient.Client.
func (c *Client) NumUnconfirmedTxs(ctx context.Context) (*ctypes.ResultUnconfirmedTxs, error) {
	var result *ctypes.ResultUnconfirmedTxs
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.NumUnconfirmedTxs(ctx)
		return e
	})
	return result, err
}

// NetInfo implements rpcclient.Client.
func (c *Client) NetInfo(ctx context.Context) (*ctypes.ResultNetInfo, error) {
	var result *ctypes.ResultNetInfo
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.NetInfo(ctx)
		return e
	})
	return result, err
}

// DumpConsensusState implements rpcclient.Client.
func (c *Client) DumpConsensusState(ctx context.Context) (*ctypes.ResultDumpConsensusState, error) {
	var result *ctypes.ResultDumpConsensusState
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.DumpConsensusState(ctx)
		return e
	})
	return result, err
}

// ConsensusState implements rpcclient.Client.
func (c *Client) ConsensusState(ctx context.Context) (*ctypes.ResultConsensusState, error) {
	var result *ctypes.ResultConsensusState
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.ConsensusState(ctx)
		return e
	})
	return result, err
}

// ConsensusParams implements rpcclient.Client.
func (c *Client) ConsensusParams(ctx context.Context, height *int64) (*ctypes.ResultConsensusParams, error) {
	var result *ctypes.ResultConsensusParams
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.ConsensusParams(ctx, height)
		return e
	})
	return result, err
}

// Health implements rpcclient.Client.
func (c *Client) Health(ctx context.Context) (*ctypes.ResultHealth, error) {
	var result *ctypes.ResultHealth
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.Health(ctx)
		return e
	})
	return result, err
}

// BlockchainInfo implements rpcclient.Client.
func (c *Client) BlockchainInfo(ctx context.Context, minHeight, maxHeight int64) (*ctypes.ResultBlockchainInfo, error) {
	var result *ctypes.ResultBlockchainInfo
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.BlockchainInfo(ctx, minHeight, maxHeight)
		return e
	})
	return result, err
}

// Genesis implements rpcclient.Client.
func (c *Client) Genesis(ctx context.Context) (*ctypes.ResultGenesis, error) {
	var result *ctypes.ResultGenesis
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.Genesis(ctx)
		return e
	})
	return result, err
}

// Block implements rpcclient.Client.
func (c *Client) Block(ctx context.Context, height *int64) (*ctypes.ResultBlock, error) {
	var result *ctypes.ResultBlock
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.Block(ctx, height)
		return e
	})
	return result, err
}

// BlockResults implements rpcclient.Client.
func (c *Client) BlockResults(ctx context.Context, height *int64) (*ctypes.ResultBlockResults, error) {
	var result *ctypes.ResultBlockResults
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.BlockResults(ctx, height)
		return e
	})
	return result, err
}

// Commit implements rpcclient.Client.
func (c *Client) Commit(ctx context.Context, height *int64) (*ctypes.ResultCommit, error) {
	var result *ctypes.ResultCommit
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.Commit(ctx, height)
		return e
	})
	return result, err
}

// Tx implements rpcclient.Client.
func (c *Client) Tx(ctx context.Context, hash []byte) (*ctypes.ResultTx, error) {
	var result *ctypes.ResultTx
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.Tx(ctx, hash)
		return e
	})
	return result, err
}

// Validators implements rpcclient.Client.
func (c *Client) Validators(ctx context.Context, height *int64) (*ctypes.ResultValidators, error) {
	var result *ctypes.ResultValidators
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.Validators(ctx, height)
		return e
	})
	return result, err
}
