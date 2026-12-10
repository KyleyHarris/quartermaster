package gateway

// The live view's events (D-023). Every request the gateway handles is published as it starts
// waiting, as it starts running and as it finishes, to every browser watching, and the last
// finished ones are kept in memory so a page that opens has some history. Like the log, nothing
// here holds request or answer text: an event carries the fields of a log line and no more.

import (
	"encoding/json"
	"sync"
	"time"
)

// recentSize is how many finished requests are kept for a page that opens: a few minutes of a
// busy gateway, a day of a quiet one, and some hundred kilobytes at most.
const recentSize = 500

// watcherBuffer is how many events one browser may fall behind by. A browser further behind is
// dropped rather than waited for, so a slow one can never hold up a request; it reconnects and
// starts again from a fresh snapshot.
const watcherBuffer = 256

// Record is one finished request as the live view shows it: the fields of its log line, with the
// id of its wait and run events so the page can match them.
type Record struct {
	ID               uint64    `json:"id,omitempty"`
	Time             time.Time `json:"time"`
	Outcome          string    `json:"outcome"`
	Status           int       `json:"status"`
	Reason           string    `json:"reason"`
	Path             string    `json:"path"`
	Client           string    `json:"client"`
	Role             string    `json:"role"`
	Backend          string    `json:"backend"`
	Model            string    `json:"model"`
	WaitMS           int64     `json:"wait_ms"`
	RunMS            int64     `json:"run_ms"`
	PromptTokens     *int      `json:"prompt_tokens,omitempty"`
	CompletionTokens *int      `json:"completion_tokens,omitempty"`
}

// Live is a request that is waiting for a slot or running on one. It exists only once the client
// is known to be allowed the role, so its role is never text a caller chose freely.
type Live struct {
	ID     uint64 `json:"id"`
	Client string `json:"client"`
	Role   string `json:"role"`
	// Pool is the model's name in the manifest: the slots the request waits for.
	Pool string `json:"pool"`
	// State is "waiting" or "running".
	State string `json:"state"`
	// Since is when it began waiting, or once running, when it began running.
	Since time.Time `json:"since"`
	// WaitMS is how long it waited, once it is running.
	WaitMS int64 `json:"wait_ms"`
}

// event is one message on the stream. Type says which of the other fields it carries.
type event struct {
	Type   string  `json:"type"`
	Live   *Live   `json:"live,omitempty"`
	Record *Record `json:"record,omitempty"`
	Paused *bool   `json:"paused,omitempty"`
}

// watcher is one browser's place on the stream.
type watcher struct {
	ch chan []byte
	// gone is closed when the watcher is dropped for falling behind, or when the hub closes, and
	// the stream then ends.
	gone chan struct{}
	once sync.Once
}

func (w *watcher) end() { w.once.Do(func() { close(w.gone) }) }

// hub holds what is live and what finished lately, and hands each change to every watcher. Each
// change and its publication happen under one lock, so a watcher that joins gets a snapshot and
// then exactly the changes after it: nothing twice, nothing missed.
type hub struct {
	mu       sync.Mutex
	seq      uint64
	live     map[uint64]*Live
	recent   []Record // oldest first, at most recentSize
	watchers map[*watcher]bool
	closed   bool
}

func newHub() *hub {
	return &hub{live: map[uint64]*Live{}, watchers: map[*watcher]bool{}}
}

// publish sends one event to every watcher, dropping any that has fallen too far behind. It is
// called with the lock held.
func (h *hub) publish(e event) {
	if len(h.watchers) == 0 {
		return
	}
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	for w := range h.watchers {
		select {
		case w.ch <- b:
		default:
			delete(h.watchers, w)
			w.end()
		}
	}
}

// waiting records that a request has started to wait for a slot, and returns its id.
func (h *hub) waiting(client, role, pool string) uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seq++
	l := &Live{ID: h.seq, Client: client, Role: role, Pool: pool, State: "waiting", Since: time.Now()}
	h.live[l.ID] = l
	c := *l
	h.publish(event{Type: "wait", Live: &c})
	return l.ID
}

// running records that a waiting request has been given a slot after waiting for wait.
func (h *hub) running(id uint64, wait time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	l, ok := h.live[id]
	if !ok {
		return
	}
	l.State, l.Since, l.WaitMS = "running", time.Now(), wait.Milliseconds()
	c := *l
	h.publish(event{Type: "run", Live: &c})
}

// done records a finished request, whether it waited or was refused before it could. It is no
// longer live, and it joins the recent ones.
func (h *hub) done(r Record) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.live, r.ID)
	h.recent = append(h.recent, r)
	if len(h.recent) > recentSize {
		// Copied down rather than resliced, so the array does not grow without end behind the slice.
		h.recent = append(h.recent[:0], h.recent[len(h.recent)-recentSize:]...)
	}
	h.publish(event{Type: "done", Record: &r})
}

// paused tells the watchers the pause switch has been turned.
func (h *hub) paused(on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.publish(event{Type: "paused", Paused: &on})
}

// watch adds a watcher and returns it with copies of what is live and what finished lately, taken
// in the same moment it joined. ok is false once the hub has closed.
func (h *hub) watch() (w *watcher, live []Live, recent []Record, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, nil, nil, false
	}
	w = &watcher{ch: make(chan []byte, watcherBuffer), gone: make(chan struct{})}
	h.watchers[w] = true
	live = make([]Live, 0, len(h.live))
	for _, l := range h.live {
		live = append(live, *l)
	}
	// Never nil, so the page is sent an empty list rather than null.
	return w, live, append([]Record{}, h.recent...), true
}

// unwatch removes a watcher whose stream has ended.
func (h *hub) unwatch(w *watcher) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.watchers, w)
	w.end()
}

// close ends every stream and refuses new ones, so a stopping gateway is not held open by the
// browsers watching it: a stream never ends on its own.
func (h *hub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for w := range h.watchers {
		delete(h.watchers, w)
		w.end()
	}
}
