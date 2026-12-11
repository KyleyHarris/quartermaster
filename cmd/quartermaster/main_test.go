package main

// These tests call run, which is main with its arguments and outputs passed in, so each command
// is exercised as a person would type it, exit code included.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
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

// A command line that is not one of the four forms says how to use the program and exits 2,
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
		{"version", "extra"},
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

// check -json says what the manifest defines as JSON, as the gateway reads it: each role resolved
// to its model, a client's waiting limit in MiB with its default filled in, and the hashes. Catches
// a description that drifts from what the gateway serves, which a machine's setup would then
// check its records against.
func TestCheckDescribesAManifestAsJSON(t *testing.T) {
	code, stdout, stderr := runWith("check", "-manifest", example, "-json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	var got struct {
		Backends map[string]struct{ Kind, URL string }
		Models   map[string]struct {
			Backend, ID string
			Slots       int
		}
		Roles   map[string]struct{ Grade, Model string }
		Clients map[string]struct {
			Key       string
			Weight    int
			Roles     []string
			WaitingMB int64 `json:"waiting_mb"`
		}
		AdminKey  string `json:"admin_key"`
		ViewerKey string `json:"viewer_key"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, stdout)
	}
	checks := []struct {
		what      string
		got, want any
	}{
		{"backend url", got.Backends["local"].URL, "http://127.0.0.1:1234/v1"},
		{"model id", got.Models["embedder"].ID, "embedding-model"},
		{"model slots", got.Models["embedder"].Slots, 2},
		{"role through a grade", got.Roles["general"], struct{ Grade, Model string }{"medium", "big"}},
		{"role naming a model", got.Roles["ocr"], struct{ Grade, Model string }{"", "big"}},
		{"client roles", strings.Join(got.Clients["scripts"].Roles, ","), "embed,fast"},
		{"default waiting limit", got.Clients["app-a"].WaitingMB, int64(256)},
		{"given waiting limit", got.Clients["app-b"].WaitingMB, int64(512)},
		{"client weight", got.Clients["app-b"].Weight, 3},
		{"client key hash", got.Clients["scripts"].Key, "sha256:0000000000000000000000000000000000000000000000000000000000000004"},
		{"admin key hash", got.AdminKey, "sha256:0000000000000000000000000000000000000000000000000000000000000001"},
		{"viewer key hash", got.ViewerKey, "sha256:0000000000000000000000000000000000000000000000000000000000000005"},
		{"counts", fmt.Sprint(len(got.Backends), len(got.Models), len(got.Roles), len(got.Clients)), "1 3 4 3"},
	}
	for _, c := range checks {
		if fmt.Sprint(c.got) != fmt.Sprint(c.want) {
			t.Errorf("%s: %v, want %v", c.what, c.got, c.want)
		}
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
	for name, section := range map[string]string{"app-x": "[clients.app-x]", "admin": "[admin]", "viewer": "[viewer]"} {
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
	// A log file that would be fine, for the cases refused for their limits.
	noLog := filepath.Join(t.TempDir(), "gateway.log")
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
		// The live view's address is held to the gateway's rules, is never the gateway's own,
		// and one that cannot be taken stops the start (D-023).
		{"a live view address with no host", []string{"serve", "-manifest", example, "-listen", "127.0.0.1:0", "-ui", ":0"}, 2, "-ui: -listen \":0\" names no host"},
		{"a live view address with no port", []string{"serve", "-manifest", example, "-listen", "127.0.0.1:0", "-ui", "127.0.0.1:"}, 2, "names no port"},
		{"the live view on the gateway's address", []string{"serve", "-manifest", example, "-listen", "127.0.0.1:7", "-ui", "127.0.0.1:7"}, 2, "-ui must be another address than -listen"},
		{"a live view address already taken", []string{"serve", "-manifest", example, "-listen", "127.0.0.1:0", "-ui", taken.Addr().String()}, 1, "-ui: listen tcp"},
		// The log's limits apply to a file only, and a file that cannot be kept stops the start
		// (D-019): a gateway that could not record its requests is not run.
		{"log limits with no log file", []string{"serve", "-manifest", example, "-listen", "127.0.0.1:0", "-log-mb", "5"}, 2, "need -log FILE"},
		{"a log limit given at its default with no log file", []string{"serve", "-manifest", example, "-listen", "127.0.0.1:0", "-log-keep", "3"}, 2, "need -log FILE"},
		{"a log limit of nothing", []string{"serve", "-manifest", example, "-listen", "127.0.0.1:0", "-log", noLog, "-log-mb", "0"}, 2, "-log-mb must be 1 to 1024"},
		{"a log limit past the most allowed", []string{"serve", "-manifest", example, "-listen", "127.0.0.1:0", "-log", noLog, "-log-mb", "1025"}, 2, "-log-mb must be 1 to 1024"},
		{"a log limit that would overflow", []string{"serve", "-manifest", example, "-listen", "127.0.0.1:0", "-log", noLog, "-log-mb", "9223372036854775807"}, 2, "-log-mb must be 1 to 1024"},
		{"a negative count of old logs", []string{"serve", "-manifest", example, "-listen", "127.0.0.1:0", "-log", noLog, "-log-keep", "-1"}, 2, "-log-keep at least 0"},
		{"a log file that cannot be opened", []string{"serve", "-manifest", example, "-listen", "127.0.0.1:0", "-log", filepath.Join(t.TempDir(), "no", "such", "gateway.log")}, 1, "the request log"},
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

// syncBuffer is a buffer two goroutines may share: serve writes it while the test reads it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// A stop through serve, as the process gets it (D-018): the waiting request is refused at once
// with 503 stopping; a client that leaves during the grace time is logged as leaving; the request
// still running when the time is up is cut off and logged as that before serve returns, so the
// process never exits with a request unrecorded.
func TestServeStopsAndLogsEveryRequest(t *testing.T) {
	oldSignals, oldGrace := stopSignals, stopGrace
	t.Cleanup(func() { stopSignals, stopGrace = oldSignals, oldGrace })
	signals := make(chan chan<- os.Signal, 1)
	stopSignals = func(c chan<- os.Signal) { signals <- c }
	// Long enough that the client leaving below is seen to leave well before the cut-off, even on
	// a slow machine; the test waits for that rather than for a fixed time.
	stopGrace = 3 * time.Second

	// A backend that holds every request until its client goes away, and says which arrived.
	arrived := make(chan string, 4)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Messages []struct{ Content string } }
		_ = json.NewDecoder(r.Body).Decode(&body)
		arrived <- body.Messages[0].Content
		<-r.Context().Done()
	}))
	t.Cleanup(backend.Close)

	key, hash, err := keys.New()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "manifest.toml")
	manifest := fmt.Sprintf(`[backends.local]
kind = "openai"
url  = "%s/v1"

[models.big]
backend = "local"
id      = "big-model"
slots   = 2

[roles.general]
model = "big"

[clients.app-a]
key    = "%s"
weight = 1
roles  = ["general"]
`, backend.URL, hash)
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr syncBuffer
	exit := make(chan int, 1)
	go func() { exit <- run([]string{"serve", "-manifest", path, "-listen", "127.0.0.1:0"}, &stdout, &stderr) }()
	var stop chan<- os.Signal
	select {
	case stop = <-signals:
	case <-time.After(5 * time.Second):
		t.Fatalf("serve did not start: %s", stderr.String())
	}
	addr := regexp.MustCompile(`listening on (\S+)`).FindStringSubmatch(stderr.String())
	if addr == nil {
		t.Fatalf("no address in %q", stderr.String())
	}
	type answer struct {
		status int
		err    error
	}
	ask := func(ctx context.Context, text string) <-chan answer {
		got := make(chan answer, 1)
		go func() {
			body := `{"model":"general","messages":[{"role":"user","content":"` + text + `"}]}`
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr[1]+"/v1/chat/completions", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+key)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				got <- answer{0, err}
				return
			}
			_, err = io.ReadAll(resp.Body)
			resp.Body.Close()
			got <- answer{resp.StatusCode, err}
		}()
		return got
	}
	next := func(what string) string {
		select {
		case a := <-arrived:
			return a
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %s", what)
			return ""
		}
	}
	// Both slots taken, one by a client that will leave, then one request waiting.
	cut := ask(context.Background(), "cut")
	leaving, leave := context.WithCancel(context.Background())
	defer leave()
	left := ask(leaving, "leaves")
	next("the first request")
	next("the second request")
	waiting := ask(context.Background(), "waits")
	time.Sleep(200 * time.Millisecond) // time to join the queue; the log below shows if it did not

	stop <- os.Interrupt
	select {
	case a := <-waiting:
		if a.status != http.StatusServiceUnavailable {
			t.Errorf("the waiting request got %d %v, want 503 at once", a.status, a.err)
		}
	case <-time.After(time.Second):
		t.Error("the waiting request was not answered at once, well inside the grace time")
	}
	// The client leaves during the grace time, and its line is written before the cut-off.
	leave()
	<-left
	deadline := time.Now().Add(stopGrace / 2)
	for !strings.Contains(stdout.String(), `"outcome":"client_left"`) {
		if time.Now().After(deadline) {
			t.Fatalf("the client that left was not logged before the cut-off:\n%s", stdout.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case code := <-exit:
		if code != 0 {
			t.Errorf("serve exited %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not return after the stop")
	}
	if a := <-cut; a.err == nil {
		t.Errorf("the running request got %d, want its connection cut", a.status)
	}
	// Every log line was written before serve returned: read now, with nothing still writing.
	outcomes := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		var e struct{ Outcome string }
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		outcomes[e.Outcome]++
	}
	want := map[string]int{"stopped_waiting": 1, "client_left": 1, "cut_off_by_stop": 1}
	if fmt.Sprint(outcomes) != fmt.Sprint(want) {
		t.Errorf("log outcomes %v, want %v\n%s", outcomes, want, stderr.String())
	}
}

// With -log, the request log goes to that file and nothing to standard output, and the file is
// kept under its ceiling as requests arrive (D-019). Catches -log parsed but not used, the log
// still going to standard output, or the limits not reaching the file.
func TestServeWritesItsLogToAFileUnderItsCeiling(t *testing.T) {
	oldSignals := stopSignals
	t.Cleanup(func() { stopSignals = oldSignals })
	signals := make(chan chan<- os.Signal, 1)
	stopSignals = func(c chan<- os.Signal) { signals <- c }

	dir := t.TempDir()
	logPath := filepath.Join(dir, "gateway.log")
	var stdout, stderr syncBuffer
	exit := make(chan int, 1)
	go func() {
		exit <- run([]string{"serve", "-manifest", example, "-listen", "127.0.0.1:0",
			"-log", logPath, "-log-mb", "1", "-log-keep", "1"}, &stdout, &stderr)
	}()
	var stop chan<- os.Signal
	select {
	case stop = <-signals:
	case <-time.After(5 * time.Second):
		t.Fatalf("serve did not start: %s", stderr.String())
	}
	addr := regexp.MustCompile(`listening on (\S+)`).FindStringSubmatch(stderr.String())
	if addr == nil {
		t.Fatalf("no address in %q", stderr.String())
	}
	// Requests with no key are refused and each is logged, which is enough to fill the log: about
	// two hundred bytes a line, so twelve thousand lines pass 1 MiB twice over.
	client := &http.Client{}
	for range 12000 {
		resp, err := client.Post("http://"+addr[1]+"/v1/chat/completions", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	stop <- os.Interrupt
	select {
	case code := <-exit:
		if code != 0 {
			t.Fatalf("serve exited %d: %s", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not return after the stop")
	}
	if stdout.String() != "" {
		t.Errorf("standard output holds %d bytes; the log should be in the file alone", len(stdout.String()))
	}
	entries, _ := os.ReadDir(dir)
	var total int64
	for _, e := range entries {
		info, _ := e.Info()
		total += info.Size()
	}
	if len(entries) != 2 || total > 2<<20 {
		t.Errorf("%d files of %d bytes in all; want gateway.log and gateway.log.1 within 2 MiB", len(entries), total)
	}
	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var e struct{ Outcome string }
		if err := json.Unmarshal([]byte(line), &e); err != nil || e.Outcome != "refused" {
			t.Fatalf("log line %q is not a whole refused request", line)
		}
	}
}

// serve -ui answers the live view on an address of its own: the embedded page without a key, the
// stream with the viewer key, and never the model API. A stop with a browser still watching ends
// at once rather than after the whole grace time, since a stream never ends on its own (D-023).
func TestServeServesTheLiveViewAndAStopEndsItsStreams(t *testing.T) {
	oldSignals, oldGrace := stopSignals, stopGrace
	t.Cleanup(func() { stopSignals, stopGrace = oldSignals, oldGrace })
	signals := make(chan chan<- os.Signal, 1)
	stopSignals = func(c chan<- os.Signal) { signals <- c }
	// Long, so a stop held open by the stream shows as a stop that takes this long.
	stopGrace = 10 * time.Second

	viewer, viewerHash, err := keys.New()
	if err != nil {
		t.Fatal(err)
	}
	_, clientHash, _ := keys.New()
	path := filepath.Join(t.TempDir(), "manifest.toml")
	manifest := fmt.Sprintf(`[backends.local]
kind = "openai"
url  = "http://127.0.0.1:9/v1"

[models.big]
backend = "local"
id      = "big-model"
slots   = 1

[roles.general]
model = "big"

[viewer]
key = "%s"

[clients.app-a]
key    = "%s"
weight = 1
roles  = ["general"]
`, viewerHash, clientHash)
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr syncBuffer
	exit := make(chan int, 1)
	go func() {
		exit <- run([]string{"serve", "-manifest", path, "-listen", "127.0.0.1:0", "-ui", "127.0.0.1:0"}, &stdout, &stderr)
	}()
	var stop chan<- os.Signal
	select {
	case stop = <-signals:
	case <-time.After(5 * time.Second):
		t.Fatalf("serve did not start: %s", stderr.String())
	}
	ui := regexp.MustCompile(`live view on (\S+)`).FindStringSubmatch(stderr.String())
	if ui == nil {
		t.Fatalf("no live view address in %q", stderr.String())
	}
	base := "http://" + ui[1]

	page, err := http.Get(base + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(page.Body)
	page.Body.Close()
	if page.StatusCode != http.StatusOK || !strings.Contains(string(body), "<title>quartermaster</title>") {
		t.Errorf("the page: %d %q", page.StatusCode, body)
	}
	models, err := http.Get(base + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	models.Body.Close()
	if models.StatusCode != http.StatusNotFound {
		t.Errorf("/v1/models on the live view: %d, want 404", models.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodGet, base+"/api/events", nil)
	req.Header.Set("Authorization", "Bearer "+viewer)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	first, err := bufio.NewReader(resp.Body).ReadString('\n')
	if resp.StatusCode != http.StatusOK || err != nil || !strings.Contains(first, `"type":"snapshot"`) {
		t.Fatalf("the stream: %d %q %v", resp.StatusCode, first, err)
	}

	// The rest of the stream is read as the stop happens: a stream the gateway ended reads to a
	// clean end, while one cut off with its connection reads as broken, which a browser shows as
	// an error rather than a gateway going away.
	rest := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(resp.Body)
		rest <- err
	}()
	stopped := time.Now()
	stop <- os.Interrupt
	select {
	case code := <-exit:
		if code != 0 {
			t.Errorf("exit %d: %s", code, stderr.String())
		}
		// The live view's listener has uiGrace to close; a stop held for the whole grace time
		// would take ten seconds.
		if took := time.Since(stopped); took > uiGrace+2*time.Second {
			t.Errorf("the stop took %v with a stream open", took)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("serve was still running 8 seconds after the stop, held by the live view's stream")
	}
	select {
	case err := <-rest:
		if err != nil {
			t.Errorf("the stream did not end cleanly at the stop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("the stream was still open after serve returned")
	}
}

// The live view shows a short commit wherever one is known, and a release's version as it is.
// version prints the build's name on one line and exits 0, so a script can read which build a
// binary is. A test binary records no commit or version of its own, so the name is "unknown"; what
// that name is for a real build is TestDescribeBuild's.
func TestVersion(t *testing.T) {
	code, stdout, stderr := runWith("version")
	if code != 0 || stdout != "quartermaster "+build()+"\n" || stderr != "" {
		t.Errorf("version: exit %d, stdout %q, stderr %q; want 0 and %q", code, stdout, stderr, "quartermaster "+build()+"\n")
	}
}

func TestDescribeBuild(t *testing.T) {
	cases := []struct {
		version, rev string
		dirty        bool
		want         string
	}{
		{"v0.0.0-20261209205805-809c52cd4a28+dirty", "809c52cd4a28ffff", true, "809c52c (changed)"},
		{"(devel)", "809c52cd4a28ffff", false, "809c52c"},
		{"v0.0.0-20261209205805-809c52cd4a28", "", false, "809c52c"},
		{"v1.2.0", "", false, "v1.2.0"},
		// A clean checkout at a tag, as the release workflow builds it: the release, not the commit.
		{"v0.1.0", "812e5ce152668fb2", false, "v0.1.0"},
		{"v0.2.0-rc.1", "812e5ce152668fb2", false, "v0.2.0-rc.1"},
		// The same checkout with changes is not the release.
		{"v0.1.0+dirty", "812e5ce152668fb2", true, "812e5ce (changed)"},
		// A commit after a release is its commit, not taken for a release.
		{"v0.1.1-0.20261212000000-abcdefabcdef", "abcdefabcdef0000", false, "abcdefa"},
		{"v0.1.1-0.20261212000000-abcdefabcdef", "", false, "abcdefa"},
		{"v0.2.0-rc.1.0.20261212000000-abcdefabcdef", "", false, "abcdefa"},
		{"(devel)", "", false, "unknown"},
		{"", "", false, "unknown"},
	}
	for _, c := range cases {
		if got := describeBuild(c.version, c.rev, c.dirty); got != c.want {
			t.Errorf("describeBuild(%q, %q, %v) = %q, want %q", c.version, c.rev, c.dirty, got, c.want)
		}
	}
}
