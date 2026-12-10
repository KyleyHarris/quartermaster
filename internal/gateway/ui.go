package gateway

// The live view's routes (D-023). They are served on a listener of their own, which answers the
// page and its event stream and nothing else: the model API is never reachable through it, so
// the live view can be opened to other machines while the model API stays on this one.

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"sort"
	"time"

	"github.com/KyleyHarris/quartermaster/internal/keys"
)

// UIHandler returns the live view's routes: the page's files, which hold nothing secret and need
// no key, the event stream, for the viewer key or the administration key, and the pause switch,
// for the administration key alone.
func (g *Gateway) UIHandler(files fs.FS) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/events", g.events)
	mux.HandleFunc("POST /api/pause", g.admin(func() { g.setPaused(true) }))
	mux.HandleFunc("POST /api/resume", g.admin(func() { g.setPaused(false) }))
	// Everything else is a file of the page, or not found. A path under /v1 is just a file that
	// does not exist here.
	mux.Handle("GET /", http.FileServerFS(files))
	return pageHeaders(mux)
}

// pageHeaders sets what a browser is told about every answer of the live view. The page loads
// only its own files and talks only to its own origin, so anything injected into it could
// neither load a script from elsewhere nor send what it sees anywhere. It may not be framed,
// and the address it was opened from is not passed on.
func pageHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; connect-src 'self'; img-src 'self' data:; "+
			"style-src 'self'; script-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		// The page itself is asked for again each time, so a new build is seen at once; its
		// other files carry their content's hash in their names and never change.
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			h.Set("Cache-Control", "no-cache")
		}
		next.ServeHTTP(w, r)
	})
}

// watcherAs says which key a request to watch carries: "admin", "viewer", or "" for none the
// live view accepts. A client's key is not accepted: a client may use the gateway, not watch
// every other client use it.
func (g *Gateway) watcherAs(r *http.Request) string {
	key := bearer(r)
	if key == "" {
		return ""
	}
	h := keys.Hash(key)
	switch {
	case g.m.AdminKey != "" && h == g.m.AdminKey:
		return "admin"
	case g.m.ViewerKey != "" && h == g.m.ViewerKey:
		return "viewer"
	}
	return ""
}

// poolView is one model and its slots, with the roles that run on it.
type poolView struct {
	Name    string   `json:"name"`
	Backend string   `json:"backend"`
	Model   string   `json:"model"`
	Slots   int      `json:"slots"`
	Roles   []string `json:"roles"`
}

// clientView is one client as the manifest defines it.
type clientView struct {
	Name         string   `json:"name"`
	Weight       int      `json:"weight"`
	Roles        []string `json:"roles"`
	WaitingLimit int64    `json:"waiting_limit"`
}

// snapshot is the first message on a stream: everything the page needs to draw itself, after
// which each event changes it.
type snapshot struct {
	Type    string           `json:"type"`
	Now     time.Time        `json:"now"`
	Started time.Time        `json:"started"`
	Build   string           `json:"build"`
	As      string           `json:"as"`
	Paused  bool             `json:"paused"`
	Pools   []poolView       `json:"pools"`
	Clients []clientView     `json:"clients"`
	Waiting map[string]int64 `json:"waiting_bytes"`
	Live    []Live           `json:"live"`
	Recent  []Record         `json:"recent"`
}

// tick is sent once a second: the gateway's clock, the pause switch and the bytes each client has
// waiting, which change too often to send as events. It also keeps the connection from looking
// idle to anything between the browser and the gateway.
type tick struct {
	Type    string           `json:"type"`
	Now     time.Time        `json:"now"`
	Paused  bool             `json:"paused"`
	Waiting map[string]int64 `json:"waiting_bytes"`
}

// waitingBytes copies the bytes each client has waiting.
func (g *Gateway) waitingBytes() map[string]int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make(map[string]int64, len(g.waiting))
	for c, n := range g.waiting {
		out[c] = n
	}
	return out
}

// views describes the manifest's models and clients for the page, in name order.
func (g *Gateway) views() ([]poolView, []clientView) {
	pools := make([]poolView, 0, len(g.m.Pools))
	for _, name := range sortedKeys(g.m.Pools) {
		p := g.m.Pools[name]
		// Never nil, so a model no role runs on is sent an empty list rather than null.
		roles := []string{}
		for _, r := range sortedKeys(g.m.Roles) {
			if g.m.Roles[r].Pool == name {
				roles = append(roles, r)
			}
		}
		pools = append(pools, poolView{Name: name, Backend: p.Backend, Model: p.Model, Slots: p.Slots, Roles: roles})
	}
	clients := make([]clientView, 0, len(g.m.Clients))
	for _, name := range sortedKeys(g.m.Clients) {
		c := g.m.Clients[name]
		clients = append(clients, clientView{Name: name, Weight: c.Weight, Roles: sortedKeys(c.Roles), WaitingLimit: c.WaitingLimit})
	}
	return pools, clients
}

// events is the live view's stream: a snapshot, then each change as it happens and a tick each
// second, as server-sent events, until the browser leaves, falls too far behind, or the gateway
// stops.
func (g *Gateway) events(w http.ResponseWriter, r *http.Request) {
	as := g.watcherAs(r)
	if as == "" {
		writeError(w, http.StatusUnauthorized, "authentication_error", "not_viewer", "this needs the viewer key or the administration key")
		g.log.Info("ui", "outcome", "refused", "path", r.URL.Path)
		return
	}
	wt, live, recent, ok := g.hub.watch()
	if !ok {
		w.Header().Set("Retry-After", retryAfter)
		writeError(w, http.StatusServiceUnavailable, "api_error", "stopping", "the gateway is stopping; watch again once it is back")
		return
	}
	defer g.hub.unwatch(wt)
	g.log.Info("ui", "outcome", "watching", "path", r.URL.Path, "as", as)
	defer g.log.Info("ui", "outcome", "left", "path", r.URL.Path, "as", as)

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	flush := http.NewResponseController(w)
	send := func(b []byte) bool {
		if _, err := w.Write(append(append([]byte("data: "), b...), '\n', '\n')); err != nil {
			return false
		}
		return flush.Flush() == nil
	}
	sendJSON := func(v any) bool {
		b, err := json.Marshal(v)
		return err == nil && send(b)
	}

	sort.Slice(live, func(i, j int) bool { return live[i].ID < live[j].ID })
	pools, clients := g.views()
	// The pause switch is read after the watcher joined, so a change made since then is either
	// in this value or in an event that follows it.
	if !sendJSON(snapshot{Type: "snapshot", Now: time.Now(), Started: g.started, Build: g.build, As: as,
		Paused: g.sched.Paused(), Pools: pools, Clients: clients, Waiting: g.waitingBytes(), Live: live, Recent: recent}) {
		return
	}
	ticker := time.NewTicker(g.tickEvery)
	defer ticker.Stop()
	for {
		select {
		case b := <-wt.ch:
			if !send(b) {
				return
			}
		case <-ticker.C:
			if !sendJSON(tick{Type: "tick", Now: time.Now(), Paused: g.sched.Paused(), Waiting: g.waitingBytes()}) {
				return
			}
		case <-wt.gone:
			// Dropped for falling behind, or the gateway is stopping. The browser starts again from
			// a fresh snapshot.
			return
		case <-r.Context().Done():
			return
		}
	}
}

// sortedKeys returns a map's keys in order, so the page lists things the same way every time.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
