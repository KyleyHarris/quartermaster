package sched

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// clock is a time the test moves by hand, so slot time is exact and nothing depends on how fast
// the test machine is.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// grant is a slot a client was given.
type grant struct {
	client  string
	release func()
}

// rig drives a scheduler with one pool, "m", from a single test goroutine.
type rig struct {
	t      *testing.T
	s      *Scheduler
	clk    *clock
	grants chan grant
}

func newRig(t *testing.T, slots int) *rig {
	clk := &clock{t: time.Unix(0, 0)}
	return &rig{t: t, s: newAt(map[string]int{"m": slots}, clk.now), clk: clk, grants: make(chan grant, 64)}
}

// enqueue asks for a slot for the client in the background and returns once the request is in the
// scheduler, either waiting or already granted, so the test's next step sees it.
func (r *rig) enqueue(client string, weight int) {
	r.t.Helper()
	before := r.seen(client)
	go func() {
		release, err := r.s.Acquire(context.Background(), "m", client, weight)
		if err != nil {
			r.t.Errorf("Acquire(%s): %v", client, err)
			return
		}
		r.grants <- grant{client, release}
	}()
	r.until(func() bool { return r.seen(client) == before+1 }, "request from "+client+" to reach the scheduler")
}

// seen counts the requests a client has in the scheduler, waiting or running.
func (r *rig) seen(client string) int {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	a := r.s.pools["m"].accounts[client]
	if a == nil {
		return 0
	}
	return len(a.waiting) + len(a.running)
}

// until waits for a condition another goroutine is about to make true.
func (r *rig) until(cond func() bool, what string) {
	r.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			r.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Microsecond)
	}
}

// take returns the next slot granted.
func (r *rig) take() grant {
	r.t.Helper()
	select {
	case g := <-r.grants:
		return g
	case <-time.After(5 * time.Second):
		r.t.Fatal("timed out waiting for a slot to be granted")
		return grant{}
	}
}

// none fails if a slot is granted when none should be.
func (r *rig) none(why string) {
	r.t.Helper()
	select {
	case g := <-r.grants:
		r.t.Fatalf("%s was given a slot: %s", g.client, why)
	case <-time.After(20 * time.Millisecond):
	}
}

// With weights 6, 3 and 1 and all three always waiting, slot time divides 60%, 30% and 10%. This
// is the scheduler's whole purpose: it goes red if the weight is ignored, inverted or applied to
// the number of requests instead of the time.
func TestSlotTimeDividesByWeight(t *testing.T) {
	r := newRig(t, 1)
	weights := map[string]int{"a": 6, "b": 3, "c": 1}
	for _, c := range []string{"a", "b", "c"} {
		r.enqueue(c, weights[c])
	}
	used := map[string]int{}
	const steps = 1000
	for i := 0; i < steps; i++ {
		g := r.take()
		// Keep the client waiting again before its slot frees, so all three are always in the
		// queue when the scheduler chooses.
		r.enqueue(g.client, weights[g.client])
		r.clk.advance(time.Second)
		used[g.client]++
		g.release()
	}
	for c, want := range map[string]int{"a": 600, "b": 300, "c": 100} {
		if d := used[c] - want; d < -2 || d > 2 {
			t.Errorf("client %s held the slot %d of %d seconds, want %d", c, used[c], steps, want)
		}
	}
}

// Work is counted by time on a slot, not by number of requests (D-003): a client sending long
// requests gets the same slot time as an equal client sending short ones, so the short ones are
// served many times for each long one. It goes red if requests are counted instead.
func TestLongRequestsDoNotCrowdOutShortOnes(t *testing.T) {
	r := newRig(t, 1)
	length := map[string]time.Duration{"long": 10 * time.Second, "short": time.Second}
	r.enqueue("long", 1)
	r.enqueue("short", 1)
	held := map[string]time.Duration{}
	count := map[string]int{}
	for i := 0; i < 220; i++ {
		g := r.take()
		r.enqueue(g.client, 1)
		r.clk.advance(length[g.client])
		held[g.client] += length[g.client]
		count[g.client]++
		g.release()
	}
	if d := held["long"] - held["short"]; d < -10*time.Second || d > 10*time.Second {
		t.Errorf("slot time: long %v, short %v, want them equal within one long request", held["long"], held["short"])
	}
	if count["short"] < 9*count["long"] {
		t.Errorf("short was served %d times and long %d: short should be served about ten times as often", count["short"], count["long"])
	}
}

// A client that joins after another has worked alone starts level with it: the two then take
// turns. It goes red if idle time counts as credit, which would give the newcomer every slot
// until it had "caught up" on an hour it never asked for.
func TestIdleClientSavesNoCredit(t *testing.T) {
	r := newRig(t, 1)
	r.enqueue("old", 1)
	for i := 0; i < 100; i++ {
		g := r.take()
		r.enqueue("old", 1)
		r.clk.advance(time.Second)
		g.release()
	}
	r.enqueue("new", 1)
	got := map[string]int{}
	for i := 0; i < 20; i++ {
		g := r.take()
		r.enqueue(g.client, 1)
		r.clk.advance(time.Second)
		got[g.client]++
		g.release()
	}
	if got["new"] < 9 || got["new"] > 11 {
		t.Errorf("of 20 slots after joining, new got %d and old %d, want about 10 each", got["new"], got["old"])
	}
}

// A client that goes idle and comes back is treated the same way: it does not return to a pile
// of credit built while it was away.
func TestReturningClientSavesNoCredit(t *testing.T) {
	r := newRig(t, 1)
	r.enqueue("stays", 1)
	r.enqueue("leaves", 1)
	// Both work for a while, then "leaves" stops asking.
	for i := 0; i < 10; i++ {
		g := r.take()
		r.enqueue(g.client, 1)
		r.clk.advance(time.Second)
		g.release()
	}
	// Drain "leaves": serve whatever it still has queued without asking again.
	for r.seen("leaves") > 0 {
		g := r.take()
		if g.client == "stays" {
			r.enqueue("stays", 1)
		}
		r.clk.advance(time.Second)
		g.release()
	}
	for i := 0; i < 100; i++ {
		g := r.take()
		r.enqueue("stays", 1)
		r.clk.advance(time.Second)
		g.release()
	}
	r.enqueue("leaves", 1)
	got := map[string]int{}
	for i := 0; i < 20; i++ {
		g := r.take()
		r.enqueue(g.client, 1)
		r.clk.advance(time.Second)
		got[g.client]++
		g.release()
	}
	if got["leaves"] < 9 || got["leaves"] > 11 {
		t.Errorf("of 20 slots after returning, leaves got %d and stays %d, want about 10 each", got["leaves"], got["stays"])
	}
}

// Slots that free in the same instant are spread by weight, not all given to one client. With
// four slots and weights 6, 3 and 1 the first four go two, one and one.
func TestSlotsFreedTogetherAreSpread(t *testing.T) {
	r := newRig(t, 4)
	r.s.SetPaused(true)
	for _, c := range []struct {
		name   string
		weight int
	}{{"a", 6}, {"b", 3}, {"c", 1}} {
		for i := 0; i < 4; i++ {
			r.enqueue(c.name, c.weight)
		}
	}
	r.s.SetPaused(false)
	got := map[string]int{}
	for i := 0; i < 4; i++ {
		got[r.take().client]++
	}
	if got["a"] != 2 || got["b"] != 1 || got["c"] != 1 {
		t.Errorf("first four slots went a=%d b=%d c=%d, want 2, 1, 1", got["a"], got["b"], got["c"])
	}
	r.none("all four slots are taken")
}

// A lone low-weight client has every slot: a share is only owed to clients with work waiting.
func TestLoneClientHasEverySlot(t *testing.T) {
	r := newRig(t, 4)
	for i := 0; i < 4; i++ {
		r.enqueue("small", 1)
	}
	for i := 0; i < 4; i++ {
		r.take()
	}
	if st := r.s.Status()["m"]; st.Running != 4 {
		t.Errorf("running = %d, want 4", st.Running)
	}
}

// While paused nothing new starts, waiting requests stay queued and a running one finishes
// without its slot being handed on. Ending the pause starts what waited.
func TestPauseHoldsNewWorkAndKeepsTheQueue(t *testing.T) {
	r := newRig(t, 1)
	r.enqueue("a", 1)
	running := r.take()
	r.s.SetPaused(true)
	r.enqueue("b", 1)
	running.release()
	r.none("the gateway is paused")
	st := r.s.Status()["m"]
	if st.Running != 0 || st.Waiting["b"] != 1 {
		t.Errorf("while paused: running %d, b waiting %d, want 0 and 1", st.Running, st.Waiting["b"])
	}
	if !r.s.Paused() {
		t.Error("Paused() = false while paused")
	}
	r.s.SetPaused(false)
	if g := r.take(); g.client != "b" {
		t.Errorf("after the pause %s ran, want b", g.client)
	}
}

// A request that gives up while waiting leaves the queue: the slot that frees next is not handed
// to a client that has gone, where it would be held for ever.
func TestGivingUpWhileWaitingLeavesTheQueue(t *testing.T) {
	r := newRig(t, 1)
	r.enqueue("a", 1)
	running := r.take()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := r.s.Acquire(ctx, "m", "b", 1)
		done <- err
	}()
	r.until(func() bool { return r.seen("b") == 1 }, "b to wait")
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("Acquire returned %v, want context.Canceled", err)
	}
	if st := r.s.Status()["m"]; len(st.Waiting) != 0 {
		t.Errorf("waiting after giving up: %v, want none", st.Waiting)
	}
	running.release()
	if st := r.s.Status()["m"]; st.Running != 0 {
		t.Errorf("running = %d after the only request finished, want 0", st.Running)
	}
	r.enqueue("c", 1)
	if g := r.take(); g.client != "c" {
		t.Errorf("%s got the slot, want c", g.client)
	}
}

// Giving a slot back twice counts once. A second release that freed another slot would let the
// model run more requests than it has slots for.
func TestReleaseTwiceCountsOnce(t *testing.T) {
	r := newRig(t, 1)
	r.enqueue("a", 1)
	g := r.take()
	g.release()
	g.release()
	r.enqueue("b", 1)
	r.take()
	r.enqueue("c", 1)
	r.none("the one slot is held by b")
	if st := r.s.Status()["m"]; st.Running != 1 {
		t.Errorf("running = %d, want 1", st.Running)
	}
}

// Under real concurrency, with requests arriving, finishing and giving up at random, a model never
// runs more requests than it has slots, and every slot is returned. Run with -race this also
// checks the locking.
func TestNeverMoreRunningThanSlots(t *testing.T) {
	const slots = 3
	s := New(map[string]int{"m": slots})
	var running, peak, served atomic.Int64
	var wg sync.WaitGroup
	// Every request gives up after ten seconds at the latest, so a slot that is lost shows as
	// requests left unserved and the test fails, instead of waiting for ever.
	all, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ctx := all
			if i%4 == 0 {
				// A quarter give up almost at once, some while waiting and some as they are granted.
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, time.Duration(i%7)*100*time.Microsecond)
				defer cancel()
			}
			release, err := s.Acquire(ctx, "m", []string{"a", "b", "c"}[i%3], 1+i%3)
			if err != nil {
				return
			}
			n := running.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			time.Sleep(200 * time.Microsecond)
			running.Add(-1)
			served.Add(1)
			release()
		}(i)
	}
	wg.Wait()
	if peak.Load() > slots {
		t.Errorf("%d requests ran at once on %d slots", peak.Load(), slots)
	}
	if served.Load() < 150 {
		t.Errorf("only %d of 200 requests were served", served.Load())
	}
	if st := s.Status()["m"]; st.Running != 0 || len(st.Waiting) != 0 {
		t.Errorf("at the end: running %d, waiting %v, want none", st.Running, st.Waiting)
	}
}

// A request still running counts against its client for the time it has held its slot so far.
// Here one client holds a slot for the whole test while both clients queue for the other slot:
// the client with nothing running is owed that other slot. It goes red if only finished requests
// are counted, which would let a client with one long request share the rest as if it held none.
func TestRunningTimeCountsBeforeTheRequestEnds(t *testing.T) {
	r := newRig(t, 2)
	r.enqueue("holder", 1)
	r.take() // held for the whole test, never released
	r.enqueue("holder", 1)
	r.enqueue("other", 1)
	got := map[string]int{}
	for i := 0; i < 20; i++ {
		g := r.take()
		r.enqueue(g.client, 1)
		r.clk.advance(time.Second)
		got[g.client]++
		g.release()
	}
	if got["other"] < 18 {
		t.Errorf("of 20 turns on the free slot, other got %d and holder %d: holder already has a slot running", got["other"], got["holder"])
	}
}

// A stop ends every waiting request at once with ErrStopping, paused or not, refuses every later
// one, and leaves running requests their slots: waiting on would end only when the process does.
func TestStopEndsWaitingAndKeepsRunning(t *testing.T) {
	r := newRig(t, 1)
	r.enqueue("a", 1)
	running := r.take()
	r.s.SetPaused(true)
	ends := make(chan error, 2)
	for _, c := range []string{"b", "c"} {
		before := r.seen(c)
		go func() {
			_, err := r.s.Acquire(context.Background(), "m", c, 1)
			ends <- err
		}()
		r.until(func() bool { return r.seen(c) == before+1 }, c+" to wait")
	}
	r.s.Stop()
	r.s.Stop() // a second stop changes nothing
	for range 2 {
		select {
		case err := <-ends:
			if err != ErrStopping {
				t.Errorf("a waiting request ended with %v, want ErrStopping", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a waiting request was not ended by the stop")
		}
	}
	if r.seen("b")+r.seen("c") != 0 {
		t.Error("ended requests are still in the queue")
	}
	if _, err := r.s.Acquire(context.Background(), "m", "d", 1); err != ErrStopping {
		t.Errorf("a request after the stop got %v, want ErrStopping", err)
	}
	// The running request still holds its slot and gives it back normally; nothing starts after.
	if st := r.s.Status()["m"]; st.Running != 1 {
		t.Errorf("running = %d after the stop, want 1", st.Running)
	}
	r.s.SetPaused(false)
	running.release()
	if st := r.s.Status()["m"]; st.Running != 0 {
		t.Errorf("running = %d after release, want 0", st.Running)
	}
	r.none("the scheduler is stopping")
}

// A slot freed straight after a stop goes to nobody, even to a request that was waiting for it
// and has not yet woken to the stop: no work may start once the gateway is stopping.
func TestASlotFreedAfterTheStopStartsNothing(t *testing.T) {
	for range 50 {
		r := newRig(t, 1)
		r.enqueue("a", 1)
		running := r.take()
		got := make(chan error, 1)
		go func() {
			release, err := r.s.Acquire(context.Background(), "m", "b", 1)
			if err == nil {
				release()
			}
			got <- err
		}()
		r.until(func() bool { return r.seen("b") == 1 }, "b to wait")
		r.s.Stop()
		running.release()
		if err := <-got; err != ErrStopping {
			t.Fatalf("the waiting request got %v after the stop, want ErrStopping", err)
		}
	}
}
