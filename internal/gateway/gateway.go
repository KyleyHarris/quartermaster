// Package gateway is the HTTP server clients talk to. It follows the path of a request set out
// in docs/design.md: identify the client by its key, check it may use the role it asks for,
// resolve the role to a backend and model, wait for a slot, pass the request on and the answer
// back, and record who used what.
//
// It knows nothing about the work (D-001). The one thing it reads in a request is the model
// field, which carries the role; it never looks at the text.
package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KyleyHarris/quartermaster/internal/keys"
	"github.com/KyleyHarris/quartermaster/internal/manifest"
	"github.com/KyleyHarris/quartermaster/internal/sched"
)

// Gateway serves one manifest. It is made once, by New, and is safe for concurrent requests.
type Gateway struct {
	m     *manifest.Manifest
	sched *sched.Scheduler
	// byKey finds a client from the hash of the key it sent. One lookup on every request is why
	// the manifest holds a plain hash (D-012).
	byKey map[string]string
	http  *http.Client
	log   *slog.Logger
	// maxBody is the largest request accepted. It is a field so the tests can lower it.
	maxBody int64
	// waiting is the request bytes each client has waiting for a slot, held to the client's
	// waiting limit (D-018). Every waiting request is held in memory, never on disk, since its
	// text may not be written anywhere.
	mu      sync.Mutex
	waiting map[string]int64
	// cutting is set by CutOff once the stop's time is up, so a running request whose connection
	// the shutdown then closes is logged as cut off by the stop. A client that leaves before that
	// moment is logged as leaving, stop or no stop.
	cutting atomic.Bool
	// active counts requests being handled, so the process can wait for each one's log line
	// before it exits.
	active atomic.Int64
	// hub publishes each request to the live view as it waits, runs and finishes (D-023).
	hub *hub
	// started is when the gateway was made, and build what it was built from, both for the live
	// view to show.
	started time.Time
	build   string
	// tickEvery is how often the live view is sent the clock and what is waiting. It is a field
	// so the tests can shorten it.
	tickEvery time.Duration
}

// retryAfter is the Retry-After, in seconds, sent with queue_full and stopping (D-018). The
// OpenAI clients retry a 429 and a 503 twice by default, after the time this header gives when
// it is at most 60 seconds, so a client of this gateway is patient for about 20 seconds: time
// for some of its queue to run, or for a supervised gateway to be started again.
const retryAfter = "10"

// The largest request body accepted. Requests carry images as text, so the limit is generous; it
// exists so one request cannot take the machine's memory.
const defaultMaxBody = 64 << 20

// New returns a gateway for a checked manifest. Each request's record is written to logTo as one
// JSON line.
func New(m *manifest.Manifest, logTo io.Writer) *Gateway {
	slots := map[string]int{}
	for name, p := range m.Pools {
		slots[name] = p.Slots
	}
	byKey := map[string]string{}
	for name, c := range m.Clients {
		byKey[c.KeyHash] = name
	}
	return &Gateway{
		m:     m,
		sched: sched.New(slots),
		byKey: byKey,
		// No overall timeout: a local request takes as long as it takes (D-010). A request ends
		// when the backend answers or the client goes away. A redirect is the backend's answer
		// and goes back to the client as it is: following it would send the client's request
		// somewhere the client never chose.
		http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		log:       slog.New(slog.NewJSONHandler(logTo, nil)),
		maxBody:   defaultMaxBody,
		waiting:   map[string]int64{},
		hub:       newHub(),
		started:   time.Now(),
		tickEvery: time.Second,
	}
}

// SetBuild names what the gateway was built from, for the live view. Call it before serving.
func (g *Gateway) SetBuild(build string) { g.build = build }

// setPaused turns the pause switch and tells the live view, from either listener.
func (g *Gateway) setPaused(paused bool) {
	g.sched.SetPaused(paused)
	g.hub.paused(paused)
}

// Stop starts the gateway's stop (D-018): every waiting request is refused at once with 503 and
// the code "stopping", and so is every later one, so their clients know to send them again
// rather than wait for an answer that cannot come. Running requests carry on; the server's own
// shutdown decides how long they have.
// The live view's streams end too, since a stream never ends on its own and would hold the
// stop for its whole time.
func (g *Gateway) Stop() {
	g.sched.Stop()
	g.hub.close()
}

// CutOff marks that the stop's time is up and the requests still running are about to have their
// connections closed, so each is logged as cut_off_by_stop. Call it just before closing them.
func (g *Gateway) CutOff() {
	g.cutting.Store(true)
}

// Wait waits up to d for every request being handled to finish and write its log line, and
// reports whether they all did. Closing a connection only starts a request's end, and a process
// that exits at once would lose the record of it.
func (g *Gateway) Wait(d time.Duration) bool {
	deadline := time.Now().Add(d)
	for g.active.Load() > 0 {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	return true
}

// claim takes room in a client's waiting limit for a request, before its body is read, so a
// flood is refused before its bodies take memory (measured: without this, twenty 50 MB requests
// refused for the limit still raised the gateway to 2.9 GB while they were read). A request that
// declares its length claims that. One that does not is given the room the client has left, up
// to the largest request, and the claim shrinks to its size once it is read. A client with
// nothing waiting can always claim, so one request of any accepted size can wait its turn.
// While a body of no declared length is read it holds all the room it was given, so another
// request from the same client in that moment may be refused one it would fit beside; the error
// is on the side of less memory, and lasts only as long as the read.
// It returns the bytes claimed and the most that may be read, or ok false when there is no room.
func (g *Gateway) claim(client string, declared, limit int64) (claimed, readLimit int64, ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	have := g.waiting[client]
	if declared >= 0 {
		if have > 0 && have+declared > limit {
			return 0, 0, false
		}
		g.waiting[client] += declared
		return declared, g.maxBody, true
	}
	room := g.maxBody
	if have > 0 {
		room = min(limit-have, g.maxBody)
		if room <= 0 {
			return 0, 0, false
		}
	}
	g.waiting[client] += room
	return room, room, true
}

// resize changes a claim to the size of the body actually read.
func (g *Gateway) resize(client string, from, to int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.waiting[client] += to - from
}

// leave takes a request's bytes off its client's waiting count, once it has a slot or has
// stopped waiting.
func (g *Gateway) leave(client string, size int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.waiting[client] -= size; g.waiting[client] <= 0 {
		delete(g.waiting, client)
	}
}

// Handler returns the gateway's routes.
func (g *Gateway) Handler() http.Handler {
	mux := http.NewServeMux()
	// Says only that the gateway is up, so a start script can wait for it without holding a key.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /v1/models", g.models)
	mux.HandleFunc("POST /v1/", g.serve)
	mux.HandleFunc("POST /admin/pause", g.admin(func() { g.setPaused(true) }))
	mux.HandleFunc("POST /admin/resume", g.admin(func() { g.setPaused(false) }))
	mux.HandleFunc("GET /admin/status", g.admin(func() {}))
	return mux
}

// bearer returns the key a request sent, or "" when it sent none in the expected form.
func bearer(r *http.Request) string {
	scheme, key, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(key)
}

// identify finds the client a request belongs to. A request with no key, or a key the manifest
// does not hold, is refused: it is never served as some default client, because the key is how
// the gateway knows whose share a request uses (D-012). On a refusal it returns the code the
// client was sent, so the log can say which of the two it was: a client sending no key and a
// client sending the wrong one are different faults to put right.
func (g *Gateway) identify(w http.ResponseWriter, r *http.Request) (client, refusal string, ok bool) {
	key := bearer(r)
	if key == "" {
		writeError(w, http.StatusUnauthorized, "authentication_error", "missing_key",
			"send the client key as a bearer token in the Authorization header")
		return "", "missing_key", false
	}
	client, ok = g.byKey[keys.Hash(key)]
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication_error", "unknown_key", "the key is not one this gateway knows")
		return "", "unknown_key", false
	}
	return client, "", true
}

// models lists the roles the client may ask for, in the shape an OpenAI-style client expects
// from its list of models. It names roles only, since a role is what a client asks for (D-002).
// It hides nothing: an answer passes on the backend's own model field unchanged.
// A listing is logged whether it is served or refused, because a client asking for the list is
// often the first sign that it is set up and can reach the gateway.
func (g *Gateway) models(w http.ResponseWriter, r *http.Request) {
	// Counted like a request for a model, so its log line is written before the process exits.
	g.active.Add(1)
	defer g.active.Add(-1)
	client, refusal, ok := g.identify(w, r)
	if !ok {
		g.record(r, entry{outcome: "refused", status: http.StatusUnauthorized, reason: refusal})
		return
	}
	roles := make([]string, 0, len(g.m.Clients[client].Roles))
	for role := range g.m.Clients[client].Roles {
		roles = append(roles, role)
	}
	sort.Strings(roles)
	data := make([]map[string]string, 0, len(roles))
	for _, role := range roles {
		data = append(data, map[string]string{"id": role, "object": "model", "owned_by": "quartermaster"})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
	// The path is the route's own, fixed by the mux, so it is not text the caller chose.
	g.record(r, entry{outcome: "served", status: http.StatusOK, path: r.URL.Path, client: client})
}

// entry is one line of the log: who, which role, where it ran, how long it waited and ran, and
// how many tokens. It has no field for text, so text cannot be logged by accident.
type entry struct {
	// path is set only once the request is authorised. Before that it is text anyone who can
	// reach the port chose, and the log holds no text a caller chose freely.
	path                         string
	client, role, backend, model string
	outcome                      string
	status                       int
	// reason is the error code the client was sent when the gateway itself refused or failed
	// the request (missing_key, unknown_key, role_not_allowed, queue_full, stopping, ...), and
	// empty otherwise. It is one of the gateway's own fixed codes, never text from the caller,
	// so it is logged for every refusal, before the client is known as well as after.
	reason    string
	wait, run time.Duration
	tok       tokens
	// id is the request's id in the live view once it started to wait, and 0 before.
	id uint64
}

func (g *Gateway) record(r *http.Request, e entry) {
	attrs := []any{
		"outcome", e.outcome, "status", e.status, "reason", e.reason, "path", e.path,
		"client", e.client, "role", e.role, "backend", e.backend, "model", e.model,
		"wait_ms", e.wait.Milliseconds(), "run_ms", e.run.Milliseconds(),
	}
	if e.tok.prompt != nil {
		attrs = append(attrs, "prompt_tokens", *e.tok.prompt)
	}
	if e.tok.completion != nil {
		attrs = append(attrs, "completion_tokens", *e.tok.completion)
	}
	g.log.Info("request", attrs...)
	// The live view gets the same fields as the log line, and nothing more.
	g.hub.done(Record{ID: e.id, Time: time.Now(), Outcome: e.outcome, Status: e.status, Reason: e.reason,
		Path: e.path, Client: e.client, Role: e.role, Backend: e.backend, Model: e.model,
		WaitMS: e.wait.Milliseconds(), RunMS: e.run.Milliseconds(),
		PromptTokens: e.tok.prompt, CompletionTokens: e.tok.completion})
}

// serve handles a request for a model: every POST under /v1/.
func (g *Gateway) serve(w http.ResponseWriter, r *http.Request) {
	// Counted until the log line is written: this defer runs last.
	g.active.Add(1)
	defer g.active.Add(-1)
	e := entry{outcome: "refused"}
	defer func() { g.record(r, e) }()
	// Every refusal the gateway answers itself goes through here, so the log's reason is always
	// the code the client was sent.
	refuse := func(status int, kind, code, message string) {
		e.status, e.reason = status, code
		writeError(w, status, kind, code, message)
	}

	// 1. Identify.
	client, refusal, ok := g.identify(w, r)
	if !ok {
		e.status, e.reason = http.StatusUnauthorized, refusal
		return
	}
	e.client = client
	c := g.m.Clients[client]

	if r.ContentLength > g.maxBody {
		refuse(http.StatusRequestEntityTooLarge, "invalid_request_error", "request_too_large", "the request is larger than this gateway accepts")
		return
	}
	// A client may hold only so many bytes waiting (D-018); room is claimed before the body is
	// read. Past its limit the client is told to send the request again later, with a
	// Retry-After the OpenAI clients wait for. The body is read to nothing first, so the
	// client hears the answer instead of losing its connection part way through sending.
	queueFull := func() {
		w.Header().Set("Retry-After", retryAfter)
		refuse(http.StatusTooManyRequests, "rate_limit_error", "queue_full",
			"this client already has as much waiting as it may; send the request again once some has run")
	}
	claimed, readLimit, ok := g.claim(client, r.ContentLength, c.WaitingLimit)
	if !ok {
		_, _ = io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, g.maxBody))
		queueFull()
		return
	}
	holding := true
	defer func() {
		if holding {
			g.leave(client, claimed)
		}
	}()

	// The whole body is read before anything else: the role is inside it, and the request is
	// sent on with the role replaced by the model, so it cannot be streamed through unread.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, readLimit))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) && readLimit < g.maxBody {
			// A body of no declared length that outgrew the room its client had left.
			queueFull()
			return
		}
		if errors.As(err, &tooBig) {
			refuse(http.StatusRequestEntityTooLarge, "invalid_request_error", "request_too_large", "the request is larger than this gateway accepts")
			return
		}
		// The client went away or sent a broken body; there is nobody to answer.
		refuse(http.StatusBadRequest, "invalid_request_error", "bad_request", "the request body could not be read")
		return
	}
	if r.ContentLength < 0 {
		g.resize(client, claimed, int64(len(body)))
		claimed = int64(len(body))
	}
	// Each field is kept as the bytes it arrived in, so nothing the gateway does not touch can be
	// changed by passing through it: numbers are never rounded through floating point, and text
	// keeps its characters. The JSON around the values is written again: fields in name order,
	// the whitespace between a value's parts removed, and a field named twice kept once, with
	// its last value.
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil || fields == nil {
		refuse(http.StatusBadRequest, "invalid_request_error", "bad_request", "the request body must be a JSON object")
		return
	}
	var role string
	if json.Unmarshal(fields["model"], &role) != nil || role == "" {
		refuse(http.StatusBadRequest, "invalid_request_error", "bad_request", "the model field must name a role")
		return
	}

	// 2. Authorise. A role that does not exist gets the same answer as one the client may not
	// use, so a client cannot learn which roles exist beyond its own.
	if !c.Roles[role] {
		refuse(http.StatusForbidden, "permission_error", "role_not_allowed", "this client may not use the role "+quote(role))
		return
	}
	// Only now are the role and the path written to the log: before this they are whatever the
	// caller typed, and the log holds no text a caller chose freely.
	e.role, e.path = role, r.URL.Path

	// 3. Resolve. The role becomes the backend's model, and the role's defaults fill in what
	// the request left out; they never replace what it set. The defaults were encoded when the
	// manifest was read, which refuses one that cannot be.
	rl := g.m.Roles[role]
	e.backend, e.model = rl.Backend, rl.Model
	fields["model"] = rl.ModelJSON
	for k, raw := range rl.DefaultsJSON {
		if _, set := fields[k]; !set {
			fields[k] = raw
		}
	}
	out, err := encode(fields)
	if err != nil {
		refuse(http.StatusInternalServerError, "api_error", "internal_error", "the request could not be prepared")
		return
	}

	// 4. Wait or run. The wait ends when a slot is free, the client gives up or the gateway
	// stops. Either way the request is no longer waiting, and its claim is given back.
	waitFrom := time.Now()
	e.id = g.hub.waiting(client, role, rl.Pool)
	release, err := g.sched.Acquire(r.Context(), rl.Pool, client, c.Weight)
	g.leave(client, claimed)
	holding = false
	e.wait = time.Since(waitFrom)
	if errors.Is(err, sched.ErrStopping) {
		e.outcome = "stopped_waiting"
		w.Header().Set("Retry-After", retryAfter)
		refuse(http.StatusServiceUnavailable, "api_error", "stopping",
			"the gateway is stopping; send the request again once it is back")
		return
	}
	if err != nil {
		// The client went away while waiting. Nothing can be sent to it; the log says what happened.
		e.outcome = "gave_up_waiting"
		return
	}
	runFrom := time.Now()
	g.hub.running(e.id, e.wait)
	// The slot is held until the last byte of the answer has gone, because that is how long the
	// model is busy with it.
	defer func() {
		e.run = time.Since(runFrom)
		release()
	}()

	status, tok, err := g.forward(r.Context(), w, r, g.m.Backends[rl.Backend].URL, out)
	e.status, e.tok = status, tok
	switch {
	case err == nil:
		e.outcome = "served"
	case r.Context().Err() != nil && g.cutting.Load():
		// The gateway is going away and its shutdown ended the request's connection.
		e.outcome = "cut_off_by_stop"
	case r.Context().Err() != nil:
		e.outcome = "client_left"
	case status == 0:
		// Nothing has been sent yet, so the client can be told.
		e.outcome = "backend_unreachable"
		refuse(http.StatusBadGateway, "api_error", "backend_unreachable", "the backend for the role "+quote(role)+" did not answer")
	default:
		// The answer broke off part way. Its status has gone already, and returning would end it
		// as if it were whole: net/http would close a stream with its normal last chunk. Aborting
		// the handler drops the connection instead, so the client sees a broken answer. The
		// deferred release and record still run as the abort passes.
		e.outcome = "backend_broke_off"
		panic(http.ErrAbortHandler)
	}
}

// Headers that describe one connection, not the request, and so are never passed on.
var hopByHop = map[string]bool{
	"Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true, "Proxy-Authorization": true,
	"Te": true, "Trailer": true, "Transfer-Encoding": true, "Upgrade": true,
}

// Request headers that stop at the gateway. The client's key is the gateway's, never the
// backend's, in whichever header a client sends it. The length is set again for the changed
// body. Compression is left to the gateway's own connection to the backend, so the answer can be
// read for its token counts.
var notForwarded = map[string]bool{
	"Authorization": true, "X-Api-Key": true, "Cookie": true, "Content-Length": true,
	"Accept-Encoding": true, "Host": true,
}

// connectionOnly returns the headers a message's Connection header names: like the hop-by-hop
// headers, they describe that one connection and are not passed on.
func connectionOnly(h http.Header) map[string]bool {
	named := map[string]bool{}
	for _, v := range h.Values("Connection") {
		for _, name := range strings.Split(v, ",") {
			if name = strings.TrimSpace(name); name != "" {
				named[http.CanonicalHeaderKey(name)] = true
			}
		}
	}
	return named
}

// forward sends the prepared request to the backend and copies the answer to the client as it
// arrives, so a streamed answer reaches the client piece by piece. It returns the status sent to
// the client, or 0 when nothing was sent, and the token counts the answer reported.
func (g *Gateway) forward(ctx context.Context, w http.ResponseWriter, r *http.Request, base string, body []byte) (int, tokens, error) {
	// The backend's address ends at its API root (".../v1"); the request's path starts there. The
	// path is taken as the client escaped it, so an escaped "?" stays part of the path.
	url := base + strings.TrimPrefix(r.URL.EscapedPath(), "/v1")
	if r.URL.RawQuery != "" {
		url += "?" + r.URL.RawQuery
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, tokens{}, err
	}
	named := connectionOnly(r.Header)
	for name, values := range r.Header {
		if hopByHop[name] || notForwarded[name] || named[name] {
			continue
		}
		req.Header[name] = values
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return 0, tokens{}, err
	}
	defer resp.Body.Close()

	named = connectionOnly(resp.Header)
	for name, values := range resp.Header {
		if hopByHop[name] || named[name] {
			continue
		}
		w.Header()[name] = values
	}
	w.WriteHeader(resp.StatusCode)

	sniff := &sniffer{stream: strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")}
	flush := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, err := w.Write(buf[:n]); err != nil {
				return resp.StatusCode, sniff.done(), err
			}
			// Sent on at once: a streamed answer held back until a buffer filled would arrive
			// in bursts, or all at the end.
			_ = flush.Flush()
			_, _ = sniff.Write(buf[:n])
		}
		if readErr == io.EOF {
			return resp.StatusCode, sniff.done(), nil
		}
		if readErr != nil {
			return resp.StatusCode, sniff.done(), readErr
		}
	}
}

// admin wraps an action only the administration key may take, then reports the gateway's state.
// It is a separate key so that a client key cannot stop other clients' work (D-012).
func (g *Gateway) admin(act func()) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := bearer(r)
		// With no administration key in the manifest nothing can match, so nothing is allowed.
		if key == "" || g.m.AdminKey == "" || keys.Hash(key) != g.m.AdminKey {
			writeError(w, http.StatusUnauthorized, "authentication_error", "not_admin", "this needs the administration key")
			g.log.Info("admin", "outcome", "refused", "path", r.URL.Path)
			return
		}
		act()
		g.log.Info("admin", "outcome", "done", "path", r.URL.Path, "paused", g.sched.Paused())
		writeJSON(w, http.StatusOK, map[string]any{"paused": g.sched.Paused(), "pools": g.sched.Status()})
	}
}

// encode writes the request's fields back as JSON without the HTML escaping json.Marshal adds,
// which would turn every <, > and & in a prompt into a \u escape: the same value to a parser,
// but not the bytes the client sent.
func encode(fields map[string]json.RawMessage) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(fields); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

func quote(s string) string { return `"` + s + `"` }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError answers in the shape an OpenAI-style client already reads errors in, with a code
// that says which refusal it was.
func writeError(w http.ResponseWriter, status int, kind, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"message": message, "type": kind, "code": code}})
}
