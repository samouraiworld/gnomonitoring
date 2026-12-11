package gnovalidator

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	rpcclient "github.com/gnolang/gno/tm2/pkg/bft/rpc/client"
	ctypes "github.com/gnolang/gno/tm2/pkg/bft/rpc/core/types"
	"github.com/gnolang/gno/tm2/pkg/bft/types"
)

// fakeRPCClient implements rpcclient.Client, stubbing only Block (the sole
// method exercised by fetchBlockParticipation/BackfillHeights). Every other
// method panics if called, since nothing under test should call them.
// Every call, including one that panics, is counted in calls under its RPC
// method name ("block", "status", ...), so a test can assert the RPC budget.
type fakeRPCClient struct {
	// blockFunc is called for every Block(height) invocation; the test
	// controls success/failure/attempt-counting through it.
	blockFunc func(height int64) (*ctypes.ResultBlock, error)
	// statusFunc, when set, serves Status(); otherwise Status panics.
	statusFunc func() (*ctypes.ResultStatus, error)
	// blockResultsFunc, when set, serves BlockResultsRaw (the raw
	// /block_results the realm usage worker reads); otherwise it panics.
	blockResultsFunc func(height int64) ([]byte, error)

	calls rpcCallCounter
}

// rpcCallCounter counts RPC calls per method, and block calls per height. It
// is safe for concurrent use (the parallel backfill calls from 20 workers).
type rpcCallCounter struct {
	mu           sync.Mutex
	byMethod     map[string]int
	blockHeights map[int64]int
}

func (c *rpcCallCounter) record(method string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byMethod == nil {
		c.byMethod = map[string]int{}
	}
	c.byMethod[method]++
}

func (c *rpcCallCounter) recordBlock(height int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.blockHeights == nil {
		c.blockHeights = map[int64]int{}
	}
	c.blockHeights[height]++
}

// count returns the number of calls to method.
func (c *rpcCallCounter) count(method string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.byMethod[method]
}

// blockCalls returns the number of block calls for height.
func (c *rpcCallCounter) blockCalls(height int64) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.blockHeights[height]
}

func (f *fakeRPCClient) Block(_ context.Context, height *int64) (*ctypes.ResultBlock, error) {
	f.calls.record("block")
	f.calls.recordBlock(*height)
	return f.blockFunc(*height)
}

// BlockResultsRaw is the raw /block_results call chainquery.Client makes
// through the RPC pool. Counted as "block_results".
func (f *fakeRPCClient) BlockResultsRaw(_ context.Context, height int64) (json.RawMessage, error) {
	f.calls.record("block_results")
	if f.blockResultsFunc == nil {
		panic("not implemented")
	}
	return f.blockResultsFunc(height)
}

func (f *fakeRPCClient) ABCIInfo(_ context.Context) (*ctypes.ResultABCIInfo, error) {
	f.calls.record("abci_info")
	panic("not implemented")
}
func (f *fakeRPCClient) ABCIQuery(_ context.Context, path string, data []byte) (*ctypes.ResultABCIQuery, error) {
	f.calls.record("abci_query")
	panic("not implemented")
}

func (f *fakeRPCClient) ABCIQueryWithOptions(_ context.Context, path string, data []byte, opts rpcclient.ABCIQueryOptions) (*ctypes.ResultABCIQuery, error) {
	f.calls.record("abci_query")
	panic("not implemented")
}
func (f *fakeRPCClient) BroadcastTxCommit(_ context.Context, tx types.Tx) (*ctypes.ResultBroadcastTxCommit, error) {
	f.calls.record("broadcast_tx_commit")
	panic("not implemented")
}
func (f *fakeRPCClient) BroadcastTxAsync(_ context.Context, tx types.Tx) (*ctypes.ResultBroadcastTx, error) {
	f.calls.record("broadcast_tx_async")
	panic("not implemented")
}
func (f *fakeRPCClient) BroadcastTxSync(_ context.Context, tx types.Tx) (*ctypes.ResultBroadcastTx, error) {
	f.calls.record("broadcast_tx_sync")
	panic("not implemented")
}
func (f *fakeRPCClient) Genesis(_ context.Context) (*ctypes.ResultGenesis, error) {
	f.calls.record("genesis")
	panic("not implemented")
}
func (f *fakeRPCClient) BlockchainInfo(_ context.Context, minHeight, maxHeight int64) (*ctypes.ResultBlockchainInfo, error) {
	f.calls.record("blockchain")
	panic("not implemented")
}
func (f *fakeRPCClient) Status(_ context.Context, _ *int64) (*ctypes.ResultStatus, error) {
	f.calls.record("status")
	if f.statusFunc == nil {
		panic("not implemented")
	}
	return f.statusFunc()
}
func (f *fakeRPCClient) NetInfo(_ context.Context) (*ctypes.ResultNetInfo, error) {
	f.calls.record("net_info")
	panic("not implemented")
}
func (f *fakeRPCClient) DumpConsensusState(_ context.Context) (*ctypes.ResultDumpConsensusState, error) {
	f.calls.record("dump_consensus_state")
	panic("not implemented")
}
func (f *fakeRPCClient) ConsensusState(_ context.Context) (*ctypes.ResultConsensusState, error) {
	f.calls.record("consensus_state")
	panic("not implemented")
}
func (f *fakeRPCClient) ConsensusParams(_ context.Context, height *int64) (*ctypes.ResultConsensusParams, error) {
	f.calls.record("consensus_params")
	panic("not implemented")
}
func (f *fakeRPCClient) Health(_ context.Context) (*ctypes.ResultHealth, error) {
	f.calls.record("health")
	panic("not implemented")
}
func (f *fakeRPCClient) UnconfirmedTxs(_ context.Context, limit int) (*ctypes.ResultUnconfirmedTxs, error) {
	f.calls.record("unconfirmed_txs")
	panic("not implemented")
}
func (f *fakeRPCClient) NumUnconfirmedTxs(_ context.Context) (*ctypes.ResultUnconfirmedTxs, error) {
	f.calls.record("num_unconfirmed_txs")
	panic("not implemented")
}
func (f *fakeRPCClient) Tx(_ context.Context, hash []byte) (*ctypes.ResultTx, error) {
	f.calls.record("tx")
	panic("not implemented")
}
func (f *fakeRPCClient) Validators(_ context.Context, height *int64) (*ctypes.ResultValidators, error) {
	f.calls.record("validators")
	panic("not implemented")
}
func (f *fakeRPCClient) BlockResults(_ context.Context, height *int64) (*ctypes.ResultBlockResults, error) {
	f.calls.record("block_results")
	panic("not implemented")
}
func (f *fakeRPCClient) Commit(_ context.Context, height *int64) (*ctypes.ResultCommit, error) {
	f.calls.record("commit")
	panic("not implemented")
}

var errFakeRPC = errors.New("fake rpc failure")

// minimalValidBlock returns a block that passes fetchBlockParticipation's
// nil-checks, with the given precommit addresses (all non-null/signed).
func minimalValidBlock(height int64, precommitAddrs ...types.Address) *ctypes.ResultBlock {
	precommits := make([]*types.CommitSig, 0, len(precommitAddrs))
	for _, a := range precommitAddrs {
		cs := types.CommitSig(types.Vote{ValidatorAddress: a})
		precommits = append(precommits, &cs)
	}
	return &ctypes.ResultBlock{
		Block: &types.Block{
			Header: types.Header{
				Height: height,
			},
			LastCommit: &types.Commit{
				Precommits: precommits,
			},
		},
	}
}
