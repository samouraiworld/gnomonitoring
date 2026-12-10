package gnovalidator

import (
	"context"
	"errors"

	rpcclient "github.com/gnolang/gno/tm2/pkg/bft/rpc/client"
	ctypes "github.com/gnolang/gno/tm2/pkg/bft/rpc/core/types"
	"github.com/gnolang/gno/tm2/pkg/bft/types"
)

// fakeRPCClient implements rpcclient.Client, stubbing only Block (the sole
// method exercised by fetchBlockParticipation/BackfillHeights). Every other
// method panics if called, since nothing under test should call them.
type fakeRPCClient struct {
	// blockFunc is called for every Block(height) invocation; the test
	// controls success/failure/attempt-counting through it.
	blockFunc func(height int64) (*ctypes.ResultBlock, error)
	// statusFunc, when set, serves Status(); otherwise Status panics.
	statusFunc func() (*ctypes.ResultStatus, error)
}

func (f *fakeRPCClient) Block(_ context.Context, height *int64) (*ctypes.ResultBlock, error) {
	return f.blockFunc(*height)
}

func (f *fakeRPCClient) ABCIInfo(_ context.Context) (*ctypes.ResultABCIInfo, error) {
	panic("not implemented")
}
func (f *fakeRPCClient) ABCIQuery(_ context.Context, path string, data []byte) (*ctypes.ResultABCIQuery, error) {
	panic("not implemented")
}

func (f *fakeRPCClient) ABCIQueryWithOptions(_ context.Context, path string, data []byte, opts rpcclient.ABCIQueryOptions) (*ctypes.ResultABCIQuery, error) {
	panic("not implemented")
}
func (f *fakeRPCClient) BroadcastTxCommit(_ context.Context, tx types.Tx) (*ctypes.ResultBroadcastTxCommit, error) {
	panic("not implemented")
}
func (f *fakeRPCClient) BroadcastTxAsync(_ context.Context, tx types.Tx) (*ctypes.ResultBroadcastTx, error) {
	panic("not implemented")
}
func (f *fakeRPCClient) BroadcastTxSync(_ context.Context, tx types.Tx) (*ctypes.ResultBroadcastTx, error) {
	panic("not implemented")
}
func (f *fakeRPCClient) Genesis(_ context.Context) (*ctypes.ResultGenesis, error) {
	panic("not implemented")
}
func (f *fakeRPCClient) BlockchainInfo(_ context.Context, minHeight, maxHeight int64) (*ctypes.ResultBlockchainInfo, error) {
	panic("not implemented")
}
func (f *fakeRPCClient) Status(_ context.Context, _ *int64) (*ctypes.ResultStatus, error) {
	if f.statusFunc == nil {
		panic("not implemented")
	}
	return f.statusFunc()
}
func (f *fakeRPCClient) NetInfo(_ context.Context) (*ctypes.ResultNetInfo, error) {
	panic("not implemented")
}
func (f *fakeRPCClient) DumpConsensusState(_ context.Context) (*ctypes.ResultDumpConsensusState, error) {
	panic("not implemented")
}
func (f *fakeRPCClient) ConsensusState(_ context.Context) (*ctypes.ResultConsensusState, error) {
	panic("not implemented")
}
func (f *fakeRPCClient) ConsensusParams(_ context.Context, height *int64) (*ctypes.ResultConsensusParams, error) {
	panic("not implemented")
}
func (f *fakeRPCClient) Health(_ context.Context) (*ctypes.ResultHealth, error) {
	panic("not implemented")
}
func (f *fakeRPCClient) UnconfirmedTxs(_ context.Context, limit int) (*ctypes.ResultUnconfirmedTxs, error) {
	panic("not implemented")
}
func (f *fakeRPCClient) NumUnconfirmedTxs(_ context.Context) (*ctypes.ResultUnconfirmedTxs, error) {
	panic("not implemented")
}
func (f *fakeRPCClient) Tx(_ context.Context, hash []byte) (*ctypes.ResultTx, error) {
	panic("not implemented")
}
func (f *fakeRPCClient) Validators(_ context.Context, height *int64) (*ctypes.ResultValidators, error) {
	panic("not implemented")
}
func (f *fakeRPCClient) BlockResults(_ context.Context, height *int64) (*ctypes.ResultBlockResults, error) {
	panic("not implemented")
}
func (f *fakeRPCClient) Commit(_ context.Context, height *int64) (*ctypes.ResultCommit, error) {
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
