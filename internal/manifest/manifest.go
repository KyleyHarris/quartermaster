// Package manifest reads and checks the one TOML file that describes a gateway: its backends,
// models, local grades, roles and clients (D-009, D-015).
//
// The check is strict on purpose. The manifest is edited by hand and decides who may use what,
// so a key the gateway does not understand is an error, never something skipped: a misspelt
// setting that was silently ignored would leave the gateway running with a default nobody chose.
package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/KyleyHarris/quartermaster/internal/keys"
)

// Manifest is a checked manifest. Load is the only way to get one, so every value in it has
// passed the rules below.
type Manifest struct {
	Backends map[string]Backend
	Roles    map[string]Role
	Clients  map[string]Client
	// AdminKey is the hash of the administration key, or empty when the manifest names none, in
	// which case nothing can pause the gateway.
	AdminKey string
	// ViewerKey is the hash of the viewer key, or empty when the manifest names none. It lets a
	// person watch the gateway's live view and do nothing else: it cannot send a request or
	// pause the gateway, so it can be kept in a browser with less care than the administration key.
	ViewerKey string
	// Pools holds one entry for each model in the manifest, under the model's name there: the
	// slots belong to the model, not to a role or a grade, so everything on one model shares them.
	Pools map[string]Pool
}

// Backend is something on the machine that can serve a role.
type Backend struct {
	Kind string
	// URL is the base the gateway adds a request's path to, with any trailing slash removed.
	URL string
}

// Role is a named capability a client asks for in a request's model field (D-002), resolved to
// the model it runs on, whether it named that model or reached it through a grade (D-015).
type Role struct {
	Backend string
	// Model is the model's id at its backend: what the request's model field becomes.
	Model string
	// Grade is the local grade the role names, or empty when it names a model directly.
	Grade string
	// Defaults fill in what a request leaves out. They never replace what it set. They are the
	// grade's defaults with the role's own over them, key by key.
	Defaults map[string]any
	// DefaultsJSON is Defaults as the JSON each value is sent as, encoded once here so a value
	// that cannot be sent refuses the manifest instead of being dropped from every request.
	DefaultsJSON map[string]json.RawMessage
	// ModelJSON is Model as the JSON string the request's model field becomes.
	ModelJSON json.RawMessage
	// Pool is the key into Manifest.Pools for the model this role runs on: the model's name in
	// the manifest.
	Pool string
}

// Client is a program allowed to send requests (D-012).
type Client struct {
	KeyHash string
	Weight  int
	// WaitingLimit is the most request bytes the client may have waiting for slots at once
	// (D-018). A request that would take it over is refused, unless the client has nothing
	// waiting, so a single request of any accepted size can always wait its turn.
	WaitingLimit int64
	// Roles is the set of roles the client may ask for.
	Roles map[string]bool
}

// Pool is one loaded model and the number of requests it runs at once. Model is its id at the
// backend.
type Pool struct {
	Backend string
	Model   string
	Slots   int
}

// The file's own shape. Pointers mark what a value's absence must be told apart from its zero.
type file struct {
	Backends map[string]fileBackend `toml:"backends"`
	Models   map[string]fileModel   `toml:"models"`
	Grades   map[string]fileGrade   `toml:"grades"`
	Roles    map[string]fileRole    `toml:"roles"`
	Clients  map[string]fileClient  `toml:"clients"`
	Admin    *fileAdmin             `toml:"admin"`
	Viewer   *fileAdmin             `toml:"viewer"`
}

type fileBackend struct {
	Kind string `toml:"kind"`
	URL  string `toml:"url"`
}

type fileModel struct {
	Backend string `toml:"backend"`
	ID      string `toml:"id"`
	Slots   *int   `toml:"slots"`
}

type fileGrade struct {
	Model    string         `toml:"model"`
	Defaults map[string]any `toml:"defaults"`
}

type fileRole struct {
	Grade    string         `toml:"grade"`
	Model    string         `toml:"model"`
	Defaults map[string]any `toml:"defaults"`
}

type fileClient struct {
	Key       string   `toml:"key"`
	Weight    *int     `toml:"weight"`
	Roles     []string `toml:"roles"`
	Cloud     *bool    `toml:"cloud"`
	WaitingMB *int     `toml:"waiting_mb"`
}

// DefaultWaitingMB is a client's waiting limit when the manifest gives none (D-018). Measured,
// a waiting request costs the gateway about three times its size in memory at its peak, so this
// holds one client's flood to under a gigabyte while leaving room for thousands of text requests
// or a batch of a hundred and more images.
const DefaultWaitingMB = 256

// MaxWaitingMB is the largest waiting_mb accepted: a terabyte, beyond any one machine's memory,
// so no real limit is refused, and far below the size at which the limit in bytes would overflow
// and silently become one request at a time.
const MaxWaitingMB = 1 << 20

// fileAdmin is a section that holds one key and nothing else: [admin] and [viewer].
type fileAdmin struct {
	Key string `toml:"key"`
}

// name is the shape of a backend, model, grade, role or client name: it appears in the log and in requests,
// so it is kept to what needs no quoting anywhere.
var name = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// cloudPrefix is reserved for the roles that ask for a cloud level (D-005). A local role may not
// take such a name, or a request meant to stay on the machine could not be told from one that
// asks to leave it.
const cloudPrefix = "cloud-"

// Load reads and checks the manifest at path. Every problem found is reported, not only the
// first, so a manifest is fixed in one pass.
func Load(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(string(data))
}

// Parse checks manifest text. It is Load without the file, for the tests.
func Parse(text string) (*Manifest, error) {
	var f file
	meta, err := toml.Decode(text, &f)
	if err != nil {
		return nil, fmt.Errorf("manifest is not valid TOML: %w", err)
	}

	var problems []string
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	// Cloud providers and levels are part of the design and are not built yet (D-010). Saying so
	// by name is better than the general message: the manifest is right, the program is behind.
	for _, key := range meta.Undecoded() {
		top := key[0]
		switch {
		case top == "providers" || top == "levels":
			bad("%s: cloud providers and levels are not supported by this version", key)
		case top == "roles" && len(key) == 3 && key[2] == "level":
			bad("%s: overflow to a cloud level is not supported by this version", key)
		default:
			bad("%s: unknown setting", key)
		}
	}

	m := &Manifest{
		Backends: map[string]Backend{},
		Roles:    map[string]Role{},
		Clients:  map[string]Client{},
		Pools:    map[string]Pool{},
	}

	// Two backends at one address would let one loaded model be two models here, with two sets
	// of slots, so the backend would be asked to run more at once than either says.
	addresses := map[string]string{}
	for _, n := range sorted(f.Backends) {
		b := f.Backends[n]
		where := "backends." + n
		if prev, ok := addresses[strings.TrimRight(b.URL, "/")]; ok && b.URL != "" {
			bad("%s: url is the same as backends.%s", where, prev)
		} else {
			addresses[strings.TrimRight(b.URL, "/")] = n
		}
		if !name.MatchString(n) {
			bad("%s: a name is lower-case letters, digits and hyphens", where)
		}
		// One kind exists so far. It is still stated, so a second kind can be added without
		// changing what an existing manifest means.
		if b.Kind != "openai" {
			bad("%s: kind must be \"openai\", got %q", where, b.Kind)
		}
		u, err := url.Parse(b.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			bad("%s: url must be an http or https address, got %q", where, b.URL)
		}
		m.Backends[n] = Backend{Kind: b.Kind, URL: strings.TrimRight(b.URL, "/")}
	}

	// A model is one loaded model on a backend and the number of requests it runs at once. The
	// number is required: it is what the entry is for, and a guessed one would leave the model
	// running with a value nobody chose (D-015).
	loaded := map[string]string{} // backend and id -> the first model entry naming them
	for _, n := range sorted(f.Models) {
		md := f.Models[n]
		where := "models." + n
		if !name.MatchString(n) {
			bad("%s: a name is lower-case letters, digits and hyphens", where)
		}
		if _, ok := f.Backends[md.Backend]; !ok {
			bad("%s: backend %q is not defined", where, md.Backend)
		}
		if md.ID == "" {
			bad("%s: id is missing", where)
		}
		slots := 0
		switch {
		case md.Slots == nil:
			bad("%s: slots is missing", where)
		case *md.Slots < 1:
			bad("%s: slots must be at least 1, got %d", where, *md.Slots)
		default:
			slots = *md.Slots
		}
		// Two entries for one loaded model would give it two sets of slots, and the backend would
		// be asked to run more at once than either entry says.
		if md.ID != "" {
			at := md.Backend + "/" + md.ID
			if prev, ok := loaded[at]; ok {
				bad("%s: model %q on backend %q is already models.%s", where, md.ID, md.Backend, prev)
			} else {
				loaded[at] = n
			}
		}
		m.Pools[n] = Pool{Backend: md.Backend, Model: md.ID, Slots: slots}
	}

	// A grade is a model and the settings it runs with (D-015). The manifest's owner names the
	// grades and chooses how many; nothing here expects any particular one.
	for _, n := range sorted(f.Grades) {
		g := f.Grades[n]
		where := "grades." + n
		if !name.MatchString(n) {
			bad("%s: a name is lower-case letters, digits and hyphens", where)
		}
		if g.Model == "" {
			bad("%s: model is missing", where)
		} else if _, ok := f.Models[g.Model]; !ok {
			bad("%s: model %q is not defined", where, g.Model)
		}
		// The grade decides the model. A default that set it would be a second, hidden answer.
		if _, ok := g.Defaults["model"]; ok {
			bad("%s: defaults may not set model", where)
		}
		checkSendable(where, g.Defaults, bad)
	}

	// A role names a grade or a model, never both, so there is one answer to what it runs on.
	for _, n := range sorted(f.Roles) {
		r := f.Roles[n]
		where := "roles." + n
		if !name.MatchString(n) {
			bad("%s: a name is lower-case letters, digits and hyphens", where)
		}
		if strings.HasPrefix(n, cloudPrefix) {
			bad("%s: names starting %q are reserved for cloud levels", where, cloudPrefix)
		}
		if _, ok := r.Defaults["model"]; ok {
			bad("%s: defaults may not set model", where)
		}
		checkSendable(where, r.Defaults, bad)
		model := r.Model
		var gradeDefaults map[string]any
		switch {
		case r.Grade != "" && r.Model != "":
			bad("%s: names both grade %q and model %q; a role names one", where, r.Grade, r.Model)
			continue
		case r.Grade != "":
			g, ok := f.Grades[r.Grade]
			if !ok {
				bad("%s: grade %q is not defined", where, r.Grade)
				continue
			}
			model, gradeDefaults = g.Model, g.Defaults
		case r.Model != "":
			if _, ok := f.Models[r.Model]; !ok {
				bad("%s: model %q is not defined", where, r.Model)
				continue
			}
		default:
			bad("%s: names neither a grade nor a model", where)
			continue
		}
		// The grade's defaults come first and the role's own replace them key by key, as the
		// request's own fields later replace both.
		var defaults map[string]any
		if len(gradeDefaults)+len(r.Defaults) > 0 {
			defaults = map[string]any{}
			for k, v := range gradeDefaults {
				defaults[k] = v
			}
			for k, v := range r.Defaults {
				defaults[k] = v
			}
		}
		// A grade naming an undefined model has been reported above; the role is not resolved.
		md, ok := f.Models[model]
		if !ok {
			continue
		}
		modelJSON, _ := encodeJSON(md.ID)
		var defaultsJSON map[string]json.RawMessage
		if defaults != nil {
			defaultsJSON = map[string]json.RawMessage{}
			for k, v := range defaults {
				// A value that cannot be encoded was reported above, at the grade or role that set it.
				if raw, err := encodeJSON(v); err == nil {
					defaultsJSON[k] = raw
				}
			}
		}
		m.Roles[n] = Role{Backend: md.Backend, Model: md.ID, Grade: r.Grade, Defaults: defaults,
			DefaultsJSON: defaultsJSON, ModelJSON: modelJSON, Pool: model}
	}
	if len(f.Roles) == 0 {
		bad("roles: at least one role is needed")
	}

	// A key hash names one identity. The same hash on two entries would make a request belong to
	// whichever the lookup happened to find.
	owner := map[string]string{}
	claim := func(where, hash string) {
		if !keys.ValidHash(hash) {
			bad("%s: key must be \"sha256:\" and 64 hex characters, the line 'quartermaster key new' prints", where)
			return
		}
		if prev, ok := owner[hash]; ok {
			bad("%s: key is the same as %s", where, prev)
			return
		}
		owner[hash] = where
	}

	if f.Admin != nil {
		claim("admin", f.Admin.Key)
		m.AdminKey = f.Admin.Key
	}
	if f.Viewer != nil {
		claim("viewer", f.Viewer.Key)
		m.ViewerKey = f.Viewer.Key
	}

	for _, n := range sorted(f.Clients) {
		c := f.Clients[n]
		where := "clients." + n
		if !name.MatchString(n) {
			bad("%s: a name is lower-case letters, digits and hyphens", where)
		}
		claim(where, c.Key)
		weight := 0
		switch {
		case c.Weight == nil:
			bad("%s: weight is missing", where)
		case *c.Weight < 1:
			// Zero would be a client that is never served, which is what shares exist to rule out
			// (D-003): a low weight is slower and is never stopped.
			bad("%s: weight must be at least 1, got %d", where, *c.Weight)
		default:
			weight = *c.Weight
		}
		// false is the default and is what this version enforces: nothing leaves the machine.
		// true asks for something not built, so it is refused instead of being ignored.
		if c.Cloud != nil && *c.Cloud {
			bad("%s: cloud = true is not supported by this version", where)
		}
		waitingMB := DefaultWaitingMB
		if c.WaitingMB != nil {
			if *c.WaitingMB < 1 || *c.WaitingMB > MaxWaitingMB {
				bad("%s: waiting_mb must be from 1 to %d, got %d", where, MaxWaitingMB, *c.WaitingMB)
			} else {
				waitingMB = *c.WaitingMB
			}
		}
		roles := map[string]bool{}
		if len(c.Roles) == 0 {
			bad("%s: roles is missing or empty", where)
		}
		for _, r := range c.Roles {
			if strings.HasPrefix(r, cloudPrefix) {
				bad("%s: role %q asks for a cloud level, which is not supported by this version", where, r)
				continue
			}
			if _, ok := f.Roles[r]; !ok {
				bad("%s: role %q is not defined", where, r)
				continue
			}
			roles[r] = true
		}
		m.Clients[n] = Client{KeyHash: c.Key, Weight: weight, Roles: roles, WaitingLimit: int64(waitingMB) << 20}
	}

	if len(problems) > 0 {
		return nil, errors.New("manifest has " + plural(len(problems), "problem") + ":\n  " + strings.Join(problems, "\n  "))
	}
	return m, nil
}

// checkSendable reports each default that cannot be sent in a JSON request. TOML allows values
// JSON does not, such as nan and inf; one of those silently left out of every request would be a
// setting nobody can see is ignored.
func checkSendable(where string, defaults map[string]any, bad func(string, ...any)) {
	for _, k := range sorted(defaults) {
		if _, err := encodeJSON(defaults[k]); err != nil {
			bad("%s: default %s cannot be sent as JSON (%v)", where, k, err)
		}
	}
}

// encodeJSON is a value as the JSON a request carries it in. HTML characters are kept as they
// are, the same as the gateway keeps them in the request's own fields.
func encodeJSON(v any) (json.RawMessage, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return json.RawMessage(bytes.TrimSuffix(b.Bytes(), []byte("\n"))), nil
}

// sorted returns a map's keys in order, so problems are always reported in the same order.
func sorted[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}
