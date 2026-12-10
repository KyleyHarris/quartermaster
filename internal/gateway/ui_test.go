package gateway

// The live view's tests run its real handler on a listener of its own, beside the gateway's, as
// serve runs them, and read its event stream over a real connection.

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// uiFiles stands in for the built page: the handler serves whatever files it is given.
var uiFiles = fstest.MapFS{
	"index.html":      {Data: []byte("<!doctype html><title>live view</title>")},
	"assets/app-1.js": {Data: []byte("console.log('live')")},
}

// stream is an open event stream, read one event at a time.
type stream struct {
	t      *testing.T
	resp   *http.Response
	events chan map[string]any
	// raw collects every byte the stream carried, so a test can say what never appeared in it.
	raw    *lockedBuffer
	cancel context.CancelFunc
}

// watch opens the event stream with the given Authorization value and returns the answer when it
// is not a stream.
func (h *harness) watch(auth string) (*stream, *http.Response) {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, h.ui.URL+"/api/events", nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		h.t.Fatalf("opening the stream: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		cancel()
		return nil, resp
	}
	s := &stream{t: h.t, resp: resp, events: make(chan map[string]any, 1000), raw: &lockedBuffer{}, cancel: cancel}
	h.t.Cleanup(func() { cancel(); resp.Body.Close() })
	go func() {
		defer close(s.events)
		rd := bufio.NewReader(resp.Body)
		for {
			line, err := rd.ReadString('\n')
			_, _ = s.raw.Write([]byte(line))
			if err != nil {
				return
			}
			data, ok := strings.CutPrefix(strings.TrimRight(line, "\n"), "data: ")
			if !ok {
				continue
			}
			var e map[string]any
			if json.Unmarshal([]byte(data), &e) == nil {
				s.events <- e
			}
		}
	}()
	return s, resp
}

// next returns the next event of the given type, skipping ticks and any other type, or fails the
// test when none comes in time or the stream ends.
func (s *stream) next(typ string) map[string]any {
	s.t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case e, ok := <-s.events:
			if !ok {
				s.t.Fatalf("the stream ended while waiting for a %s event", typ)
			}
			if e["type"] == typ {
				return e
			}
		case <-deadline:
			s.t.Fatalf("no %s event within 5 seconds", typ)
		}
	}
}

// ended reports whether the stream closes within the time given.
func (s *stream) ended(within time.Duration) bool {
	deadline := time.After(within)
	for {
		select {
		case _, ok := <-s.events:
			if !ok {
				return true
			}
		case <-deadline:
			return false
		}
	}
}

// Only the viewer key and the administration key may watch. No key, a client's key and a key the
// gateway does not know are refused with 401 not_viewer: a client may use the gateway, but not
// see every other client use it. The snapshot says which key is watching.
func TestWatchingNeedsTheViewerOrAdministrationKey(t *testing.T) {
	h := setup(t, options{})
	for name, auth := range map[string]string{
		"no key":           "",
		"a client's key":   "Bearer " + h.key["app-a"],
		"an unknown key":   "Bearer qm_0000",
		"the key as basic": "Basic " + h.key["viewer"],
		"the word Bearer":  "Bearer ",
	} {
		s, resp := h.watch(auth)
		if s != nil {
			t.Errorf("%s: the stream opened", name)
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized || errorCode(t, string(body)) != "not_viewer" {
			t.Errorf("%s: got %d %s, want 401 not_viewer", name, resp.StatusCode, body)
		}
	}
	for who, as := range map[string]string{"viewer": "viewer", "admin": "admin"} {
		s, resp := h.watch("Bearer " + h.key[who])
		if s == nil {
			t.Fatalf("%s: got %d, want the stream", who, resp.StatusCode)
		}
		if ct := s.resp.Header.Get("Content-Type"); ct != "text/event-stream" {
			t.Errorf("%s: Content-Type %q", who, ct)
		}
		if got := s.next("snapshot")["as"]; got != as {
			t.Errorf("%s: snapshot says as %v, want %s", who, got, as)
		}
	}
}

// The live view's listener answers the page and its stream, never the model API: a client's
// request sent to it is not passed to a backend, whatever key it carries.
func TestTheLiveViewNeverServesTheModelAPI(t *testing.T) {
	h := setup(t, options{})
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/v1/chat/completions"},
		{http.MethodGet, "/v1/models"},
		{http.MethodPost, "/admin/pause"},
	} {
		req, _ := http.NewRequest(c.method, h.ui.URL+c.path, strings.NewReader(chat))
		req.Header.Set("Authorization", "Bearer "+h.key["app-a"])
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s %s on the live view: %d, want 404 or 405", c.method, c.path, resp.StatusCode)
		}
	}
	if n := h.back.calls.Load(); n != 0 {
		t.Errorf("the backend was called %d times through the live view", n)
	}
	if h.gw.sched.Paused() {
		t.Error("the live view's listener answered /admin/pause")
	}
}

// The snapshot describes the gateway as the manifest defines it, and holds the requests that
// finished before the page opened, with the fields of their log lines and no text and no key.
func TestTheSnapshotDescribesTheGatewayAndRecentRequests(t *testing.T) {
	const asked, answered = "zebra-question-marker", "zebra-answer-marker"
	h := setup(t, options{handle: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"`+answered+`"}}],"usage":{"prompt_tokens":7,"completion_tokens":9}}`)
	}})
	h.gw.SetBuild("build-x")
	if status, body := h.as("app-a", "/v1/chat/completions", `{"model":"general","messages":[{"role":"user","content":"`+asked+`"}]}`); status != http.StatusOK {
		t.Fatalf("got %d %s", status, body)
	}
	h.send(context.Background(), http.MethodPost, "/v1/chat/completions", "", chat).Body.Close()
	h.logged(2)

	s, resp := h.watch("Bearer " + h.key["viewer"])
	if s == nil {
		t.Fatalf("got %d", resp.StatusCode)
	}
	snap := s.next("snapshot")
	if snap["build"] != "build-x" || snap["paused"] != false {
		t.Errorf("build %v paused %v", snap["build"], snap["paused"])
	}
	pools, _ := json.Marshal(snap["pools"])
	// Decoded into maps and encoded again, each one's fields come out in name order.
	wantPools := `[{"backend":"local","model":"big-model","name":"big","roles":["general","ocr"],"slots":4},` +
		`{"backend":"local","model":"small-model","name":"small","roles":["fast"],"slots":4}]`
	if string(pools) != wantPools {
		t.Errorf("pools %s\nwant  %s", pools, wantPools)
	}
	clients, _ := json.Marshal(snap["clients"])
	wantClients := `[{"name":"app-a","roles":["general","ocr"],"waiting_limit":268435456,"weight":6},` +
		`{"name":"app-b","roles":["general"],"waiting_limit":1048576,"weight":3},` +
		`{"name":"app-c","roles":["general"],"waiting_limit":268435456,"weight":1}]`
	if string(clients) != wantClients {
		t.Errorf("clients %s\nwant    %s", clients, wantClients)
	}
	recent, _ := snap["recent"].([]any)
	if len(recent) != 2 {
		t.Fatalf("recent holds %d requests, want 2: %v", len(recent), snap["recent"])
	}
	served, refused := recent[0].(map[string]any), recent[1].(map[string]any)
	for k, v := range map[string]any{"client": "app-a", "role": "general", "outcome": "served", "status": float64(200),
		"model": "big-model", "path": "/v1/chat/completions", "prompt_tokens": float64(7), "completion_tokens": float64(9)} {
		if served[k] != v {
			t.Errorf("served request %s = %v, want %v", k, served[k], v)
		}
	}
	if refused["reason"] != "missing_key" || refused["client"] != "" || refused["path"] != "" {
		t.Errorf("refused request %v, want reason missing_key with no client and no path", refused)
	}
	for _, secret := range []string{asked, answered, h.key["app-a"], h.key["viewer"]} {
		if strings.Contains(s.raw.String(), secret) {
			t.Errorf("the stream carried %q", secret)
		}
	}
}

// A request is published as it starts to wait, as it starts running and as it finishes, under one
// id, so the page can move it from the queue to a slot and then to the log.
func TestTheStreamFollowsARequestThroughWaitRunAndDone(t *testing.T) {
	g := newGate()
	h := setup(t, options{bigSlots: 1, handle: g.handle})
	g.endWith(t)
	s, resp := h.watch("Bearer " + h.key["viewer"])
	if s == nil {
		t.Fatalf("got %d", resp.StatusCode)
	}
	s.next("snapshot")
	answered := make(chan int, 1)
	go func() {
		status, _ := h.as("app-b", "/v1/chat/completions", chat)
		answered <- status
	}()
	wait := s.next("wait")["live"].(map[string]any)
	if wait["client"] != "app-b" || wait["role"] != "general" || wait["pool"] != "big" || wait["state"] != "waiting" {
		t.Errorf("wait event %v", wait)
	}
	run := s.next("run")["live"].(map[string]any)
	if run["id"] != wait["id"] || run["state"] != "running" {
		t.Errorf("run event %v, want the same id %v running", run, wait["id"])
	}
	<-g.arrived
	g.let()
	if status := within(t, answered, "the answer"); status != http.StatusOK {
		t.Fatalf("got %d", status)
	}
	done := s.next("done")["record"].(map[string]any)
	if done["id"] != wait["id"] || done["outcome"] != "served" || done["client"] != "app-b" {
		t.Errorf("done event %v, want request %v served", done, wait["id"])
	}
}

// A page that opens while requests wait and run sees them in its snapshot, and a request that
// finished is no longer live.
func TestTheSnapshotHoldsWhatIsWaitingAndRunning(t *testing.T) {
	g := newGate()
	h := setup(t, options{bigSlots: 1, handle: g.handle})
	g.endWith(t)
	answers := make(chan int, 2)
	ask := func(client string) {
		go func() {
			status, _ := h.as(client, "/v1/chat/completions", chat)
			answers <- status
		}()
	}
	ask("app-a")
	<-g.arrived
	ask("app-c")
	waitFor(t, "app-c to wait", func() bool { return h.waiting("big", "app-c") == 1 })

	s, resp := h.watch("Bearer " + h.key["admin"])
	if s == nil {
		t.Fatalf("got %d", resp.StatusCode)
	}
	snap := s.next("snapshot")
	live, _ := snap["live"].([]any)
	states := map[string]string{}
	for _, l := range live {
		m := l.(map[string]any)
		states[m["client"].(string)] = m["state"].(string)
	}
	if len(live) != 2 || states["app-a"] != "running" || states["app-c"] != "waiting" {
		t.Errorf("live %v, want app-a running and app-c waiting", snap["live"])
	}
	if wb, _ := snap["waiting_bytes"].(map[string]any); wb["app-c"] != float64(len(chat)) {
		t.Errorf("waiting bytes %v, want app-c holding %d", snap["waiting_bytes"], len(chat))
	}
	g.let()
	<-g.arrived
	g.let()
	for range 2 {
		within(t, answers, "an answer")
	}
	s2, _ := h.watch("Bearer " + h.key["admin"])
	if live, _ := s2.next("snapshot")["live"].([]any); len(live) != 0 {
		t.Errorf("finished requests are still live: %v", live)
	}
}

// The pause switch on the live view's listener takes the administration key alone. Turned there
// or on the gateway's own listener, every watcher is told.
func TestThePauseSwitchIsForTheAdministrationKeyAndIsPublished(t *testing.T) {
	h := setup(t, options{})
	s, resp := h.watch("Bearer " + h.key["viewer"])
	if s == nil {
		t.Fatalf("got %d", resp.StatusCode)
	}
	s.next("snapshot")
	post := func(base, path, key string) int {
		req, _ := http.NewRequest(http.MethodPost, base+path, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, who := range []string{"viewer", "app-a"} {
		if status := post(h.ui.URL, "/api/pause", h.key[who]); status != http.StatusUnauthorized || h.gw.sched.Paused() {
			t.Errorf("%s pausing: %d, paused %v; want 401 and not paused", who, status, h.gw.sched.Paused())
		}
	}
	if status := post(h.ui.URL, "/api/pause", h.key["admin"]); status != http.StatusOK || !h.gw.sched.Paused() {
		t.Fatalf("admin pausing: %d, paused %v", status, h.gw.sched.Paused())
	}
	if e := s.next("paused"); e["paused"] != true {
		t.Errorf("paused event %v", e)
	}
	if status := post(h.front.URL, "/admin/resume", h.key["admin"]); status != http.StatusOK || h.gw.sched.Paused() {
		t.Fatalf("admin resuming on the gateway's listener: %d, paused %v", status, h.gw.sched.Paused())
	}
	if e := s.next("paused"); e["paused"] != false {
		t.Errorf("resumed event %v", e)
	}
}

// A tick each second carries the gateway's clock, the pause switch and the bytes each client has
// waiting.
func TestTheStreamTicks(t *testing.T) {
	h := setup(t, options{})
	h.gw.tickEvery = 20 * time.Millisecond
	s, _ := h.watch("Bearer " + h.key["viewer"])
	s.next("snapshot")
	e := s.next("tick")
	if _, ok := e["waiting_bytes"].(map[string]any); !ok || e["paused"] != false || e["now"] == nil {
		t.Errorf("tick %v", e)
	}
}

// A stop ends every stream at once, so the browsers watching cannot hold the stop open, and a
// stream asked for after it is refused with 503 stopping.
func TestAStopEndsEveryStream(t *testing.T) {
	h := setup(t, options{})
	s, _ := h.watch("Bearer " + h.key["viewer"])
	s.next("snapshot")
	h.gw.Stop()
	if !s.ended(2 * time.Second) {
		t.Fatal("the stream was still open 2 seconds after the stop")
	}
	_, resp := h.watch("Bearer " + h.key["viewer"])
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || errorCode(t, string(body)) != "stopping" {
		t.Errorf("watching after the stop: %d %s, want 503 stopping", resp.StatusCode, body)
	}
}

// A browser that falls too far behind is dropped, and its stream ends, so it reconnects to a
// fresh snapshot; one that keeps up is not affected.
func TestAWatcherThatFallsBehindIsDropped(t *testing.T) {
	hb := newHub()
	slow, _, _, _ := hb.watch()
	quick, _, _, _ := hb.watch()
	got := 0
	for i := range watcherBuffer + 10 {
		hb.done(Record{ID: uint64(i + 1)})
		for len(quick.ch) > 0 {
			<-quick.ch
			got++
		}
	}
	select {
	case <-slow.gone:
	default:
		t.Error("a watcher that read nothing was not dropped")
	}
	select {
	case <-quick.gone:
		t.Error("a watcher that kept up was dropped")
	default:
	}
	if got != watcherBuffer+10 {
		t.Errorf("the watcher that kept up got %d events, want %d", got, watcherBuffer+10)
	}

	// Over a connection: the stream of a dropped watcher ends.
	h := setup(t, options{})
	s, _ := h.watch("Bearer " + h.key["viewer"])
	s.next("snapshot")
	h.gw.hub.mu.Lock()
	for w := range h.gw.hub.watchers {
		delete(h.gw.hub.watchers, w)
		w.end()
	}
	h.gw.hub.mu.Unlock()
	if !s.ended(2 * time.Second) {
		t.Error("the stream of a dropped watcher stayed open")
	}
}

// The recent requests are the last recentSize, oldest first.
func TestRecentKeepsTheLastRequests(t *testing.T) {
	hb := newHub()
	for i := range recentSize + 10 {
		hb.done(Record{ID: uint64(i + 1)})
	}
	_, _, recent, _ := hb.watch()
	if len(recent) != recentSize || recent[0].ID != 11 || recent[len(recent)-1].ID != recentSize+10 {
		t.Errorf("recent holds %d, from %d to %d; want %d, from 11 to %d",
			len(recent), recent[0].ID, recent[len(recent)-1].ID, recentSize, recentSize+10)
	}
}

// The page's files are served without a key, since they hold nothing secret, with headers that
// keep the page to its own origin; a path that is no file is not found.
func TestThePageIsServedWithItsHeaders(t *testing.T) {
	h := setup(t, options{})
	for path, want := range map[string]int{"/": 200, "/assets/app-1.js": 200, "/no-such-file": 404} {
		resp, err := http.Get(h.ui.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, resp.StatusCode, want)
		}
		if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Errorf("%s: Content-Security-Policy %q", path, csp)
		}
		if path == "/" && (!strings.Contains(string(body), "live view") || resp.Header.Get("Cache-Control") != "no-cache") {
			t.Errorf("/: body %q, Cache-Control %q", body, resp.Header.Get("Cache-Control"))
		}
	}
}
