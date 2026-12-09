// Package sched decides which waiting request gets a model's next free slot (D-003).
//
// Each model has a fixed number of slots. When one frees, it goes to the waiting client that has
// used the least slot time for its weight. A client with weight 6 is therefore owed twice the
// slot time of a client with weight 3 while both are waiting, and a client with nothing waiting
// is owed nothing, so its share goes to the others. Nothing is ever interrupted, and no client is
// ever stopped: a low weight only waits longer.
package sched

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"
)

// ErrStopping is what a request waiting for a slot, or asking for one, gets once the gateway is
// stopping: no new work starts, so waiting on would end only when the process does.
var ErrStopping = errors.New("sched: the gateway is stopping")

// Scheduler shares the slots of every pool. One exists for a running gateway.
type Scheduler struct {
	mu     sync.Mutex
	now    func() time.Time
	pools  map[string]*pool
	paused bool
	// stopped is closed by Stop, which wakes every waiting request at once. stopping is the same
	// fact, read under the lock.
	stopped  chan struct{}
	stopping bool
	// seq orders tickets by arrival, to settle ties the same way every time.
	seq uint64
}

// pool is one loaded model's slots and the clients using or waiting for them.
type pool struct {
	slots    int
	running  int
	accounts map[string]*account
}

// account is what one client has used of one pool.
type account struct {
	weight float64
	// used is the slot time of its finished requests, in seconds, divided by its weight. Dividing
	// by the weight is what turns time used into a comparable count: the lowest count is the
	// client furthest below its share.
	used    float64
	running map[*ticket]time.Time
	waiting []*ticket
}

// ticket is one request's place in a pool.
type ticket struct {
	seq   uint64
	ready chan struct{}
	// granted is set under the scheduler's lock when the ticket is given a slot, so a request
	// that gives up at the same moment can tell whether it holds one.
	granted bool
}

// PoolStatus is what a pool is doing now, for the administrator.
type PoolStatus struct {
	Slots   int            `json:"slots"`
	Running int            `json:"running"`
	Waiting map[string]int `json:"waiting"`
}

// New returns a scheduler for the given pools, each with its number of slots.
func New(slots map[string]int) *Scheduler {
	return newAt(slots, time.Now)
}

// newAt is New with the clock supplied, so the tests can decide what time it is.
func newAt(slots map[string]int, now func() time.Time) *Scheduler {
	s := &Scheduler{now: now, pools: map[string]*pool{}, stopped: make(chan struct{})}
	for name, n := range slots {
		s.pools[name] = &pool{slots: n, accounts: map[string]*account{}}
	}
	return s
}

// Acquire waits for a slot on the named pool for the client, and returns a function that gives
// the slot back and must be called exactly when the request has finished using the model. If ctx
// ends first, the request leaves the queue and Acquire returns ctx's error; a request that was
// given a slot at that same moment gives it straight back.
//
// The pool must be one the scheduler was made with: the gateway only asks for pools the manifest
// defined, so an unknown one is a programming error and panics.
func (s *Scheduler) Acquire(ctx context.Context, poolName, client string, weight int) (release func(), err error) {
	s.mu.Lock()
	p, ok := s.pools[poolName]
	if !ok {
		s.mu.Unlock()
		panic("sched: unknown pool " + poolName)
	}
	a := p.accounts[client]
	if a == nil {
		a = &account{running: map[*ticket]time.Time{}}
		p.accounts[client] = a
	}
	// The weight is taken from each request, so a weight changed in the manifest applies from the
	// client's next request without the scheduler holding a copy that could go stale.
	a.weight = float64(weight)

	// A client that was idle starts level with the others. Without this, time spent idle would
	// count as credit: a client returning after an hour would hold every slot until it had
	// "caught up", which is strict priority by another route.
	if len(a.waiting) == 0 && len(a.running) == 0 {
		if floor, any := p.lowestActive(s.now(), a); any && a.used < floor {
			a.used = floor
		}
	}

	s.seq++
	t := &ticket{seq: s.seq, ready: make(chan struct{})}
	a.waiting = append(a.waiting, t)
	s.dispatch(p)
	s.mu.Unlock()

	select {
	case <-t.ready:
	case <-s.stopped:
		s.mu.Lock()
		if !t.granted {
			a.drop(t)
			s.mu.Unlock()
			return nil, ErrStopping
		}
		// It was given a slot before the stop: it runs, like any request already running.
		s.mu.Unlock()
	case <-ctx.Done():
		s.mu.Lock()
		if !t.granted {
			a.drop(t)
			s.mu.Unlock()
			return nil, ctx.Err()
		}
		// It was given a slot while giving up. It holds the slot, so it must return it.
		s.mu.Unlock()
		s.release(p, a, t)
		return nil, ctx.Err()
	}

	var once sync.Once
	return func() { once.Do(func() { s.release(p, a, t) }) }, nil
}

// release gives a slot back, adds the time it was held to the client's count and hands the slot
// to whoever is next.
func (s *Scheduler) release(p *pool, a *account, t *ticket) {
	s.mu.Lock()
	defer s.mu.Unlock()
	start, ok := a.running[t]
	if !ok {
		return
	}
	delete(a.running, t)
	a.used += s.now().Sub(start).Seconds() / a.weight
	p.running--
	s.dispatch(p)
}

// dispatch hands out free slots. It is called with the lock held whenever a slot may have become
// usable: a request arrived, one finished, or the pause ended.
func (s *Scheduler) dispatch(p *pool) {
	// While paused no new work starts. Waiting requests stay where they are and running ones
	// finish; that is all the pause switch does. Once stopping, nothing new starts either.
	for !s.paused && !s.stopping && p.running < p.slots {
		a := p.next(s.now())
		if a == nil {
			return
		}
		t := a.waiting[0]
		a.waiting = a.waiting[1:]
		t.granted = true
		a.running[t] = s.now()
		p.running++
		close(t.ready)
	}
}

// count is a client's slot time for its weight right now: its finished requests, plus the time
// its running requests have held slots so far. Counting running time matters because a long
// request would otherwise be free until it ended, and its client could take every slot meanwhile.
func (a *account) count(now time.Time) float64 {
	c := a.used
	for _, start := range a.running {
		c += now.Sub(start).Seconds() / a.weight
	}
	return c
}

// next returns the client the next slot goes to, or nil when nobody is waiting.
func (p *pool) next(now time.Time) *account {
	var best *account
	var bestCount, bestLoad float64
	for _, a := range p.accounts {
		if len(a.waiting) == 0 {
			continue
		}
		c := a.count(now)
		// Several slots can free in the same instant, when no running time has yet built up to
		// separate the clients. The slots a client already holds, for its weight, settle that, so
		// they are spread by weight straight away instead of all going to one client.
		load := float64(len(a.running)) / a.weight
		switch {
		case best == nil,
			c < bestCount,
			c == bestCount && load < bestLoad,
			// Last, whoever has waited longest, so equal clients take turns in arrival order.
			c == bestCount && load == bestLoad && a.waiting[0].seq < best.waiting[0].seq:
			best, bestCount, bestLoad = a, c, load
		}
	}
	return best
}

// lowestActive returns the lowest count among the clients that are waiting or running, leaving
// out the one given. any is false when there are none.
func (p *pool) lowestActive(now time.Time, except *account) (floor float64, any bool) {
	for _, a := range p.accounts {
		if a == except || (len(a.waiting) == 0 && len(a.running) == 0) {
			continue
		}
		if c := a.count(now); !any || c < floor {
			floor, any = c, true
		}
	}
	return floor, any
}

// drop removes a ticket that gave up while waiting.
func (a *account) drop(t *ticket) {
	for i, w := range a.waiting {
		if w == t {
			a.waiting = append(a.waiting[:i], a.waiting[i+1:]...)
			return
		}
	}
}

// SetPaused turns the pause switch. Ending a pause starts whatever was waiting.
func (s *Scheduler) SetPaused(paused bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paused = paused
	if !paused {
		for _, p := range s.pools {
			s.dispatch(p)
		}
	}
}

// Stop ends the scheduler's work: every waiting request gets ErrStopping at once, and so does
// every later one. Requests already running keep their slots until they finish. Calling it again
// does nothing.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return
	}
	s.stopping = true
	close(s.stopped)
}

// Paused reports whether the pause switch is on.
func (s *Scheduler) Paused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paused
}

// Status reports each pool's slots, how many are running and how many requests each client has
// waiting. Clients with nothing waiting are left out.
func (s *Scheduler) Status() map[string]PoolStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]PoolStatus{}
	for name, p := range s.pools {
		st := PoolStatus{Slots: p.slots, Running: p.running, Waiting: map[string]int{}}
		clients := make([]string, 0, len(p.accounts))
		for c := range p.accounts {
			clients = append(clients, c)
		}
		sort.Strings(clients)
		for _, c := range clients {
			if n := len(p.accounts[c].waiting); n > 0 {
				st.Waiting[c] = n
			}
		}
		out[name] = st
	}
	return out
}
