package main

// These tests call run, which is main with its arguments and outputs passed in, so each command
// is exercised as a person would type it, exit code included.

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/KyleyHarris/quartermaster/internal/keys"
)

func runWith(args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

const example = "../../examples/manifest.toml"

// A command line that is not one of the three forms says how to use the program and exits 2,
// the conventional code for a usage error, so a script can tell it from a failed run.
func TestUsageErrors(t *testing.T) {
	cases := [][]string{
		{},
		{"nonsense"},
		{"check"},
		{"check", "-manifest", example, "extra"},
		{"check", "-no-such-flag"},
		{"key"},
		{"key", "new"},
		{"key", "old", "app-a"},
		{"key", "new", "app-a", "extra"},
		{"serve"},
	}
	for _, args := range cases {
		code, _, stderr := runWith(args...)
		// An unknown flag gets the flag package's own "Usage of" text, which is still a usage.
		if code != 2 || !strings.Contains(strings.ToLower(stderr), "usage") {
			t.Errorf("%q: exit %d, stderr %q; want 2 and the usage", args, code, stderr)
		}
	}
}

// check reports what a valid manifest defines, including what each role resolves to, so a change
// to a grade can be seen reaching its roles; counts read as English ("1 backend").
func TestCheckDescribesAValidManifest(t *testing.T) {
	code, stdout, stderr := runWith("check", "-manifest", example)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	want := `manifest is valid: 1 backend, 3 models, 4 roles, 3 clients
  model big: big-model on backend local, 4 slots
  model embedder: embedding-model on backend local, 2 slots
  model small: small-model on backend local, 4 slots
  role embed: model embedder
  role fast: grade low, model small
  role general: grade medium, model big
  role ocr: model big
`
	if stdout != want {
		t.Errorf("check printed:\n%s\nwant:\n%s", stdout, want)
	}
}

// check on a manifest with problems exits 1 and names every problem; a missing file is reported,
// not a crash.
func TestCheckRefusesABadManifest(t *testing.T) {
	text, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	bad := strings.Replace(string(text), "slots   = 2\n", "", 1)
	bad = strings.Replace(bad, "weight = 6", "weight = 0", 1)
	path := filepath.Join(t.TempDir(), "manifest.toml")
	if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runWith("check", "-manifest", path)
	if code != 1 || stdout != "" {
		t.Errorf("exit %d, stdout %q; want 1 and nothing on stdout", code, stdout)
	}
	for _, want := range []string{"2 problems", "models.embedder: slots is missing", "weight must be at least 1"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr does not contain %q:\n%s", want, stderr)
		}
	}
	if code, _, stderr := runWith("check", "-manifest", filepath.Join(t.TempDir(), "absent.toml")); code != 1 || !strings.Contains(stderr, "no such file") {
		t.Errorf("a missing file: exit %d, %q", code, stderr)
	}
}

var printedKey = regexp.MustCompile(`(?m)^  (qm_[0-9a-f]{64})$`)
var printedHash = regexp.MustCompile(`(?m)^  key = "(sha256:[0-9a-f]{64})"$`)

// key new prints a key and the manifest line holding its hash, and the line really is that key's
// hash: a line for some other value would leave the client refused with no clue why (D-012).
func TestKeyNewPrintsAKeyAndItsHash(t *testing.T) {
	for name, section := range map[string]string{"app-x": "[clients.app-x]", "admin": "[admin]"} {
		code, stdout, stderr := runWith("key", "new", name)
		if code != 0 {
			t.Fatalf("%s: exit %d: %s", name, code, stderr)
		}
		k, h := printedKey.FindStringSubmatch(stdout), printedHash.FindStringSubmatch(stdout)
		if k == nil || h == nil {
			t.Fatalf("%s: no key or hash line in:\n%s", name, stdout)
		}
		if keys.Hash(k[1]) != h[1] {
			t.Errorf("%s: the printed line is not the hash of the printed key", name)
		}
		if !strings.Contains(stdout, "The line for "+section) {
			t.Errorf("%s: the line is not said to belong in %s:\n%s", name, section, stdout)
		}
	}
	// Two keys are never the same.
	_, a, _ := runWith("key", "new", "app-x")
	_, b, _ := runWith("key", "new", "app-x")
	if printedKey.FindString(a) == printedKey.FindString(b) {
		t.Error("two runs printed the same key")
	}
}

// A name that could not be a manifest name is refused before a key is made for it.
func TestKeyNewRefusesABadName(t *testing.T) {
	for _, name := range []string{"App", "-app", "app_x", "app x", ""} {
		code, stdout, _ := runWith("key", "new", name)
		if code != 2 || strings.Contains(stdout, "qm_") {
			t.Errorf("%q: exit %d, stdout %q; want 2 and no key", name, code, stdout)
		}
	}
}

// serve refuses to start without an address that names its host (D-016), on a manifest with
// problems, and on an address already taken, each before it says it is listening.
func TestServeRefusesToStart(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	badManifest := filepath.Join(t.TempDir(), "bad.toml")
	if err := os.WriteFile(badManifest, []byte("[roles.x]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"no address", []string{"serve", "-manifest", example}, 2, "-listen is required"},
		{"an address with no host", []string{"serve", "-manifest", example, "-listen", ":0"}, 2, "names no host"},
		{"not HOST:PORT", []string{"serve", "-manifest", example, "-listen", "127.0.0.1"}, 2, "is not HOST:PORT"},
		{"an address with no port", []string{"serve", "-manifest", example, "-listen", "127.0.0.1:"}, 2, "names no port"},
		{"a manifest with problems", []string{"serve", "-manifest", badManifest, "-listen", "127.0.0.1:0"}, 1, "manifest has"},
		{"an address already taken", []string{"serve", "-manifest", example, "-listen", taken.Addr().String()}, 1, "address already in use"},
	}
	for _, c := range cases {
		// serve blocks once it is listening, so a refusal that failed to happen shows as a run
		// that does not return; that is reported as a failure instead of hanging the tests.
		type result struct {
			code   int
			stderr string
		}
		done := make(chan result, 1)
		go func() {
			code, _, stderr := runWith(c.args...)
			done <- result{code, stderr}
		}()
		var code int
		var stderr string
		select {
		case r := <-done:
			code, stderr = r.code, r.stderr
		case <-time.After(5 * time.Second):
			t.Errorf("%s: serve started instead of refusing", c.name)
			continue
		}
		if code != c.code || !strings.Contains(stderr, c.want) || strings.Contains(stderr, "listening") {
			t.Errorf("%s: exit %d, stderr %q; want %d and %q", c.name, code, stderr, c.code, c.want)
		}
	}
}
