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
}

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
		log:     slog.New(slog.NewJSONHandler(logTo, nil)),
		maxBody: defaultMaxBody,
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
	mux.HandleFunc("POST /admin/pause", g.admin(func() { g.sched.SetPaused(true) }))
	mux.HandleFunc("POST /admin/resume", g.admin(func() { g.sched.SetPaused(false) }))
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
// the gateway knows whose share a request uses (D-012).
func (g *Gateway) identify(w http.ResponseWriter, r *http.Request) (client string, ok bool) {
	key := bearer(r)
	if key == "" {
		writeError(w, http.StatusUnauthorized, "authentication_error", "missing_key",
			"send the client key as a bearer token in the Authorization header")
		return "", false
	}
	client, ok = g.byKey[keys.Hash(key)]
	if !ok {
		writeError(w, http.StatusUnauthorized, "authentication_error", "unknown_key", "the key is not one this gateway knows")
		return "", false
	}
	return client, true
}

// models lists the roles the client may ask for, in the shape an OpenAI-style client expects
// from its list of models. It names roles only, since a role is what a client asks for (D-002).
// It hides nothing: an answer passes on the backend's own model field unchanged.
func (g *Gateway) models(w http.ResponseWriter, r *http.Request) {
	client, ok := g.identify(w, r)
	if !ok {
		g.record(r, entry{outcome: "refused", status: http.StatusUnauthorized})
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
	wait, run                    time.Duration
	tok                          tokens
}

func (g *Gateway) record(r *http.Request, e entry) {
	attrs := []any{
		"outcome", e.outcome, "status", e.status, "path", e.path,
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
}

// serve handles a request for a model: every POST under /v1/.
func (g *Gateway) serve(w http.ResponseWriter, r *http.Request) {
	e := entry{outcome: "refused"}
	defer func() { g.record(r, e) }()
	refuse := func(status int, kind, code, message string) {
		e.status = status
		writeError(w, status, kind, code, message)
	}

	// 1. Identify.
	client, ok := g.identify(w, r)
	if !ok {
		e.status = http.StatusUnauthorized
		return
	}
	e.client = client
	c := g.m.Clients[client]

	// The whole body is read before anything else: the role is inside it, and the request is
	// sent on with the role replaced by the model, so it cannot be streamed through unread.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, g.maxBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			refuse(http.StatusRequestEntityTooLarge, "invalid_request_error", "request_too_large", "the request is larger than this gateway accepts")
			return
		}
		// The client went away or sent a broken body; there is nobody to answer.
		refuse(http.StatusBadRequest, "invalid_request_error", "bad_request", "the request body could not be read")
		return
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

	// 4. Wait or run. The wait ends when a slot is free or the client gives up.
	waitFrom := time.Now()
	release, err := g.sched.Acquire(r.Context(), rl.Pool, client, c.Weight)
	e.wait = time.Since(waitFrom)
	if err != nil {
		// The client went away while waiting. Nothing can be sent to it; the log says what happened.
		e.outcome = "gave_up_waiting"
		return
	}
	runFrom := time.Now()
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
