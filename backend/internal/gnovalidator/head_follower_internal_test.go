package gnovalidator

import (
	"testing"
	"time"

	ctypes "github.com/gnolang/gno/tm2/pkg/bft/rpc/core/types"
	"github.com/gnolang/gno/tm2/pkg/bft/types"
	"github.com/samouraiworld/gnomonitoring/backend/internal/chainquery"
	"github.com/samouraiworld/gnomonitoring/backend/internal/testoutils"
	"gorm.io/gorm"
)

// headFollowerFixture is one validator that signs every block, a fake RPC
// that counts calls, and a test database.
type headFollowerFixture struct {
	t       *testing.T
	db      *gorm.DB
	chainID string
	addr    string
	fake    *fakeRPCClient
	client  chainquery.Client
	// failures[h] is how many more block calls for height h fail.
	failures map[int64]int
}

func newHeadFollowerFixture(t *testing.T, chainID string) *headFollowerFixture {
	t.Helper()
	var validator types.Address
	validator[0] = 0x51
	addr := validator.String()

	SetMoniker(chainID, addr, "validator-a")
	SetFirstActiveBlock(chainID, addr, 1)

	day := time.Now().UTC().AddDate(0, 0, -1)
	ts := time.Date(day.Year(), day.Month(), day.Day(), 12, 0, 0, 0, time.UTC)

	f := &headFollowerFixture{
		t:        t,
		db:       testoutils.NewTestDB(t),
		chainID:  chainID,
		addr:     addr,
		failures: map[int64]int{},
	}
	f.fake = &fakeRPCClient{blockFunc: func(height int64) (*ctypes.ResultBlock, error) {
		if f.failures[height] > 0 {
			f.failures[height]--
			return nil, errFakeRPC
		}
		return blockWithPrecommits(height, ts, validator), nil
	}}
	f.client = chainquery.Client{RPCClient: f.fake}
	return f
}

// pass runs one realtime pass the way CollectParticipation does once the
// latest height is known and the gap is small.
func (f *headFollowerFixture) pass(follower *headFollower, latest int64) bool {
	f.t.Helper()
	if follower.caughtUp(latest) {
		return true
	}
	return follower.syncTo(f.db, f.client, f.chainID, latest, nil)
}

// savedRows returns the number of stored rows per height for the validator.
func (f *headFollowerFixture) savedRows() map[int64]int {
	f.t.Helper()
	var rows []struct {
		BlockHeight int64
		N           int
	}
	if err := f.db.Raw(`
		SELECT block_height, COUNT(*) AS n FROM daily_participations
		WHERE chain_id = ? AND addr = ? GROUP BY block_height
	`, f.chainID, f.addr).Scan(&rows).Error; err != nil {
		f.t.Fatalf("query rows: %v", err)
	}
	out := map[int64]int{}
	for _, r := range rows {
		out[r.BlockHeight] = r.N
	}
	return out
}

// assertSavedOnce checks that every height in [from, to] is stored and that
// nothing else is.
func (f *headFollowerFixture) assertSavedOnce(from, to int64) {
	f.t.Helper()
	rows := f.savedRows()
	for h := from; h <= to; h++ {
		if rows[h] != 1 {
			f.t.Errorf("height %d: %d stored rows, want 1", h, rows[h])
		}
	}
	if want := int(to - from + 1); len(rows) != want {
		f.t.Errorf("stored heights = %v, want exactly %d..%d", rows, from, to)
	}
}

func TestHeadFollower_SteadyStateFetchesEachHeightOnce(t *testing.T) {
	f := newHeadFollowerFixture(t, "headfollower-steady")
	// First pass after start: the stored history ends at 99, so the next
	// height is 100, and the chain head is exactly 100.
	follower := newHeadFollower(100)

	for _, latest := range []int64{100, 101, 101, 101, 102, 105, 106, 106, 110} {
		if !f.pass(follower, latest) {
			t.Fatalf("pass at latest=%d reported a failed fetch", latest)
		}
	}

	for h := int64(100); h <= 110; h++ {
		if n := f.fake.calls.blockCalls(h); n != 1 {
			t.Errorf("height %d: %d block calls, want 1", h, n)
		}
	}
	if n := f.fake.calls.count("block"); n != 11 {
		t.Errorf("block calls = %d, want 11 (one per height 100..110)", n)
	}
	f.assertSavedOnce(100, 110)
}

func TestHeadFollower_NoNewBlockMakesNoBlockCall(t *testing.T) {
	f := newHeadFollowerFixture(t, "headfollower-idle")
	follower := newHeadFollower(100)
	if !f.pass(follower, 100) {
		t.Fatal("first pass failed")
	}

	// The same head again, then a head behind the saved heights (the pool
	// failed over to an endpoint a few blocks behind).
	for _, latest := range []int64{100, 100, 98, 99} {
		f.pass(follower, latest)
	}

	if n := f.fake.calls.count("block"); n != 1 {
		t.Errorf("block calls = %d, want 1 (only height 100, once)", n)
	}
	if follower.next != 101 {
		t.Errorf("next = %d, want 101", follower.next)
	}
}

func TestHeadFollower_FetchErrorMidRangeSkipsNoHeight(t *testing.T) {
	f := newHeadFollowerFixture(t, "headfollower-midrange")
	follower := newHeadFollower(100)
	// Every attempt of the first pass on 103 fails (fetchBlockParticipation
	// retries fetchBlockMaxAttempts times); the next pass succeeds.
	f.failures[103] = fetchBlockMaxAttempts

	if f.pass(follower, 107) {
		t.Fatal("first pass: want false (103 could not be fetched)")
	}
	if follower.next != 103 {
		t.Fatalf("after the failed pass next = %d, want 103 (stop at the failed height)", follower.next)
	}
	for h := int64(104); h <= 107; h++ {
		if n := f.fake.calls.blockCalls(h); n != 0 {
			t.Errorf("height %d fetched %d times before 103 was saved, want 0", h, n)
		}
	}

	if !f.pass(follower, 108) {
		t.Fatal("second pass: want true")
	}

	f.assertSavedOnce(100, 108)
	for h := int64(100); h <= 108; h++ {
		want := 1
		if h == 103 {
			want = fetchBlockMaxAttempts + 1
		}
		if n := f.fake.calls.blockCalls(h); n != want {
			t.Errorf("height %d: %d block calls, want %d", h, n, want)
		}
	}
}

func TestHeadFollower_HeadFetchErrorIsRetried(t *testing.T) {
	f := newHeadFollowerFixture(t, "headfollower-head")
	follower := newHeadFollower(100)
	// The head is not served yet on the first try (a lagging endpoint).
	f.failures[101] = fetchBlockMaxAttempts

	if f.pass(follower, 101) {
		t.Fatal("first pass: want false")
	}
	// No new block: the head itself must still be retried.
	if !f.pass(follower, 101) {
		t.Fatal("second pass: want true")
	}

	f.assertSavedOnce(100, 101)
}

func TestHeadFollower_GivesUpAfterMaxFailedPasses(t *testing.T) {
	f := newHeadFollowerFixture(t, "headfollower-giveup")
	follower := newHeadFollower(100)
	// No endpoint ever serves 102.
	f.failures[102] = 1 << 30

	for i := 1; i < headFollowerMaxFailedPasses; i++ {
		if f.pass(follower, 104) {
			t.Fatalf("pass %d: want false", i)
		}
		if follower.next != 102 {
			t.Fatalf("pass %d: next = %d, want 102", i, follower.next)
		}
	}
	if !f.pass(follower, 104) {
		t.Fatal("last pass: want true once 102 is given up")
	}
	if follower.next != 105 {
		t.Fatalf("next = %d, want 105", follower.next)
	}

	if n := f.fake.calls.blockCalls(102); n != headFollowerMaxFailedPasses*fetchBlockMaxAttempts {
		t.Errorf("height 102: %d block calls, want %d", n, headFollowerMaxFailedPasses*fetchBlockMaxAttempts)
	}
	rows := f.savedRows()
	for _, h := range []int64{100, 101, 103, 104} {
		if rows[h] != 1 {
			t.Errorf("height %d: %d stored rows, want 1", h, rows[h])
		}
	}
	if rows[102] != 0 {
		t.Errorf("height 102 stored, want it left to ReconcileGaps")
	}
}

func TestHeadFollower_FailureCountResetsOnAnotherHeight(t *testing.T) {
	f := newHeadFollowerFixture(t, "headfollower-reset")
	follower := newHeadFollower(100)
	// 101 fails on one pass, then 102 fails on headFollowerMaxFailedPasses-1
	// passes: neither reaches the limit, so neither is given up.
	f.failures[101] = fetchBlockMaxAttempts
	f.failures[102] = (headFollowerMaxFailedPasses - 1) * fetchBlockMaxAttempts

	passes := 0
	for !f.pass(follower, 103) {
		passes++
		if passes > 10 {
			t.Fatal("follower never completed")
		}
	}

	f.assertSavedOnce(100, 103)
}

func TestHeadFollower_RestartResumesWithoutGap(t *testing.T) {
	f := newHeadFollowerFixture(t, "headfollower-restart")
	first := newHeadFollower(1)
	if !f.pass(first, 50) {
		t.Fatal("first run failed")
	}

	// Restart: CollectParticipation starts at GetLastStoredHeight + 1.
	lastStored, err := GetLastStoredHeight(f.db, f.chainID)
	if err != nil {
		t.Fatalf("GetLastStoredHeight: %v", err)
	}
	second := newHeadFollower(lastStored + 1)
	before := f.fake.calls.count("block")
	if !f.pass(second, 55) {
		t.Fatal("second run failed")
	}

	f.assertSavedOnce(1, 55)
	// GetLastStoredHeight returns MAX-1, so the restart fetches height 50
	// once more, then 51..55 once each.
	if n := f.fake.calls.count("block") - before; n != 6 {
		t.Errorf("block calls after restart = %d, want 6 (50 again, then 51..55)", n)
	}
}

func TestHeadFollower_SkipToAfterBackfill(t *testing.T) {
	f := newHeadFollowerFixture(t, "headfollower-skip")
	follower := newHeadFollower(100)
	f.failures[100] = fetchBlockMaxAttempts
	if f.pass(follower, 100) {
		t.Fatal("want false")
	}

	// The parallel backfill saved 100..700.
	follower.skipTo(701)
	if follower.failedHeight != 0 || follower.failedPasses != 0 {
		t.Errorf("skipTo kept the failure state: %+v", follower)
	}
	if !follower.caughtUp(700) {
		t.Error("caughtUp(700) = false after skipTo(701)")
	}
	if !f.pass(follower, 701) {
		t.Fatal("pass after skipTo failed")
	}
	if n := f.fake.calls.blockCalls(701); n != 1 {
		t.Errorf("height 701: %d block calls, want 1", n)
	}
}

func TestHeadFollower_SaveErrorRetriesTheHeight(t *testing.T) {
	f := newHeadFollowerFixture(t, "headfollower-saveerror")
	follower := newHeadFollower(100)
	if !f.pass(follower, 101) {
		t.Fatal("first pass failed")
	}

	// The database rejects writes (table gone) for more passes than the
	// fetch-failure limit: the head must not be given up.
	if err := f.db.Exec(`ALTER TABLE daily_participations RENAME TO daily_participations_off`).Error; err != nil {
		t.Fatalf("rename table: %v", err)
	}
	for i := 0; i < headFollowerMaxFailedPasses+2; i++ {
		if f.pass(follower, 102) {
			t.Fatalf("pass %d with the table gone: want false", i)
		}
		if follower.next != 102 {
			t.Fatalf("pass %d: next = %d, want 102 (an unsaved height is not passed)", i, follower.next)
		}
	}
	if err := f.db.Exec(`ALTER TABLE daily_participations_off RENAME TO daily_participations`).Error; err != nil {
		t.Fatalf("restore table: %v", err)
	}

	if !f.pass(follower, 102) {
		t.Fatal("pass after the database is back: want true")
	}
	f.assertSavedOnce(100, 102)
}

func TestHeadFollower_SuccessfulFetchResetsFailedPasses(t *testing.T) {
	f := newHeadFollowerFixture(t, "headfollower-fetchreset")
	follower := newHeadFollower(102)
	// Two failed fetch passes on 102, one under the give-up limit.
	f.failures[102] = (headFollowerMaxFailedPasses - 1) * fetchBlockMaxAttempts
	for i := 1; i < headFollowerMaxFailedPasses; i++ {
		if f.pass(follower, 102) {
			t.Fatalf("fetch-failure pass %d: want false", i)
		}
	}

	// The fetch then succeeds but the save fails.
	if err := f.db.Exec(`ALTER TABLE daily_participations RENAME TO daily_participations_off`).Error; err != nil {
		t.Fatalf("rename table: %v", err)
	}
	if f.pass(follower, 102) {
		t.Fatal("save-failure pass: want false")
	}
	if err := f.db.Exec(`ALTER TABLE daily_participations_off RENAME TO daily_participations`).Error; err != nil {
		t.Fatalf("restore table: %v", err)
	}

	// One more failed fetch starts a new run: 102 must not be given up.
	f.failures[102] = fetchBlockMaxAttempts
	if f.pass(follower, 102) {
		t.Fatal("new fetch-failure pass: want false")
	}
	if follower.next != 102 {
		t.Fatalf("next = %d, want 102 (not given up)", follower.next)
	}
	if !f.pass(follower, 102) {
		t.Fatal("final pass: want true")
	}
	f.assertSavedOnce(102, 102)
}
