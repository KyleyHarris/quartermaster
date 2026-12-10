package manifest

import (
	"strings"
	"testing"
)

const h1 = `"sha256:1111111111111111111111111111111111111111111111111111111111111111"`
const h2 = `"sha256:2222222222222222222222222222222222222222222222222222222222222222"`
const h3 = `"sha256:3333333333333333333333333333333333333333333333333333333333333333"`
const h4 = `"sha256:4444444444444444444444444444444444444444444444444444444444444444"`

// good is a small valid manifest the refusal cases below each change in one place.
const good = `
[backends.local]
kind = "openai"
url  = "http://127.0.0.1:1234/v1/"

[models.big]
backend = "local"
id      = "big-model"
slots   = 4

[models.small]
backend = "local"
id      = "small-model"
slots   = 2

[grades.medium]
model    = "big"
defaults = { reasoning_effort = "none", temperature = 0.7 }

[grades.low]
model = "small"

[roles.general]
grade = "medium"

[roles.precise]
grade    = "medium"
defaults = { temperature = 0 }

[roles.ocr]
model    = "big"
defaults = { temperature = 0, reasoning_effort = "none" }

[roles.fast]
grade = "low"

[admin]
key = ` + h1 + `

[viewer]
key = ` + h4 + `

[clients.app-a]
key    = ` + h2 + `
weight = 6
roles  = ["general", "ocr"]
cloud  = false

[clients.app-b]
key    = ` + h3 + `
weight = 1
roles  = ["fast"]
waiting_mb = 8
`

// The example shipped with the repository must be one the program accepts: an example that fails
// its own check teaches the wrong format.
func TestShippedExampleIsValid(t *testing.T) {
	if _, err := Load("../../examples/manifest.toml"); err != nil {
		t.Fatal(err)
	}
}

func TestGoodManifest(t *testing.T) {
	m, err := Parse(good)
	if err != nil {
		t.Fatal(err)
	}
	// A role through a grade and a role naming the model directly share the model's one pool and
	// its declared slots (D-015).
	if m.Roles["general"].Pool != m.Roles["ocr"].Pool {
		t.Errorf("general and ocr are on one model but in different pools: %q, %q", m.Roles["general"].Pool, m.Roles["ocr"].Pool)
	}
	if got := m.Pools[m.Roles["general"].Pool].Slots; got != 4 {
		t.Errorf("big-model has %d slots, want 4", got)
	}
	if got := m.Pools[m.Roles["fast"].Pool].Slots; got != 2 {
		t.Errorf("small-model has %d slots, want 2", got)
	}
	if len(m.Pools) != 2 {
		t.Errorf("%d pools, want 2", len(m.Pools))
	}
	// A role resolves to the backend and the model's id there, which is what the request's model
	// field becomes, whether it named the model or reached it through a grade.
	for role, want := range map[string]string{"general": "big-model", "ocr": "big-model", "fast": "small-model"} {
		if r := m.Roles[role]; r.Backend != "local" || r.Model != want {
			t.Errorf("%s resolves to %s/%s, want local/%s", role, r.Backend, r.Model, want)
		}
	}
	if m.Roles["general"].Grade != "medium" || m.Roles["ocr"].Grade != "" {
		t.Errorf("grades: general %q, ocr %q; want medium and none", m.Roles["general"].Grade, m.Roles["ocr"].Grade)
	}
	// The trailing slash is removed so a request path can be added without doubling it.
	if got := m.Backends["local"].URL; got != "http://127.0.0.1:1234/v1" {
		t.Errorf("backend url = %q", got)
	}
	a := m.Clients["app-a"]
	if a.Weight != 6 || !a.Roles["general"] || !a.Roles["ocr"] || a.Roles["fast"] {
		t.Errorf("app-a = %+v", a)
	}
	if m.Roles["ocr"].Defaults["reasoning_effort"] != "none" {
		t.Errorf("ocr defaults = %v", m.Roles["ocr"].Defaults)
	}
	if m.Roles["fast"].Defaults != nil {
		t.Errorf("fast has defaults %v, but neither it nor its grade sets any", m.Roles["fast"].Defaults)
	}
	if m.AdminKey == "" {
		t.Error("admin key was not read")
	}
	if m.ViewerKey != strings.Trim(h4, `"`) {
		t.Errorf("viewer key = %q, want the [viewer] section's", m.ViewerKey)
	}
	// A client's waiting limit is the one it states, or the default.
	if got := m.Clients["app-b"].WaitingLimit; got != 8<<20 {
		t.Errorf("app-b waiting limit %d, want 8 MiB", got)
	}
	if got := m.Clients["app-a"].WaitingLimit; got != DefaultWaitingMB<<20 {
		t.Errorf("app-a waiting limit %d, want the default", got)
	}
}

// A role's defaults are its grade's with the role's own over them, key by key (D-015): a role
// that sets one key keeps the grade's others, and a role that sets none takes the grade's whole.
func TestRoleDefaultsOverGradeDefaults(t *testing.T) {
	m, err := Parse(good)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]map[string]any{
		"general": {"reasoning_effort": "none", "temperature": 0.7},
		"precise": {"reasoning_effort": "none", "temperature": int64(0)},
	}
	for role, want := range cases {
		got := m.Roles[role].Defaults
		if len(got) != len(want) {
			t.Errorf("%s defaults = %v, want %v", role, got, want)
			continue
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s defaults[%s] = %#v, want %#v", role, k, got[k], v)
			}
		}
	}
	// What is sent is the same values as JSON, encoded once here.
	if got := string(m.Roles["precise"].DefaultsJSON["temperature"]); got != "0" {
		t.Errorf("precise temperature sent as %s, want 0", got)
	}
	if got := string(m.Roles["general"].ModelJSON); got != `"big-model"` {
		t.Errorf("general's model sent as %s", got)
	}
	// The grade's own defaults are not changed by a role setting a key over them.
	if m.Roles["general"].Defaults["temperature"] != 0.7 {
		t.Errorf("precise's temperature reached general: %v", m.Roles["general"].Defaults)
	}
}

// A manifest with no administration key is valid: the gateway then cannot be paused.
func TestAdminKeyIsOptional(t *testing.T) {
	text := strings.Replace(good, "[admin]\nkey = "+h1+"\n", "", 1)
	m, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	if m.AdminKey != "" {
		t.Errorf("AdminKey = %q, want empty", m.AdminKey)
	}
}

// A manifest with no viewer key is valid: then only the administration key can watch.
func TestViewerKeyIsOptional(t *testing.T) {
	m, err := Parse(strings.Replace(good, "[viewer]\nkey = "+h4+"\n", "", 1))
	if err != nil {
		t.Fatal(err)
	}
	if m.ViewerKey != "" {
		t.Errorf("ViewerKey = %q, want empty", m.ViewerKey)
	}
}

// Each case changes the good manifest in one place and names the words the refusal must carry.
// A case that was accepted would mean a slip in a hand-edited file goes unnoticed: a misspelt
// setting ignored, a client given a share of zero, a request able to leave the machine.
func TestRefusals(t *testing.T) {
	cases := []struct {
		name, old, new, want string
	}{
		{"not TOML", "[backends.local]", "[backends.local", "not valid TOML"},
		{"unknown top-level setting", "[admin]", "[limits]\nspend = 5\n[admin]", "limits.spend: unknown setting"},
		{"misspelt role setting", "grade = \"low\"", "grde = \"low\"", "roles.fast.grde: unknown setting"},
		{"misspelt client setting", "weight = 6", "wieght = 6", "clients.app-a.wieght: unknown setting"},
		{"unknown backend kind", `kind = "openai"`, `kind = "other"`, `kind must be "openai"`},
		{"backend url not http", "http://127.0.0.1:1234/v1/", "ftp://host.example/", "url must be an http or https address"},
		{"backend url with no host", "http://127.0.0.1:1234/v1/", "http://", "url must be an http or https address"},
		{"model on an undefined backend", "backend = \"local\"\nid      = \"small-model\"", "backend = \"elsewhere\"\nid      = \"small-model\"", `models.small: backend "elsewhere" is not defined`},
		{"model with no id", "id      = \"small-model\"\n", "", "models.small: id is missing"},
		{"model with no slots", "slots   = 2\n", "", "models.small: slots is missing"},
		{"model with zero slots", "slots   = 4", "slots   = 0", "models.big: slots must be at least 1, got 0"},
		{"model with negative slots", "slots   = 4", "slots   = -1", "models.big: slots must be at least 1, got -1"},
		{"model name in capitals", "[models.small]", "[models.Small]", "models.Small: a name is lower-case"},
		{"grade default that JSON cannot carry", "reasoning_effort = \"none\", temperature = 0.7", "reasoning_effort = \"none\", temperature = nan", "grades.medium: default temperature cannot be sent as JSON"},
		{"role default that JSON cannot carry", "defaults = { temperature = 0 }", "defaults = { temperature = inf }", "roles.precise: default temperature cannot be sent as JSON"},
		{"two backends at one address", "[models.big]", "[backends.other]\nkind = \"openai\"\nurl  = \"http://127.0.0.1:1234/v1\"\n\n[models.big]", "backends.other: url is the same as backends.local"},
		{"two entries for one loaded model", `id      = "small-model"`, `id      = "big-model"`, `models.small: model "big-model" on backend "local" is already models.big`},
		{"slots on a role", "grade = \"low\"", "grade = \"low\"\nslots = 2", "roles.fast.slots: unknown setting"},
		{"backend on a role", "grade = \"low\"", "grade = \"low\"\nbackend = \"local\"", "roles.fast.backend: unknown setting"},
		{"grade with no model", "model = \"small\"\n", "", "grades.low: model is missing"},
		{"grade on an undefined model", "model = \"small\"", "model = \"tiny\"", `grades.low: model "tiny" is not defined`},
		{"grade name in capitals", "[grades.low]", "[grades.Low]", "grades.Low: a name is lower-case"},
		{"grade defaults that set the model", "reasoning_effort = \"none\", temperature = 0.7", `model = "x"`, "grades.medium: defaults may not set model"},
		{"role naming both a grade and a model", "grade = \"low\"", "grade = \"low\"\nmodel = \"small\"", `roles.fast: names both grade "low" and model "small"`},
		{"role naming neither", "grade = \"low\"", "", "roles.fast: names neither a grade nor a model"},
		{"role on an undefined grade", "grade = \"low\"", "grade = \"lowest\"", `roles.fast: grade "lowest" is not defined`},
		{"role on an undefined model", "model    = \"big\"\ndefaults = { temperature = 0,", "model    = \"huge\"\ndefaults = { temperature = 0,", `roles.ocr: model "huge" is not defined`},
		{"role named like a cloud level", "[roles.fast]", "[roles.cloud-fast]", "reserved for cloud levels"},
		{"role name in capitals", "[roles.fast]", "[roles.Fast]", "roles.Fast: a name is lower-case"},
		{"role defaults that set the model", "temperature = 0, reasoning_effort", `model = "x", reasoning_effort`, "roles.ocr: defaults may not set model"},
		{"client with no weight", "weight = 6\n", "", "clients.app-a: weight is missing"},
		{"client with weight zero", "weight = 6", "weight = 0", "weight must be at least 1"},
		{"client with a negative weight", "weight = 6", "weight = -1", "weight must be at least 1"},
		{"client with a waiting limit of zero", "waiting_mb = 8", "waiting_mb = 0", "clients.app-b: waiting_mb must be from 1 to 1048576, got 0"},
		{"client with a waiting limit too large", "waiting_mb = 8", "waiting_mb = 1048577", "clients.app-b: waiting_mb must be from 1 to 1048576, got 1048577"},
		{"client with a waiting limit that would overflow", "waiting_mb = 8", "waiting_mb = 9007199254740992", "clients.app-b: waiting_mb must be from 1 to 1048576, got 9007199254740992"},
		{"client with no roles", `roles  = ["fast"]`, `roles  = []`, "clients.app-b: roles is missing or empty"},
		{"client naming an undefined role", `roles  = ["fast"]`, `roles  = ["fast", "photo"]`, `role "photo" is not defined`},
		{"client asking for a cloud level", `roles  = ["fast"]`, `roles  = ["fast", "cloud-standard"]`, "asks for a cloud level, which is not supported"},
		{"client allowed the cloud", "cloud  = false", "cloud  = true", "cloud = true is not supported"},
		{"client key that is not a hash", h3, `"qm_abc"`, "clients.app-b: key must be"},
		{"client with no key", "key    = " + h3 + "\n", "", "clients.app-b: key must be"},
		{"two clients with one key", h3, h2, "clients.app-b: key is the same as clients.app-a"},
		{"a client with the administration key", h3, h1, "clients.app-b: key is the same as admin"},
		{"administration key that is not a hash", h1, `"secret"`, "admin: key must be"},
		// A viewer key that was also a client's or the administrator's would let one key do both.
		{"viewer key that is not a hash", h4, `"secret"`, "viewer: key must be"},
		{"the viewer key the same as the administration key", h4, h1, "viewer: key is the same as admin"},
		{"a client with the viewer key", h3, h4, "clients.app-b: key is the same as viewer"},
		{"a viewer section with another setting", "[viewer]", "[viewer]\nweight = 1", "viewer.weight: unknown setting"},
		{"a cloud provider", "[admin]", "[providers.one]\nprogram = \"x\"\n[admin]", "providers.one.program: cloud providers and levels are not supported"},
		{"a cloud level", "[admin]", "[levels.light]\nmodel = \"x\"\n[admin]", "levels.light.model: cloud providers and levels are not supported"},
		{"a role naming a level", "grade = \"low\"", "grade = \"low\"\nlevel = \"light\"", "roles.fast.level: overflow to a cloud level is not supported"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(good, c.old) {
				t.Fatalf("the good manifest does not contain %q; the case changes nothing", c.old)
			}
			_, err := Parse(strings.Replace(good, c.old, c.new, 1))
			if err == nil {
				t.Fatalf("accepted; want a refusal containing %q", c.want)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("refusal does not contain %q:\n%v", c.want, err)
			}
		})
	}
}

// Every problem is reported at once, so a manifest is fixed in one pass, and an empty file is
// refused, not read as a gateway with nothing in it.
func TestAllProblemsAreReported(t *testing.T) {
	text := strings.Replace(strings.Replace(good, "weight = 6", "weight = 0", 1), `kind = "openai"`, `kind = "other"`, 1)
	_, err := Parse(text)
	if err == nil {
		t.Fatal("accepted")
	}
	for _, want := range []string{"2 problems", "weight must be at least 1", `kind must be "openai"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal does not contain %q:\n%v", want, err)
		}
	}
	if _, err := Parse(""); err == nil || !strings.Contains(err.Error(), "at least one role") {
		t.Errorf("an empty manifest: %v, want a refusal for having no role", err)
	}
}
