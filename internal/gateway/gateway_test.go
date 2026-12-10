package gateway

// These tests run the gateway's real handler in front of a fake backend that is a real HTTP
// server, so every request crosses two real connections as it would in use. Only the model
// server is replaced: it cannot run in a test, and what it answers is not what is under test.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KyleyHarris/quartermaster/internal/keys"
	"github.com/KyleyHarris/quartermaster/internal/manifest"
)

// lockedBuffer is the request log. The gateway writes it from many requests at once.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// entries returns the log's lines, each decoded.
func (b *lockedBuffer) entries(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		if line == "" {
			continue
		}
		var e map[string]any
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("log line is not JSON: %q", line)
		}
		out = append(out, e)
	}
	return out
}

// logged waits for the log to hold n entries and returns them. A request's entry is written as
// its handler ends, which can be just after the client has read the last byte of the answer.
func (h *harness) logged(n int) []map[string]any {
	h.t.Helper()
	waitFor(h.t, fmt.Sprintf("%d log entries", n), func() bool { return len(h.log.entries(h.t)) >= n })
	return h.log.entries(h.t)
}

// count tallies the values one field takes across log entries. Entries are counted rather than
// read in order, since each is written as its handler ends and two can land in either order.
func count(entries []map[string]any, field string) map[any]int {
	n := map[any]int{}
	for _, e := range entries {
		n[e[field]]++
	}
	return n
}

// seenRequest is what the fake backend received.
type seenRequest struct {
	path, query string
	header      http.Header
	body        []byte
}

// backend is the fake model server. Every request it gets is recorded before handle answers it.
type backend struct {
	srv   *httptest.Server
	mu    sync.Mutex
	seen  []seenRequest
	calls atomic.Int32
}

// plainAnswer is a non-streamed answer with token counts, as an OpenAI-style server sends one.
const plainAnswer = `{"id":"a1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"an answer"}}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`

func newBackend(t *testing.T, handle http.HandlerFunc) *backend {
	t.Helper()
	b := &backend{}
	if handle == nil {
		handle = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, plainAnswer)
		}
	}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		b.mu.Lock()
		b.seen = append(b.seen, seenRequest{path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone(), body: body})
		b.mu.Unlock()
		b.calls.Add(1)
		handle(w, r)
	}))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *backend) last(t *testing.T) seenRequest {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.seen) == 0 {
		t.Fatal("the backend got no request")
	}
	return b.seen[len(b.seen)-1]
}

// harness is one gateway in front of one fake backend, with a key for each client and the admin.
type harness struct {
	t     *testing.T
	gw    *Gateway
	front *httptest.Server
	// ui is the live view's listener, serving the files in uiFiles.
	ui   *httptest.Server
	back *backend
	log  *lockedBuffer
	key  map[string]string
}

type options struct {
	bigSlots int
	noAdmin  bool
	handle   http.HandlerFunc
	// backendURL replaces the fake backend's address, to point the gateway at nothing.
	backendURL string
}

// The test manifest: two models, a grade, a role through the grade, a role naming a model, and
// three clients at weights 6, 3 and 1. app-a may use general and ocr; app-b and app-c general.
// app-b may have 1 MiB waiting; the others have the default.
const testManifest = `
[backends.local]
kind = "openai"
url  = "%s/v1"

[models.big]
backend = "local"
id      = "big-model"
slots   = %d

[models.small]
backend = "local"
id      = "small-model"
slots   = 4

[grades.medium]
model    = "big"
defaults = { reasoning_effort = "none", temperature = 0.7 }

[roles.general]
grade    = "medium"
defaults = { temperature = 0.2 }

[roles.ocr]
model = "big"

[roles.fast]
model = "small"

%s

[clients.app-a]
key    = "%s"
weight = 6
roles  = ["general", "ocr"]

[clients.app-b]
key        = "%s"
weight     = 3
roles      = ["general"]
waiting_mb = 1

[clients.app-c]
key    = "%s"
weight = 1
roles  = ["general"]
`

func setup(t *testing.T, o options) *harness {
	t.Helper()
	if o.bigSlots == 0 {
		o.bigSlots = 4
	}
	h := &harness{t: t, back: newBackend(t, o.handle), log: &lockedBuffer{}, key: map[string]string{}}
	hash := map[string]string{}
	for _, name := range []string{"app-a", "app-b", "app-c", "admin", "viewer"} {
		k, hh, err := keys.New()
		if err != nil {
			t.Fatal(err)
		}
		h.key[name], hash[name] = k, hh
	}
	admin := `[admin]` + "\n" + `key = "` + hash["admin"] + `"`
	if o.noAdmin {
		admin = ""
	}
	admin += "\n[viewer]\nkey = \"" + hash["viewer"] + "\"\n"
	url := h.back.srv.URL
	if o.backendURL != "" {
		url = o.backendURL
	}
	m, err := manifest.Parse(fmt.Sprintf(testManifest, url, o.bigSlots, admin, hash["app-a"], hash["app-b"], hash["app-c"]))
	if err != nil {
		t.Fatal(err)
	}
	h.gw = New(m, h.log)
	h.front = httptest.NewServer(h.gw.Handler())
	t.Cleanup(h.front.Close)
	h.ui = httptest.NewServer(h.gw.UIHandler(uiFiles))
	t.Cleanup(h.ui.Close)
	return h
}

// send makes a request to the gateway with the given Authorization header value ("" for none).
// Several tests call it from their own goroutines, where a test may not stop itself, so a request
// that fails is reported as an error and answered with status 0 and an empty body.
func (h *harness) send(ctx context.Context, method, path, auth, body string) *http.Response {
	h.t.Helper()
	failed := &http.Response{StatusCode: 0, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}
	req, err := http.NewRequestWithContext(ctx, method, h.front.URL+path, strings.NewReader(body))
	if err != nil {
		h.t.Errorf("making the request: %v", err)
		return failed
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Errorf("sending the request: %v", err)
		return failed
	}
	return resp
}

// as sends a request as the named client and returns the status and body.
func (h *harness) as(client, path, body string) (int, string) {
	h.t.Helper()
	resp := h.send(context.Background(), http.MethodPost, path, "Bearer "+h.key[client], body)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// errorCode returns the code in an OpenAI-style error body.
func errorCode(t *testing.T, body string) string {
	t.Helper()
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &e); err != nil {
		t.Fatalf("not an error body: %q", body)
	}
	return e.Error.Code
}

const chat = `{"model":"general","messages":[{"role":"user","content":"hello"}]}`

// A request with no key, a key the manifest does not hold, the administration key, or a key sent
// any other way than as a bearer token is refused before the backend is reached (D-012): the key
// is how the gateway knows whose share a request uses.
func TestRequestsWithoutAClientKeyAreRefused(t *testing.T) {
	h := setup(t, options{})
	other, _, _ := keys.New()
	cases := []struct{ name, auth, code string }{
		{"no key", "", "missing_key"},
		{"a key the manifest does not hold", "Bearer " + other, "unknown_key"},
		{"the administration key", "Bearer " + h.key["admin"], "unknown_key"},
		{"a key sent as basic authentication", "Basic " + h.key["app-a"], "missing_key"},
		{"the word Bearer with no key", "Bearer ", "missing_key"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resp := h.send(context.Background(), http.MethodPost, "/v1/chat/completions", c.auth, chat)
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized || errorCode(t, string(body)) != c.code {
				t.Errorf("got %d %s, want 401 %s", resp.StatusCode, body, c.code)
			}
		})
	}
	if n := h.back.calls.Load(); n != 0 {
		t.Errorf("the backend was called %d times for refused requests", n)
	}
	// The log says which fault each was: no key, or a key the gateway does not know.
	entries := h.logged(len(cases))
	if got := count(entries, "reason"); got["missing_key"] != 3 || got["unknown_key"] != 2 || len(got) != 2 {
		t.Errorf("logged reasons %v, want three missing_key and two unknown_key", got)
	}
	if got := count(entries, "client"); got[""] != len(cases) {
		t.Errorf("logged clients %v, want none: no request was identified", got)
	}
}

// A role that does not exist gets the same refusal as one the client may not use, so a client
// cannot find out which roles exist beyond its own.
func TestRoleNotAllowedAndRoleUnknownLookTheSame(t *testing.T) {
	h := setup(t, options{})
	for _, role := range []string{"ocr", "no-such-role"} {
		status, body := h.as("app-b", "/v1/chat/completions", `{"model":"`+role+`"}`)
		if status != http.StatusForbidden || errorCode(t, body) != "role_not_allowed" {
			t.Errorf("role %s: got %d %s, want 403 role_not_allowed", role, status, body)
		}
	}
	if n := h.back.calls.Load(); n != 0 {
		t.Errorf("the backend was called %d times", n)
	}
	// The role a client typed is logged only once it is known to be allowed: before that it is
	// text the client chose freely.
	for _, e := range h.logged(2) {
		if e["role"] != "" {
			t.Errorf("a refused role was logged: %v", e)
		}
		if e["reason"] != "role_not_allowed" || e["client"] != "app-b" {
			t.Errorf("a refused role was logged as %v, want app-b and role_not_allowed", e)
		}
	}
}

// A body the gateway cannot read a role from is refused with 400 and never reaches the backend.
func TestMalformedRequestsAreRefused(t *testing.T) {
	h := setup(t, options{})
	for name, body := range map[string]string{
		"not JSON":              `{"model":`,
		"a JSON array":          `[{"model":"general"}]`,
		"JSON null":             `null`,
		"no model":              `{"messages":[]}`,
		"model not a string":    `{"model":7}`,
		"model an empty string": `{"model":""}`,
		"empty body":            ``,
	} {
		status, got := h.as("app-a", "/v1/chat/completions", body)
		if status != http.StatusBadRequest || errorCode(t, got) != "bad_request" {
			t.Errorf("%s: got %d %s, want 400 bad_request", name, status, got)
		}
	}
	if n := h.back.calls.Load(); n != 0 {
		t.Errorf("the backend was called %d times", n)
	}
	if got := count(h.logged(7), "reason"); got["bad_request"] != 7 {
		t.Errorf("logged reasons %v, want seven bad_request", got)
	}
}

// A request over the size limit is refused with 413, so one request cannot take the machine's
// memory; one at the limit is served.
func TestRequestSizeLimit(t *testing.T) {
	h := setup(t, options{})
	at := `{"model":"general","pad":"` + strings.Repeat("x", 100) + `"}`
	h.gw.maxBody = int64(len(at))
	if status, body := h.as("app-a", "/v1/chat/completions", at); status != http.StatusOK {
		t.Fatalf("a request at the limit: got %d %s", status, body)
	}
	over := `{"model":"general","pad":"` + strings.Repeat("x", 101) + `"}`
	if status, body := h.as("app-a", "/v1/chat/completions", over); status != http.StatusRequestEntityTooLarge || errorCode(t, body) != "request_too_large" {
		t.Errorf("one byte over: got %d %s, want 413 request_too_large", status, body)
	}
	if n := h.back.calls.Load(); n != 1 {
		t.Errorf("the backend was called %d times, want 1", n)
	}
	// The one served has no reason; only the gateway's own refusals carry one.
	if got := count(h.logged(2), "reason"); got[""] != 1 || got["request_too_large"] != 1 {
		t.Errorf("logged reasons %v, want one empty and one request_too_large", got)
	}
}

// What the backend gets: the model's id in place of the role, the defaults only where the request
// left a field out (the grade's, with the role's over them), every other field as sent, the path
// and query, and the client's headers except its key and cookies.
func TestTheBackendGetsTheResolvedRequest(t *testing.T) {
	h := setup(t, options{})
	// reasoning_effort is set by the request, so the grade's default must not replace it. The
	// numbers would change if the gateway decoded and re-encoded them as floating point.
	// The content holds characters HTML escaping would rewrite, and a \u escape the client chose.
	body := `{"model":"general","reasoning_effort":"high","seed":12345678901234567891,"top_p":1.50,"messages":[{"role":"user","content":"caf\u00e9 <b> & </b>"}]}`
	req, _ := http.NewRequest(http.MethodPost, h.front.URL+"/v1/chat/completions?api-version=2", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+h.key["app-a"])
	req.Header.Set("Cookie", "session=1")
	req.Header.Set("X-Trace", "t-1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	got := h.back.last(t)
	if got.path != "/v1/chat/completions" || got.query != "api-version=2" {
		t.Errorf("backend got path %q query %q", got.path, got.query)
	}
	if got.header.Get("Authorization") != "" || got.header.Get("Cookie") != "" {
		t.Errorf("the client's key or cookie reached the backend: %v", got.header)
	}
	if got.header.Get("X-Trace") != "t-1" {
		t.Errorf("an ordinary header was not passed on: %v", got.header)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(got.body, &fields); err != nil {
		t.Fatalf("backend body is not a JSON object: %s", got.body)
	}
	want := map[string]string{
		"model":            `"big-model"`,
		"reasoning_effort": `"high"`, // the request's own, not the grade's "none"
		"temperature":      `0.2`,    // the role's, over the grade's 0.7
		"seed":             `12345678901234567891`,
		"top_p":            `1.50`,
	}
	for k, v := range want {
		if string(fields[k]) != v {
			t.Errorf("backend got %s = %s, want %s", k, fields[k], v)
		}
	}
	if got := string(fields["messages"]); got != `[{"role":"user","content":"caf\u00e9 <b> & </b>"}]` {
		t.Errorf("messages changed on the way: %s", got)
	}
	if len(fields) != 6 {
		t.Errorf("backend got %d fields, want 6: %s", len(fields), got.body)
	}
}

// A role naming a model directly has no grade defaults to add.
func TestARoleNamingAModelAddsNoGradeDefaults(t *testing.T) {
	h := setup(t, options{})
	if status, body := h.as("app-a", "/v1/chat/completions", `{"model":"ocr"}`); status != http.StatusOK {
		t.Fatalf("got %d %s", status, body)
	}
	if got := string(h.back.last(t).body); got != `{"model":"big-model"}` {
		t.Errorf("backend got %s", got)
	}
}

// The answer reaches the client as the backend sent it: status, headers and body, for a success
// and for the backend's own error.
func TestTheAnswerPassesThroughUnchanged(t *testing.T) {
	answers := []struct {
		status int
		body   string
	}{
		{http.StatusOK, plainAnswer},
		{http.StatusUnprocessableEntity, `{"error":{"message":"context too long","code":"backend_said_no"}}`},
	}
	for _, a := range answers {
		h := setup(t, options{handle: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Backend", "yes")
			w.WriteHeader(a.status)
			_, _ = io.WriteString(w, a.body)
		}})
		resp := h.send(context.Background(), http.MethodPost, "/v1/chat/completions", "Bearer "+h.key["app-a"], chat)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != a.status || string(body) != a.body || resp.Header.Get("X-Backend") != "yes" {
			t.Errorf("got %d %q (X-Backend %q), want %d %q", resp.StatusCode, body, resp.Header.Get("X-Backend"), a.status, a.body)
		}
		e := h.logged(1)[0]
		if e["outcome"] != "served" || e["status"] != float64(a.status) {
			t.Errorf("log entry %v, want served with status %d", e, a.status)
		}
	}
}

// A streamed answer reaches the client a piece at a time: the backend does not send its second
// piece until the client has read the first, so a gateway that held the answer back would never
// finish.
func TestAStreamReachesTheClientAsItArrives(t *testing.T) {
	firstRead := make(chan struct{})
	h := setup(t, options{handle: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"one\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-firstRead:
		case <-time.After(5 * time.Second):
			return
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"two\"}}]}\n\ndata: [DONE]\n\n")
	}})
	resp := h.send(context.Background(), http.MethodPost, "/v1/chat/completions", "Bearer "+h.key["app-a"], `{"model":"general","stream":true}`)
	defer resp.Body.Close()
	r := bufio.NewReader(resp.Body)
	line, err := r.ReadString('\n')
	if err != nil || !strings.Contains(line, `"one"`) {
		t.Fatalf("first piece: %q, %v", line, err)
	}
	close(firstRead)
	rest, _ := io.ReadAll(r)
	if !strings.Contains(string(rest), `"two"`) || !strings.Contains(string(rest), "[DONE]") {
		t.Errorf("the rest of the stream did not arrive: %q", rest)
	}
}

// Token counts are logged when the answer reports them, for a plain answer and for a stream whose
// last event carries them, and are absent, not zero, when it does not (D-016).
func TestTokenCountsAreLoggedWhenReported(t *testing.T) {
	streamWith := "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":2}}\n\ndata: [DONE]\n\n"
	streamWithout := "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\ndata: [DONE]\n\n"
	cases := []struct {
		name, contentType, answer string
		prompt, completion        any
	}{
		{"plain answer", "application/json", plainAnswer, float64(11), float64(7)},
		{"stream with counts", "text/event-stream", streamWith, float64(4), float64(2)},
		{"stream without counts", "text/event-stream", streamWithout, nil, nil},
		{"plain answer without counts", "application/json", `{"choices":[]}`, nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := setup(t, options{handle: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", c.contentType)
				_, _ = io.WriteString(w, c.answer)
			}})
			if status, body := h.as("app-a", "/v1/chat/completions", chat); status != http.StatusOK {
				t.Fatalf("got %d %s", status, body)
			}
			e := h.logged(1)[0]
			if e["prompt_tokens"] != c.prompt || e["completion_tokens"] != c.completion {
				t.Errorf("logged prompt %v completion %v, want %v and %v", e["prompt_tokens"], e["completion_tokens"], c.prompt, c.completion)
			}
		})
	}
}

// The log records who used what and never what was said: no prompt, no answer, no key.
func TestTheLogHoldsNoTextAndNoKey(t *testing.T) {
	const asked, answered = "zebra-question-marker", "okapi-answer-marker"
	h := setup(t, options{handle: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"`+answered+`"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}})
	status, body := h.as("app-a", "/v1/chat/completions", `{"model":"general","messages":[{"role":"user","content":"`+asked+`"}]}`)
	if status != http.StatusOK || !strings.Contains(body, answered) {
		t.Fatalf("got %d %s", status, body)
	}
	// A path is text the caller chose. From a request that is refused, which anyone who can reach
	// the port can send, it is not logged.
	const pathMarker = "giraffe-path-marker"
	h.send(context.Background(), http.MethodPost, "/v1/"+pathMarker, "", chat).Body.Close()
	h.as("app-b", "/v1/"+pathMarker, `{"model":"ocr"}`)
	h.logged(3)
	log := h.log.String()
	for _, secret := range []string{asked, answered, h.key["app-a"], pathMarker} {
		if strings.Contains(log, secret) {
			t.Errorf("the log holds %q:\n%s", secret, log)
		}
	}
	e := h.log.entries(t)[0]
	// An authorised request's path is logged: it says which kind of call was made.
	want := map[string]any{"client": "app-a", "role": "general", "backend": "local", "model": "big-model", "outcome": "served", "path": "/v1/chat/completions"}
	for k, v := range want {
		if e[k] != v {
			t.Errorf("log %s = %v, want %v", k, e[k], v)
		}
	}
}

// A backend that does not answer gives the client 502, and the log says so.
func TestAnUnreachableBackendGives502(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	h := setup(t, options{backendURL: gone.URL})
	status, body := h.as("app-a", "/v1/chat/completions", chat)
	if status != http.StatusBadGateway || errorCode(t, body) != "backend_unreachable" {
		t.Errorf("got %d %s, want 502 backend_unreachable", status, body)
	}
	if e := h.logged(1)[0]; e["outcome"] != "backend_unreachable" || e["reason"] != "backend_unreachable" {
		t.Errorf("log entry %v", e)
	}
}

// gate is a backend that holds each request until let is called, and records how many it was
// running at once. Its held requests are let go when the test ends, so a gateway that broke the
// slot limit fails the test instead of leaving it hung on requests nothing will release.
type gate struct {
	done          chan struct{}
	release       chan struct{}
	arrived       chan string
	running, most atomic.Int32
}

func newGate() *gate {
	return &gate{release: make(chan struct{}), arrived: make(chan string, 100), done: make(chan struct{})}
}

// endWith lets every held request go when the test ends. It is called after setup, so it runs
// before the servers are closed: a server waits for its requests to finish when it closes.
func (g *gate) endWith(t *testing.T) { t.Cleanup(func() { close(g.done) }) }

func (g *gate) handle(w http.ResponseWriter, r *http.Request) {
	n := g.running.Add(1)
	for {
		m := g.most.Load()
		if n <= m || g.most.CompareAndSwap(m, n) {
			break
		}
	}
	body, _ := io.ReadAll(r.Body)
	g.arrived <- string(body)
	select {
	case <-g.release:
	case <-r.Context().Done():
	case <-g.done:
	}
	g.running.Add(-1)
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, plainAnswer)
}

// let lets one held request finish.
func (g *gate) let() { g.release <- struct{}{} }

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	waitUpTo(t, 5*time.Second, what, cond)
}

// waitUpTo is waitFor with its own deadline. A longer deadline cannot hide a failure, only give a
// slow machine the time it needs.
func waitUpTo(t *testing.T, limit time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (h *harness) waiting(pool, client string) int {
	return h.gw.sched.Status()[pool].Waiting[client]
}

// A model with one slot never runs two requests at once, and two roles on that model, one through
// a grade and one naming it, share the one slot (D-015).
func TestRolesOnOneModelShareItsSlots(t *testing.T) {
	g := newGate()
	h := setup(t, options{bigSlots: 1, handle: g.handle})
	g.endWith(t)
	var wg sync.WaitGroup
	for _, role := range []string{"general", "ocr", "general", "ocr"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.as("app-a", "/v1/chat/completions", `{"model":"`+role+`"}`)
		}()
	}
	for range 4 {
		<-g.arrived
		// The next request must not reach the backend while this one holds the slot.
		time.Sleep(20 * time.Millisecond)
		if n := g.running.Load(); n != 1 {
			t.Fatalf("%d requests running on a model with one slot", n)
		}
		g.let()
	}
	wg.Wait()
	if m := g.most.Load(); m != 1 {
		t.Errorf("at most %d ran at once, want 1", m)
	}
}

// A client that gives up while waiting leaves the queue, and one that leaves while running frees
// its slot, so neither holds up the requests behind it.
func TestAClientLeavingFreesItsPlace(t *testing.T) {
	g := newGate()
	h := setup(t, options{bigSlots: 1, handle: g.handle})
	g.endWith(t)

	// app-a holds the slot; app-b waits behind it, then gives up.
	go h.as("app-a", "/v1/chat/completions", chat)
	<-g.arrived
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := http.DefaultClient.Do(mustRequest(t, ctx, h.front.URL, h.key["app-b"], chat))
		if err == nil {
			resp.Body.Close()
		}
	}()
	waitFor(t, "app-b to wait", func() bool { return h.waiting("big", "app-b") == 1 })
	cancel()
	<-done
	waitFor(t, "app-b to leave the queue", func() bool { return h.waiting("big", "app-b") == 0 })
	g.let()

	// app-c's request now holds the slot, and its client leaves while it runs.
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		resp, err := http.DefaultClient.Do(mustRequest(t, ctx2, h.front.URL, h.key["app-c"], chat))
		if err == nil {
			resp.Body.Close()
		}
	}()
	<-g.arrived
	cancel2()
	<-done2

	// The slot is free again: the next request reaches the backend. It gives up after a while, so
	// a slot that was never freed fails the test instead of leaving the request waiting for ever.
	ctx3, cancel3 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel3()
	served := make(chan int, 1)
	go func() {
		resp, err := http.DefaultClient.Do(mustRequest(t, ctx3, h.front.URL, h.key["app-a"], chat))
		if err != nil {
			served <- 0
			return
		}
		resp.Body.Close()
		served <- resp.StatusCode
	}()
	select {
	case <-g.arrived:
		g.let()
	case <-ctx3.Done():
		t.Fatal("the slot was not freed by the client that left while running")
	}
	if status := <-served; status != http.StatusOK {
		t.Errorf("got %d", status)
	}
	outcomes := map[any]int{}
	for _, e := range h.logged(4) {
		outcomes[e["outcome"]]++
	}
	if outcomes["gave_up_waiting"] != 1 || outcomes["client_left"] != 1 {
		t.Errorf("log outcomes %v, want one gave_up_waiting and one client_left", outcomes)
	}
}

func mustRequest(t *testing.T, ctx context.Context, base, key, body string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		// Only a malformed address fails here, and the address is the test server's own. It is
		// called from goroutines, where a test may not stop itself.
		panic(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	return req
}

// The pause switch holds new work, the status shows it waiting, and resuming runs it.
func TestPauseHoldsWorkAndResumeRunsIt(t *testing.T) {
	h := setup(t, options{})
	adminDo := func(method, path string) (int, map[string]any) {
		resp := h.send(context.Background(), method, path, "Bearer "+h.key["admin"], "")
		defer resp.Body.Close()
		var v map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&v)
		return resp.StatusCode, v
	}
	if status, v := adminDo(http.MethodPost, "/admin/pause"); status != http.StatusOK || v["paused"] != true {
		t.Fatalf("pause: %d %v", status, v)
	}
	served := make(chan int, 1)
	go func() {
		status, _ := h.as("app-a", "/v1/chat/completions", chat)
		served <- status
	}()
	waitFor(t, "the request to wait", func() bool { return h.waiting("big", "app-a") == 1 })
	_, v := adminDo(http.MethodGet, "/admin/status")
	pools, _ := v["pools"].(map[string]any)
	big, _ := pools["big"].(map[string]any)
	waiting, _ := big["waiting"].(map[string]any)
	if v["paused"] != true || waiting["app-a"] != float64(1) {
		t.Errorf("status while paused: %v", v)
	}
	if n := h.back.calls.Load(); n != 0 {
		t.Fatalf("a request reached the backend while paused")
	}
	if status, v := adminDo(http.MethodPost, "/admin/resume"); status != http.StatusOK || v["paused"] != false {
		t.Fatalf("resume: %d %v", status, v)
	}
	select {
	case status := <-served:
		if status != http.StatusOK {
			t.Errorf("got %d after resume", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the held request did not run after resume")
	}
}

// Administration takes the administration key and nothing else, so a client key cannot stop
// other clients' work (D-012); with no administration key in the manifest nothing is allowed.
func TestAdministrationNeedsTheAdministrationKey(t *testing.T) {
	h := setup(t, options{})
	for _, auth := range []string{"", "Bearer " + h.key["app-a"]} {
		resp := h.send(context.Background(), http.MethodPost, "/admin/pause", auth, "")
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized || errorCode(t, string(body)) != "not_admin" {
			t.Errorf("auth %q: got %d %s, want 401 not_admin", auth, resp.StatusCode, body)
		}
	}
	if h.gw.sched.Paused() {
		t.Error("a refused pause paused the gateway")
	}

	none := setup(t, options{noAdmin: true})
	resp := none.send(context.Background(), http.MethodPost, "/admin/pause", "Bearer "+none.key["admin"], "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || none.gw.sched.Paused() {
		t.Errorf("with no administration key in the manifest: got %d, paused %v", resp.StatusCode, none.gw.sched.Paused())
	}
}

// The list of models names only the roles the client may use, never the models behind them.
func TestModelsListsOnlyTheClientsRoles(t *testing.T) {
	h := setup(t, options{})
	resp := h.send(context.Background(), http.MethodGet, "/v1/models", "Bearer "+h.key["app-a"], "")
	defer resp.Body.Close()
	var v struct {
		Data []struct{ ID string } `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, d := range v.Data {
		ids = append(ids, d.ID)
	}
	if strings.Join(ids, ",") != "general,ocr" {
		t.Errorf("app-a sees %v, want general and ocr", ids)
	}
	resp2 := h.send(context.Background(), http.MethodGet, "/v1/models", "", "")
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Errorf("models with no key: %d", resp2.StatusCode)
	}
	// Both are logged: a served listing shows a client is set up and can reach the gateway, and
	// a refused one says why. The refused one has no path, as no refused request does.
	entries := h.logged(2)
	byOutcome := map[any]map[string]any{}
	for _, e := range entries {
		byOutcome[e["outcome"]] = e
	}
	wants := map[string]map[string]any{
		"served":  {"status": float64(200), "client": "app-a", "path": "/v1/models", "reason": ""},
		"refused": {"status": float64(401), "client": "", "path": "", "reason": "missing_key"},
	}
	for outcome, want := range wants {
		e, ok := byOutcome[outcome]
		if !ok {
			t.Errorf("no %s listing was logged: %v", outcome, entries)
			continue
		}
		for k, v := range want {
			if e[k] != v {
				t.Errorf("%s listing logged %s = %v, want %v", outcome, k, e[k], v)
			}
		}
	}
}

// The health check answers without a key, so a start script can wait for the gateway.
func TestHealthNeedsNoKey(t *testing.T) {
	h := setup(t, options{})
	resp := h.send(context.Background(), http.MethodGet, "/healthz", "", "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("got %d", resp.StatusCode)
	}
}

// Three clients at weights 6, 3 and 1, each keeping the one slot busy, get about 60, 30 and 10
// percent of it through the real handler (D-003). The scheduler's own tests prove the rule on a
// hand-moved clock; this proves the gateway gives it each client's weight and the model's pool.
func TestThreeWeightedClientsGetTheirShares(t *testing.T) {
	if testing.Short() {
		t.Skip("runs for a few seconds")
	}
	h := setup(t, options{bigSlots: 1, handle: func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(10 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, plainAnswer)
	}})
	const total = 200
	var served atomic.Int32
	counts := map[string]*atomic.Int32{"app-a": {}, "app-b": {}, "app-c": {}}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	// Each client keeps three requests waiting at all times, so none is ever idle.
	for client := range counts {
		for range 3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
					}
					if status, _ := h.as(client, "/v1/chat/completions", chat); status == http.StatusOK {
						if served.Add(1) <= total {
							counts[client].Add(1)
						}
					}
				}
			}()
		}
	}
	// Needs about 2.5 seconds under -race on a fast machine; a shared runner can be far slower.
	waitUpTo(t, 60*time.Second, "the requests to be served", func() bool { return served.Load() >= total })
	close(stop)
	wg.Wait()
	want := map[string]float64{"app-a": 0.6, "app-b": 0.3, "app-c": 0.1}
	for client, share := range want {
		got := float64(counts[client].Load()) / total
		if got < share-0.07 || got > share+0.07 {
			t.Errorf("%s got %.0f%% of the slot, want about %.0f%%", client, got*100, share*100)
		}
	}
}

// A backend that breaks off part way through a stream leaves the client with a broken answer it
// can see is broken, never one that looks finished, and the log says so.
func TestABrokenStreamReachesTheClientBroken(t *testing.T) {
	h := setup(t, options{handle: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"one\"}}]}\n\n")
		w.(http.Flusher).Flush()
		// Drop the connection without ending the answer.
		panic(http.ErrAbortHandler)
	}})
	resp := h.send(context.Background(), http.MethodPost, "/v1/chat/completions", "Bearer "+h.key["app-a"], `{"model":"general","stream":true}`)
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if !strings.Contains(string(got), `"one"`) {
		t.Errorf("the piece sent before the break did not arrive: %q", got)
	}
	if err == nil {
		t.Error("the client read a broken stream to a clean end")
	}
	if e := h.logged(1)[0]; e["outcome"] != "backend_broke_off" {
		t.Errorf("log entry %v, want backend_broke_off", e)
	}
}

// A redirect from the backend is the backend's answer, passed back as it is, never followed by
// the gateway on the client's behalf.
func TestABackendRedirectIsPassedBack(t *testing.T) {
	h := setup(t, options{handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/elsewhere" {
			_, _ = io.WriteString(w, `{"followed":true}`)
			return
		}
		http.Redirect(w, r, "/v1/elsewhere", http.StatusTemporaryRedirect)
	}})
	req, _ := http.NewRequest(http.MethodPost, h.front.URL+"/v1/chat/completions", strings.NewReader(chat))
	req.Header.Set("Authorization", "Bearer "+h.key["app-a"])
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect || resp.Header.Get("Location") != "/v1/elsewhere" {
		t.Errorf("got %d to %q, want the backend's 307", resp.StatusCode, resp.Header.Get("Location"))
	}
	if n := h.back.calls.Load(); n != 1 {
		t.Errorf("the backend was called %d times, want 1", n)
	}
}

// The path reaches the backend as the client wrote it: an escaped character stays escaped, so
// it is neither read as the start of a query nor made into an address that cannot be sent.
func TestAnEscapedPathReachesTheBackendEscaped(t *testing.T) {
	h := setup(t, options{})
	for path, want := range map[string]string{"/v1/a%3Fb=1": "/v1/a?b=1", "/v1/a%20b": "/v1/a b"} {
		if status, body := h.as("app-a", path, chat); status != http.StatusOK {
			t.Errorf("%s: got %d %s", path, status, body)
			continue
		}
		got := h.back.last(t)
		if got.path != want || got.query != "" {
			t.Errorf("%s: backend got path %q query %q, want path %q and no query", path, got.path, got.query, want)
		}
	}
}

// A key sent in an X-Api-Key header, and any header the client named as belonging to its own
// connection, stops at the gateway; so does a header the backend's answer names as belonging to
// its connection.
func TestKeyAndConnectionHeadersStopAtTheGateway(t *testing.T) {
	h := setup(t, options{handle: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "X-Backend-Hop")
		w.Header().Set("X-Backend-Hop", "the backend's connection only")
		w.Header().Set("X-Backend", "yes")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, plainAnswer)
	}})
	req, _ := http.NewRequest(http.MethodPost, h.front.URL+"/v1/chat/completions", strings.NewReader(chat))
	req.Header.Set("Authorization", "Bearer "+h.key["app-a"])
	req.Header.Set("X-Api-Key", h.key["app-a"])
	req.Header.Set("Connection", "X-Hop")
	req.Header.Set("X-Hop", "this connection only")
	req.Header.Set("X-Trace", "t-2")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("X-Backend-Hop") != "" || resp.Header.Get("X-Backend") != "yes" {
		t.Errorf("client got X-Backend-Hop %q, X-Backend %q; want none and yes", resp.Header.Get("X-Backend-Hop"), resp.Header.Get("X-Backend"))
	}
	got := h.back.last(t).header
	if got.Get("X-Api-Key") != "" || got.Get("X-Hop") != "" {
		t.Errorf("backend got X-Api-Key %q, X-Hop %q", got.Get("X-Api-Key"), got.Get("X-Hop"))
	}
	if got.Get("X-Trace") != "t-2" {
		t.Errorf("an ordinary header was not passed on: %v", got)
	}
}

// sized is a request for the general role whose body is about n bytes.
func sized(n int) string {
	return `{"model":"general","pad":"` + strings.Repeat("x", n) + `"}`
}

// A client may have only so many bytes waiting (D-018). Past its limit it is refused with 429
// queue_full, while other clients still queue; a single request larger than the limit is
// admitted when the client has nothing waiting; and bytes that have run are free again.
func TestAClientOverItsWaitingLimitIsRefused(t *testing.T) {
	g := newGate()
	h := setup(t, options{bigSlots: 1, handle: g.handle})
	g.endWith(t)
	statuses := make(chan int, 10)
	ask := func(client, body string) {
		go func() {
			status, _ := h.as(client, "/v1/chat/completions", body)
			statuses <- status
		}()
	}
	// app-a holds the one slot.
	ask("app-a", chat)
	<-g.arrived
	// app-b, limit 1 MiB: 400 KB and 400 KB wait; a third 400 KB would make 1.2 MB.
	ask("app-b", sized(400<<10))
	waitFor(t, "app-b's first to wait", func() bool { return h.waiting("big", "app-b") == 1 })
	ask("app-b", sized(400<<10))
	waitFor(t, "app-b's second to wait", func() bool { return h.waiting("big", "app-b") == 2 })
	// Sent with a deadline: a gateway with no limit would queue it, and the test would wait on it.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	resp := h.send(ctx, http.MethodPost, "/v1/chat/completions", "Bearer "+h.key["app-b"], sized(400<<10))
	over, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(over), "queue_full") {
		t.Fatalf("app-b over its limit: got %d %s, want 429 queue_full", resp.StatusCode, over)
	}
	if got := resp.Header.Get("Retry-After"); got != "10" {
		t.Errorf("429 Retry-After %q, want 10", got)
	}
	// Another client is not held back by app-b's limit.
	ask("app-c", sized(400<<10))
	waitFor(t, "app-c to wait", func() bool { return h.waiting("big", "app-c") == 1 })
	// Let everything run: app-a, then each of the three that waited as it reaches the backend.
	g.let()
	for range 3 {
		within(t, g.arrived, "a waiting request to reach the backend")
		g.let()
	}
	for range 4 {
		if s := within(t, statuses, "a queued request's answer"); s != http.StatusOK {
			t.Errorf("a queued request got %d", s)
		}
	}
	// Nothing is waiting now, so one request larger than the whole limit is admitted.
	ask("app-a", chat)
	within(t, g.arrived, "app-a to reach the backend")
	ask("app-b", sized(1500<<10))
	waitFor(t, "the large request to wait", func() bool { return h.waiting("big", "app-b") == 1 })
	g.let()
	within(t, g.arrived, "the large request to reach the backend")
	g.let()
	for range 2 {
		if s := within(t, statuses, "an answer"); s != http.StatusOK {
			t.Errorf("got %d", s)
		}
	}
	// Seven requests: the one refused is logged with the reason app-b was sent.
	if got := count(h.logged(7), "reason"); got["queue_full"] != 1 || got[""] != 6 {
		t.Errorf("logged reasons %v, want one queue_full and six empty", got)
	}
}

// within receives from ch, or fails the test when nothing comes in time.
func within[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}

// A stop refuses every waiting request at once with 503 stopping, and every later one, while the
// request already running finishes and is served (D-018).
func TestStopRefusesWaitingAndFinishesRunning(t *testing.T) {
	g := newGate()
	h := setup(t, options{bigSlots: 1, handle: g.handle})
	g.endWith(t)
	running := make(chan int, 1)
	go func() {
		status, _ := h.as("app-a", "/v1/chat/completions", chat)
		running <- status
	}()
	<-g.arrived
	type answer struct {
		status int
		body   string
	}
	waiting := make(chan answer, 2)
	for _, c := range []string{"app-b", "app-c"} {
		go func() {
			status, body := h.as(c, "/v1/chat/completions", chat)
			waiting <- answer{status, body}
		}()
		waitFor(t, c+" to wait", func() bool { return h.waiting("big", c) == 1 })
	}
	h.gw.Stop()
	for range 2 {
		select {
		case a := <-waiting:
			if a.status != http.StatusServiceUnavailable || errorCode(t, a.body) != "stopping" {
				t.Errorf("a waiting request got %d %s, want 503 stopping", a.status, a.body)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a waiting request was not refused by the stop")
		}
	}
	after := h.send(context.Background(), http.MethodPost, "/v1/chat/completions", "Bearer "+h.key["app-b"], chat)
	afterBody, _ := io.ReadAll(after.Body)
	after.Body.Close()
	if after.StatusCode != http.StatusServiceUnavailable || errorCode(t, string(afterBody)) != "stopping" {
		t.Errorf("a request after the stop got %d %s", after.StatusCode, afterBody)
	}
	if got := after.Header.Get("Retry-After"); got != "10" {
		t.Errorf("503 Retry-After %q, want 10", got)
	}
	g.let()
	if status := <-running; status != http.StatusOK {
		t.Errorf("the running request got %d, want it served", status)
	}
	outcomes := map[any]int{}
	for _, e := range h.logged(4) {
		outcomes[e["outcome"]]++
	}
	if outcomes["stopped_waiting"] != 3 || outcomes["served"] != 1 {
		t.Errorf("log outcomes %v, want three stopped_waiting and one served", outcomes)
	}
	if got := count(h.logged(4), "reason"); got["stopping"] != 3 || got[""] != 1 {
		t.Errorf("logged reasons %v, want three stopping and one empty", got)
	}
}

// A running request whose connection the stop's shutdown ends is logged as cut off by the stop,
// not as its client leaving: the log says who ended it.
func TestARequestCutOffByTheStopIsLoggedAsThat(t *testing.T) {
	g := newGate()
	h := setup(t, options{bigSlots: 1, handle: g.handle})
	g.endWith(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := http.DefaultClient.Do(mustRequest(t, context.Background(), h.front.URL, h.key["app-a"], chat))
		if err == nil {
			resp.Body.Close()
		}
	}()
	<-g.arrived
	h.gw.Stop()
	// What the server's shutdown does once its time is up: mark the cut-off, close every connection.
	h.gw.CutOff()
	h.front.CloseClientConnections()
	<-done
	if e := h.logged(1)[0]; e["outcome"] != "cut_off_by_stop" {
		t.Errorf("log entry %v, want cut_off_by_stop", e)
	}
}

// unsized is a reader with no known length, so the client sends its body without declaring one.
type unsized struct{ r io.Reader }

func (u unsized) Read(p []byte) (int, error) { return u.r.Read(p) }

// A body sent without a declared length can use only the room its client has left in its
// waiting limit: past that it is refused with 429 queue_full, and within it the request waits
// counted at its real size (D-018).
func TestABodyOfNoDeclaredLengthUsesTheRoomLeft(t *testing.T) {
	g := newGate()
	h := setup(t, options{bigSlots: 1, handle: g.handle})
	g.endWith(t)
	go h.as("app-a", "/v1/chat/completions", chat)
	within(t, g.arrived, "app-a to hold the slot")
	go h.as("app-b", "/v1/chat/completions", sized(600<<10))
	waitFor(t, "app-b's first to wait", func() bool { return h.waiting("big", "app-b") == 1 })

	sendUnsized := func(ctx context.Context, body string) (int, string) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, h.front.URL+"/v1/chat/completions", unsized{strings.NewReader(body)})
		req.Header.Set("Authorization", "Bearer "+h.key["app-b"])
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	// 600 KB waits, so about 424 KB of the 1 MiB is left: a 600 KB body does not fit.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if status, body := sendUnsized(ctx, sized(600<<10)); status != http.StatusTooManyRequests || !strings.Contains(body, "queue_full") {
		t.Errorf("an undeclared body larger than the room left: got %d %s, want 429 queue_full", status, body)
	}
	// A 300 KB body fits, and waits.
	go sendUnsized(context.Background(), sized(300<<10))
	waitFor(t, "the undeclared body to wait", func() bool { return h.waiting("big", "app-b") == 2 })
	// It is counted at its size, not the room it was offered: 600 KB + 300 KB leaves room for
	// 100 KB more, and not for 200 KB.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel2()
	resp := h.send(ctx2, http.MethodPost, "/v1/chat/completions", "Bearer "+h.key["app-b"], sized(200<<10))
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("200 KB more after 900 KB waiting: got %d, want 429", resp.StatusCode)
	}
	go h.as("app-b", "/v1/chat/completions", sized(90<<10))
	waitFor(t, "90 KB more to wait", func() bool { return h.waiting("big", "app-b") == 3 })
}
