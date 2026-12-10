package rpcpool

import (
	"context"
	"sync"
	"time"

	rpcclient "github.com/gnolang/gno/tm2/pkg/bft/rpc/client"
	ctypes "github.com/gnolang/gno/tm2/pkg/bft/rpc/core/types"
	"github.com/gnolang/gno/tm2/pkg/bft/types"
)

// fakeConn is a stub rpcclient.Client whose Status and ABCIInfo behaviour is
// driven by the test. Every other method panics: nothing under test in this
// package calls them.
type fakeConn struct {
	endpoint string
	// statusErr, when non-nil, is what Status() returns.
	statusErr error
	// height and catchingUp are what a successful Status() reports in
	// SyncInfo. Zero values model a node at height 0 that is in sync, which
	// is all the tests that predate lag-aware probing need.
	height     int64
	catchingUp bool
	// network is the chain ID a successful Status() reports in NodeInfo.
	network string
	// blockAge is how old the latest block a successful Status() reports
	// is; zero means a block made just now.
	blockAge time.Duration
	// abciErr, when non-nil, is what ABCIInfo() returns.
	abciErr error
	// calls counts every ABCIInfo() invocation.
	calls *int
}

func (f *fakeConn) Status(_ context.Context, _ *int64) (*ctypes.ResultStatus, error) {
	if f.statusErr != nil {
		return nil, f.statusErr
	}
	status := &ctypes.ResultStatus{SyncInfo: ctypes.SyncInfo{
		LatestBlockHeight: f.height,
		CatchingUp:        f.catchingUp,
		LatestBlockTime:   time.Now().Add(-f.blockAge),
	}}
	status.NodeInfo.Network = f.network
	return status, nil
}

func (f *fakeConn) ABCIInfo(_ context.Context) (*ctypes.ResultABCIInfo, error) {
	if f.calls != nil {
		*f.calls++
	}
	if f.abciErr != nil {
		return nil, f.abciErr
	}
	return &ctypes.ResultABCIInfo{}, nil
}

func (f *fakeConn) ABCIQuery(_ context.Context, path string, data []byte) (*ctypes.ResultABCIQuery, error) {
	panic("not implemented")
}

func (f *fakeConn) ABCIQueryWithOptions(_ context.Context, path string, data []byte, opts rpcclient.ABCIQueryOptions) (*ctypes.ResultABCIQuery, error) {
	panic("not implemented")
}
func (f *fakeConn) BroadcastTxCommit(_ context.Context, tx types.Tx) (*ctypes.ResultBroadcastTxCommit, error) {
	panic("not implemented")
}
func (f *fakeConn) BroadcastTxAsync(_ context.Context, tx types.Tx) (*ctypes.ResultBroadcastTx, error) {
	panic("not implemented")
}
func (f *fakeConn) BroadcastTxSync(_ context.Context, tx types.Tx) (*ctypes.ResultBroadcastTx, error) {
	panic("not implemented")
}
func (f *fakeConn) Genesis(_ context.Context) (*ctypes.ResultGenesis, error) {
	panic("not implemented")
}
func (f *fakeConn) BlockchainInfo(_ context.Context, minHeight, maxHeight int64) (*ctypes.ResultBlockchainInfo, error) {
	panic("not implemented")
}
func (f *fakeConn) Block(_ context.Context, height *int64) (*ctypes.ResultBlock, error) {
	panic("not implemented")
}
func (f *fakeConn) BlockResults(_ context.Context, height *int64) (*ctypes.ResultBlockResults, error) {
	panic("not implemented")
}
func (f *fakeConn) Commit(_ context.Context, height *int64) (*ctypes.ResultCommit, error) {
	panic("not implemented")
}
func (f *fakeConn) Tx(_ context.Context, hash []byte) (*ctypes.ResultTx, error) {
	panic("not implemented")
}
func (f *fakeConn) Validators(_ context.Context, height *int64) (*ctypes.ResultValidators, error) {
	panic("not implemented")
}
func (f *fakeConn) NetInfo(_ context.Context) (*ctypes.ResultNetInfo, error) {
	panic("not implemented")
}
func (f *fakeConn) DumpConsensusState(_ context.Context) (*ctypes.ResultDumpConsensusState, error) {
	panic("not implemented")
}
func (f *fakeConn) ConsensusState(_ context.Context) (*ctypes.ResultConsensusState, error) {
	panic("not implemented")
}
func (f *fakeConn) ConsensusParams(_ context.Context, height *int64) (*ctypes.ResultConsensusParams, error) {
	panic("not implemented")
}
func (f *fakeConn) Health(_ context.Context) (*ctypes.ResultHealth, error) { panic("not implemented") }
func (f *fakeConn) UnconfirmedTxs(_ context.Context, limit int) (*ctypes.ResultUnconfirmedTxs, error) {
	panic("not implemented")
}
func (f *fakeConn) NumUnconfirmedTxs(_ context.Context) (*ctypes.ResultUnconfirmedTxs, error) {
	panic("not implemented")
}

// fakeDialerFrom builds a Dialer serving the given per-endpoint stubs.
func fakeDialerFrom(conns map[string]*fakeConn) Dialer {
	return func(endpoint string) (rpcclient.Client, error) {
		c, ok := conns[endpoint]
		if !ok {
			panic("test asked for an unknown endpoint: " + endpoint)
		}
		return c, nil
	}
}

// flappingConn is a stub rpcclient.Client whose ABCIInfo verdict can flip
// between failing and succeeding mid-test, and whose next call can be
// parked mid-flight so a test can control interleaving between two
// concurrent callers. Every method it does not override panics, via the
// embedded fakeConn.
//
// A parked call reports whatever recovered says at release time, not at
// invocation time — deliberately: it models a real in-flight RPC, whose
// answer reflects the endpoint's condition at the moment the network round
// trip actually completes, not at the moment the request was sent. This
// lets a single gate serve both directions: a call parked while the
// endpoint is down and released after it recovers observes success: a call
// parked while it is up and released after it fails observes failure.
type flappingConn struct {
	*fakeConn

	mu        sync.Mutex
	recovered bool
	// entered/release are set together by arm(). entered is a one-shot
	// marker: the next ABCIInfo call closes it as soon as it is invoked
	// and nils it out, so later calls proceed straight through. release is
	// left in place so releaseGate, called after that one call has already
	// consumed entered, can still find and close the same channel that
	// call is blocked on.
	entered chan struct{}
	release chan struct{}
}

// arm makes the next ABCIInfo call block after entering, and returns the
// channel that closes once that call is parked inside the block.
func (f *flappingConn) arm() (entered chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entered = make(chan struct{})
	f.release = make(chan struct{})
	return f.entered
}

// releaseGate unblocks the call parked by arm().
func (f *flappingConn) releaseGate() {
	f.mu.Lock()
	release := f.release
	f.mu.Unlock()
	if release != nil {
		close(release)
	}
}

// recover flips the endpoint to succeeding.
func (f *flappingConn) recover() {
	f.mu.Lock()
	f.recovered = true
	f.mu.Unlock()
}

// fail flips the endpoint to failing — recover's inverse, for modeling an
// endpoint that goes down after having been healthy.
func (f *flappingConn) fail() {
	f.mu.Lock()
	f.recovered = false
	f.mu.Unlock()
}

func (f *flappingConn) ABCIInfo(_ context.Context) (*ctypes.ResultABCIInfo, error) {
	f.mu.Lock()
	entered, release := f.entered, f.release
	f.entered = nil
	f.mu.Unlock()

	if entered != nil {
		close(entered)
		<-release
	}

	f.mu.Lock()
	recovered := f.recovered
	f.mu.Unlock()

	if recovered {
		return &ctypes.ResultABCIInfo{}, nil
	}
	return nil, errDown
}
