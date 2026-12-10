package rpcpool

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	rpcclient "github.com/gnolang/gno/tm2/pkg/bft/rpc/client"
	ctypes "github.com/gnolang/gno/tm2/pkg/bft/rpc/core/types"
)

// Event describes a pool state transition reported to an Observer.
type Event int

const (
	// EventRotated: a call failed on the active endpoint and succeeded on a
	// different one. The pool is serving requests normally again.
	EventRotated Event = iota
	// EventAllDown: a call was attempted against every endpoint and all of
	// them failed. Emitted once per outage, not once per call.
	EventAllDown
	// EventRecovered: a call succeeded after a previous EventAllDown.
	EventRecovered
)

func (e Event) String() string {
	switch e {
	case EventRotated:
		return "rotated"
	case EventAllDown:
		return "all_down"
	case EventRecovered:
		return "recovered"
	default:
		return "unknown"
	}
}

// Observer is notified of pool state transitions. It runs synchronously on
// the calling goroutine and must not block or call back into the pool.
type Observer func(ev Event, endpoint string, err error)

// Dialer builds an RPC client for endpoint. Overridden in tests.
type Dialer func(endpoint string) (rpcclient.Client, error)

func defaultDialer(endpoint string) (rpcclient.Client, error) {
	return rpcclient.NewHTTPClient(endpoint)
}

// Option configures a Client at construction time.
type Option func(*Client)

// WithDialer overrides how endpoints are turned into RPC clients.
func WithDialer(d Dialer) Option { return func(c *Client) { c.dial = d } }

// WithObserver registers a state-transition callback.
func WithObserver(o Observer) Option { return func(c *Client) { c.obs = o } }

// DefaultMaxLagBlocks is the lag threshold used when no WithMaxLag provider
// is set, or when it returns a non-positive value.
const DefaultMaxLagBlocks int64 = 10

// WithMaxLag sets how many blocks an endpoint may trail the most advanced
// endpoint before the health probe treats it as unhealthy. The provider is
// called on every probe, so a caller can back it with a live admin setting.
func WithMaxLag(f func() int64) Option { return func(c *Client) { c.maxLag = f } }

// Client is a priority-ordered pool of RPC endpoints that satisfies
// rpcclient.Client. Index 0 is the primary; later indexes are backups tried
// in order. It is safe for concurrent use.
type Client struct {
	// notifyMu serializes "apply a transition, then deliver it to the
	// observer" as a single unit across onSuccess/onAllDown. Lock ordering:
	// notifyMu is always acquired before mu, and is held across the observer
	// callback — never acquire mu first and take notifyMu afterwards, that
	// would deadlock against the ordering used here.
	//
	// Without this, the two functions unlock mu before calling obs (there is
	// a log.Printf, a mutex, a write syscall, in between), so a newer
	// transition applied by one goroutine can have its callback delivered
	// before an older transition's callback that already started but had not
	// yet reached obs(). Downstream, the observer relies on delivery order
	// matching observedAt order (e.g. shouldSendRPCResolved treats an
	// out-of-order EventRecovered as an orphan with nothing to pair
	// against), so an inverted delivery order can permanently drop the
	// RESOLVED half of an alert pair. Serializing the whole
	// apply-then-notify sequence under notifyMu closes that window: only one
	// transition's callback can be in flight at a time, and the observedAt
	// staleness check inside (under mu) still guarantees that whichever one
	// wins the notifyMu race is the one that actually reflects the freshest
	// observation — see call's doc comment below for why observedAt, not
	// arrival order, is what must decide.
	notifyMu  sync.Mutex
	mu        sync.Mutex
	endpoints []string
	conns     []rpcclient.Client // index-aligned with endpoints; nil until dialed
	activeIdx int
	allDown   bool
	// lastObservedAt is the timestamp of the most recent outcome
	// (success or total failure) applied to allDown. A new outcome is
	// applied only if it was observed strictly after this — see call's doc
	// comment for why entry order cannot be used instead.
	lastObservedAt time.Time
	// lastActiveAt is the timestamp of the outcome that last chose
	// activeIdx (a rotation, a probe promotion or a recovery). A switch is
	// applied only if it was observed strictly after this. It is kept apart
	// from lastObservedAt because a plain success on the active endpoint
	// chooses nothing: it must not make a probe's promotion look stale.
	lastActiveAt time.Time

	dial   Dialer
	obs    Observer
	maxLag func() int64
	// frozenAt maps an endpoint index to the height it was frozen at, as
	// found by ConfirmStall. Guarded by mu. See pick in health.go.
	frozenAt map[int]int64
	// network is the chain ID this pool's endpoints must report, once
	// networkKnown. Guarded by mu. See referenceNetwork in health.go.
	network      string
	networkKnown bool
}

// maxLagBlocks returns the current lag threshold, falling back to
// DefaultMaxLagBlocks when no provider is set or it returns a non-positive
// value.
func (c *Client) maxLagBlocks() int64 {
	if c.maxLag == nil {
		return DefaultMaxLagBlocks
	}
	if v := c.maxLag(); v > 0 {
		return v
	}
	return DefaultMaxLagBlocks
}

// New builds a pool over endpoints, in priority order.
func New(endpoints []string, opts ...Option) *Client {
	c := &Client{
		endpoints: append([]string(nil), endpoints...),
		dial:      defaultDialer,
		frozenAt:  make(map[int]int64),
	}
	c.conns = make([]rpcclient.Client, len(c.endpoints))
	for _, o := range opts {
		o(c)
	}
	if len(c.endpoints) == 0 {
		log.Printf("[rpcpool] built with no endpoints; every call will fail")
	}
	return c
}

// ActiveEndpoint returns the endpoint currently serving requests, or "" when
// the pool has no endpoints.
func (c *Client) ActiveEndpoint() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.endpoints) == 0 {
		return ""
	}
	return c.endpoints[c.activeIdx]
}

// Endpoints returns a copy of the configured endpoints, in priority order.
func (c *Client) Endpoints() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.endpoints...)
}

// connAt returns the client for endpoint i, dialing it on first use.
// Must be called with c.mu held.
func (c *Client) connAt(i int) (rpcclient.Client, error) {
	if c.conns[i] != nil {
		return c.conns[i], nil
	}
	conn, err := c.dial(c.endpoints[i])
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", c.endpoints[i], err)
	}
	c.conns[i] = conn
	return conn, nil
}

// call runs fn against the active endpoint. On an endpoint-level failure it
// walks the remaining endpoints in priority order, trying each at most once,
// and sticks to the first that answers. A chain-level error (see
// isEndpointError) is returned immediately: every endpoint would answer the
// same, so rotating would only strand the pool on a worse node.
//
// call is invoked from several goroutines concurrently, and calls can
// overlap arbitrarily: a slow one may still be walking endpoints when a
// later, faster one has already finished. Ordering completions by which
// call *started* first is not a valid way to arbitrate between them — a
// call that started earlier can easily observe its outcome later than one
// that started after it (e.g. it hit a slow timeout while the other hit a
// warm keep-alive connection), and that observation is not stale merely
// because it started first. So onSuccess/onAllDown instead order by
// observedAt, the moment each call actually determined its outcome
// (captured right below, at the two points in this function where that
// happens), and apply a transition only if it is strictly newer than the
// last one applied. This prevents an old, already-superseded observation
// from overwriting newer state (round 1 of this fix), while still letting
// a slow call that genuinely observed a fresher outcome — e.g. a real
// total outage — override an earlier, faster call's stale success (what a
// call-entry-order guard got wrong).
func (c *Client) call(fn func(rpcclient.Client) error) error {
	c.mu.Lock()
	n := len(c.endpoints)
	start := c.activeIdx
	c.mu.Unlock()

	if n == 0 {
		return ErrNoEndpoints
	}

	var firstErr error
	record := func(err error) {
		if firstErr == nil {
			firstErr = err
		}
	}

	for attempt := 0; attempt < n; attempt++ {
		idx := (start + attempt) % n

		c.mu.Lock()
		conn, dialErr := c.connAt(idx)
		endpoint := c.endpoints[idx]
		c.mu.Unlock()

		if dialErr != nil {
			record(dialErr)
			log.Printf("[rpcpool] endpoint %s: %v", endpoint, dialErr)
			continue
		}

		err := fn(conn)
		if err == nil {
			c.onSuccess(time.Now(), idx, attempt > 0)
			return nil
		}
		record(err)

		if !isEndpointError(err) {
			return err
		}

		// Drop the connection so the next attempt on this endpoint dials a
		// fresh one instead of reusing a poisoned keep-alive pool.
		c.mu.Lock()
		c.conns[idx] = nil
		c.mu.Unlock()

		log.Printf("[rpcpool] endpoint %s failed (%v), trying the next one", endpoint, err)
	}

	c.onAllDown(time.Now(), firstErr)
	return fmt.Errorf("%w: %d tried, first error: %w", ErrAllEndpointsFailed, n, firstErr)
}

// onSuccess records a success on idx and emits the matching transition
// event. switched is true when the caller deliberately selected idx: a
// call() that rotated past a failing endpoint, or a health probe. Only then
// does idx become the active endpoint. A success with switched false comes
// from a call() that answered on the endpoint it started on; if the active
// endpoint changed while that call was in flight (a probe moved the pool off
// a frozen endpoint, say), the call's success says nothing against that move
// and must not undo it, so the active endpoint is left as is. The exception
// is a recovery from a full outage: then the endpoint that answered is the
// only one known to work, so it becomes active and is the one reported.
//
// observedAt must be the moment the caller determined this success. Two
// orderings apply. Against total failures (onAllDown), an outcome older than
// lastObservedAt is stale: while the pool is all down, a stale success is
// discarded entirely. Against other switches, a switch older than
// lastActiveAt is stale and does not move the active endpoint. A plain
// success never advances lastActiveAt, so the data path answering on the
// active endpoint while a probe is still collecting answers cannot make that
// probe's promotion look stale.
//
// It returns whether the outcome was applied: for a switch, whether idx is
// now the active endpoint; otherwise, whether it was not discarded.
//
// notifyMu is held for the whole function, before mu is even taken, so that
// applying this transition and delivering it to the observer happen as one
// unit relative to any concurrent onAllDown/onSuccess call — see the lock
// ordering note on the Client struct.
func (c *Client) onSuccess(observedAt time.Time, idx int, switched bool) bool {
	c.notifyMu.Lock()
	defer c.notifyMu.Unlock()

	c.mu.Lock()
	freshHealth := observedAt.After(c.lastObservedAt)
	if c.allDown && !freshHealth {
		c.mu.Unlock()
		return false
	}
	if freshHealth {
		c.lastObservedAt = observedAt
	}
	prev := c.activeIdx
	recovered := c.allDown
	applied := !switched
	switch {
	case recovered:
		c.allDown = false
		c.activeIdx = idx
		c.lastActiveAt = observedAt
		applied = true
	case switched && observedAt.After(c.lastActiveAt):
		c.activeIdx = idx
		c.lastActiveAt = observedAt
		applied = true
	}
	active := c.activeIdx
	endpoint := c.endpoints[active]
	obs := c.obs
	c.mu.Unlock()

	if recovered {
		log.Printf("[rpcpool] recovered on endpoint #%d %s", active, endpoint)
		if obs != nil {
			obs(EventRecovered, endpoint, nil)
		}
		return true
	}
	if switched && applied && prev != active {
		log.Printf("[rpcpool] active endpoint is now #%d %s (was #%d)", active, endpoint, prev)
		if obs != nil {
			obs(EventRotated, endpoint, nil)
		}
	}
	return applied
}

// onAllDown records a full outage, emitting EventAllDown only on the
// transition into it so a sustained outage does not spam the observer.
// observedAt must be the moment call() determined this outcome, right after
// the endpoint walk exhausted every endpoint; if a newer outcome has
// already been applied, this completion is stale and is discarded without
// touching state or the observer.
//
// notifyMu is held for the whole function, before mu is even taken, so that
// applying this transition and delivering it to the observer happen as one
// unit relative to any concurrent onAllDown/onSuccess call — see the lock
// ordering note on the Client struct.
func (c *Client) onAllDown(observedAt time.Time, err error) {
	c.notifyMu.Lock()
	defer c.notifyMu.Unlock()

	c.mu.Lock()
	if !observedAt.After(c.lastObservedAt) {
		c.mu.Unlock()
		return
	}
	c.lastObservedAt = observedAt
	already := c.allDown
	c.allDown = true
	obs := c.obs
	active := ""
	if len(c.endpoints) > 0 {
		active = c.endpoints[c.activeIdx]
	}
	c.mu.Unlock()

	if already {
		return
	}
	log.Printf("[rpcpool] every endpoint is down, last active was %s: %v", active, err)
	if obs != nil {
		obs(EventAllDown, active, err)
	}
}

// ABCIInfo implements rpcclient.Client.
func (c *Client) ABCIInfo(ctx context.Context) (*ctypes.ResultABCIInfo, error) {
	var result *ctypes.ResultABCIInfo
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.ABCIInfo(ctx)
		return e
	})
	return result, err
}

// Status implements rpcclient.Client.
func (c *Client) Status(ctx context.Context, heightGte *int64) (*ctypes.ResultStatus, error) {
	var result *ctypes.ResultStatus
	err := c.call(func(conn rpcclient.Client) error {
		var e error
		result, e = conn.Status(ctx, heightGte)
		return e
	})
	return result, err
}
