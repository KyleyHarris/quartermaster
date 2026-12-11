// quartermaster shares one machine's local models between client programs by weighted shares.
//
//	quartermaster serve -manifest FILE -listen HOST:PORT [-ui HOST:PORT]
//	                    [-log FILE [-log-mb N] [-log-keep N]]   run the gateway
//	quartermaster check -manifest FILE [-json]             check a manifest and say what it defines
//	quartermaster key new NAME                             make a key and print its manifest line
//	quartermaster version                                  say which build this is
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"runtime/debug"
	"sort"
	"syscall"
	"time"

	"github.com/KyleyHarris/quartermaster/internal/gateway"
	"github.com/KyleyHarris/quartermaster/internal/keys"
	"github.com/KyleyHarris/quartermaster/internal/logfile"
	"github.com/KyleyHarris/quartermaster/internal/manifest"
	"github.com/KyleyHarris/quartermaster/internal/webui"
)

const usage = `usage:
  quartermaster serve -manifest FILE -listen HOST:PORT [-ui HOST:PORT]
                      [-log FILE [-log-mb N] [-log-keep N]]
  quartermaster check -manifest FILE [-json]
  quartermaster key new NAME
  quartermaster version
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is main with its arguments and outputs passed in, so the tests can call it.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "serve":
		return serve(args[1:], stdout, stderr)
	case "check":
		return check(args[1:], stdout, stderr)
	case "key":
		return key(args[1:], stdout, stderr)
	case "version":
		// The same name the live view shows, so a person can tell which build answers without
		// signing in to it. It takes no arguments; anything after it is a usage error.
		if len(args) > 1 {
			fmt.Fprint(stderr, usage)
			return 2
		}
		fmt.Fprintf(stdout, "quartermaster %s\n", build())
		return 0
	default:
		fmt.Fprintf(stderr, "quartermaster: unknown command %q\n%s", args[0], usage)
		return 2
	}
}

// load reads the manifest a command was given, and says what is wrong when it cannot.
func load(name string, args []string, stderr io.Writer, more func(*flag.FlagSet)) (*manifest.Manifest, int) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("manifest", "", "the manifest file")
	if more != nil {
		more(fs)
	}
	if err := fs.Parse(args); err != nil {
		return nil, 2
	}
	if *path == "" || fs.NArg() > 0 {
		fmt.Fprint(stderr, usage)
		return nil, 2
	}
	m, err := manifest.Load(*path)
	if err != nil {
		fmt.Fprintf(stderr, "quartermaster: %v\n", err)
		return nil, 1
	}
	return m, 0
}

func check(args []string, stdout, stderr io.Writer) int {
	var asJSON *bool
	m, code := load("check", args, stderr, func(fs *flag.FlagSet) {
		asJSON = fs.Bool("json", false, "say what the manifest defines as one JSON object, for a program to compare")
	})
	if m == nil {
		return code
	}
	if *asJSON {
		return describeJSON(m, stdout, stderr)
	}
	fmt.Fprintf(stdout, "manifest is valid: %s, %s, %s, %s\n", plural(len(m.Backends), "backend"),
		plural(len(m.Pools), "model"), plural(len(m.Roles), "role"), plural(len(m.Clients), "client"))
	for _, name := range sorted(m.Pools) {
		p := m.Pools[name]
		fmt.Fprintf(stdout, "  model %s: %s on backend %s, %s\n", name, p.Model, p.Backend, plural(p.Slots, "slot"))
	}
	// Each role with what it resolves to, so a change to a grade can be seen reaching its roles.
	for _, name := range sorted(m.Roles) {
		r := m.Roles[name]
		if r.Grade != "" {
			fmt.Fprintf(stdout, "  role %s: grade %s, model %s\n", name, r.Grade, r.Pool)
		} else {
			fmt.Fprintf(stdout, "  role %s: model %s\n", name, r.Pool)
		}
	}
	if m.AdminKey == "" {
		fmt.Fprintln(stdout, "  no administration key: the gateway cannot be paused")
	}
	return 0
}

// describeJSON writes what a valid manifest defines as one JSON object, as the gateway reads it:
// every backend, model, role and client, with each role resolved to its model, and the hashes of
// the keys. A machine's own setup uses it to check the manifest against its other records (the
// models its model server loads, the keys it holds) without a second reader of the manifest's
// format that could read it differently. The hashes are no secret: the manifest holds them so it
// can be read (D-012).
func describeJSON(m *manifest.Manifest, stdout, stderr io.Writer) int {
	type backend struct {
		Kind string `json:"kind"`
		URL  string `json:"url"`
	}
	type model struct {
		Backend string `json:"backend"`
		ID      string `json:"id"`
		Slots   int    `json:"slots"`
	}
	type role struct {
		Grade string `json:"grade,omitempty"`
		Model string `json:"model"`
	}
	type client struct {
		Key       string   `json:"key"`
		Weight    int      `json:"weight"`
		Roles     []string `json:"roles"`
		WaitingMB int64    `json:"waiting_mb"`
	}
	out := struct {
		Backends  map[string]backend `json:"backends"`
		Models    map[string]model   `json:"models"`
		Roles     map[string]role    `json:"roles"`
		Clients   map[string]client  `json:"clients"`
		AdminKey  string             `json:"admin_key"`
		ViewerKey string             `json:"viewer_key"`
	}{map[string]backend{}, map[string]model{}, map[string]role{}, map[string]client{}, m.AdminKey, m.ViewerKey}
	for name, b := range m.Backends {
		out.Backends[name] = backend{b.Kind, b.URL}
	}
	for name, p := range m.Pools {
		out.Models[name] = model{p.Backend, p.Model, p.Slots}
	}
	for name, r := range m.Roles {
		out.Roles[name] = role{r.Grade, r.Pool}
	}
	for name, c := range m.Clients {
		out.Clients[name] = client{c.KeyHash, c.Weight, sorted(c.Roles), c.WaitingLimit >> 20}
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		fmt.Fprintf(stderr, "quartermaster: %v\n", err)
		return 1
	}
	return 0
}

// stopSignals registers the channel that tells serve to stop. A test replaces it to stop the
// gateway without sending a signal to its own process.
var stopSignals = func(c chan<- os.Signal) { signal.Notify(c, os.Interrupt, syscall.SIGTERM) }

// stopGrace is how long running requests have to finish once a stop begins, and lastLines how
// long, after that, the requests cut off have to write their log lines. Variables so a test
// need not wait the full time.
var (
	stopGrace = 20 * time.Second
	lastLines = 2 * time.Second
	// uiGrace is how long the live view's listener has to close. It has no request worth waiting
	// for: its streams are ended by the stop and its files are small. The limit is there because a
	// connection a browser opened ahead of use, and has sent nothing on, is not counted idle until
	// it is five seconds old, and would otherwise hold the stop that long.
	uiGrace = time.Second
)

// The request log's defaults when it goes to a file (D-019): files of 10 MiB, three old ones kept,
// so the log never takes more than 40 MiB, some two hundred thousand requests at about two
// hundred bytes a line.
// The size is held to at most 1024 MiB, which is far past any use and keeps the size in bytes
// well inside the number it is counted in.
const (
	defaultLogMB   = 10
	defaultLogKeep = 3
	maxLogMB       = 1024
)

func serve(args []string, stdout, stderr io.Writer) int {
	var listen, uiListen, logPath *string
	var logMB, logKeep *int
	var flags *flag.FlagSet
	m, code := load("serve", args, stderr, func(fs *flag.FlagSet) {
		flags = fs
		listen = fs.String("listen", "", "the address to answer on, HOST:PORT")
		uiListen = fs.String("ui", "", "an address for the live view alone, HOST:PORT; none when not given")
		logPath = fs.String("log", "", "the file for the request log, kept under a ceiling; standard output when not given")
		logMB = fs.Int("log-mb", defaultLogMB, "the size, in MiB, at which the log file is moved aside")
		logKeep = fs.Int("log-keep", defaultLogKeep, "how many old log files are kept")
	})
	if m == nil {
		return code
	}
	// There is no default address (D-016): the installed gateway's port belongs to the machine's
	// setup and a development run's to its checkout, so each run says which it is.
	if err := checkListen(*listen); err != nil {
		fmt.Fprintf(stderr, "quartermaster: %v\n", err)
		return 2
	}
	// The live view has an address of its own, so it can be opened to other machines while the
	// model API stays on this one (D-023). It is held to the same rules as the gateway's.
	if *uiListen != "" {
		if err := checkListen(*uiListen); err != nil {
			fmt.Fprintf(stderr, "quartermaster: -ui: %v\n", err)
			return 2
		}
		// Port 0 asks the system for a free port, so two of them are always two addresses.
		if _, port, _ := net.SplitHostPort(*uiListen); *uiListen == *listen && port != "0" {
			fmt.Fprintln(stderr, "quartermaster: -ui must be another address than -listen")
			return 2
		}
	}
	// The request log goes to standard output unless a file is named, and then to that file under
	// a ceiling (D-019): whatever runs a development gateway keeps its output as it likes, and an
	// installed gateway, which runs for months, cannot fill the disk with it. The limits are
	// checked before the file is opened, and the file is opened before the address is taken, so
	// a gateway that could not keep its log never starts.
	var logTo io.Writer = stdout
	// A limit given with no file is refused whatever its value, the default's included, since it
	// says the person expected a file.
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if *logPath == "" && (given["log-mb"] || given["log-keep"]) {
		fmt.Fprintln(stderr, "quartermaster: -log-mb and -log-keep need -log FILE")
		return 2
	}
	if *logPath != "" {
		if *logMB < 1 || *logMB > maxLogMB || *logKeep < 0 {
			fmt.Fprintf(stderr, "quartermaster: -log-mb must be 1 to %d and -log-keep at least 0 (got %d and %d)\n", maxLogMB, *logMB, *logKeep)
			return 2
		}
		lf, err := logfile.Open(*logPath, int64(*logMB)<<20, *logKeep)
		if err != nil {
			fmt.Fprintf(stderr, "quartermaster: the request log: %v\n", err)
			return 1
		}
		defer lf.Close()
		logTo = lf
	}
	// The address is taken before anything is said, so "listening" is only printed when it is true.
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintf(stderr, "quartermaster: %v\n", err)
		return 1
	}
	// Taken now too, before anything is said, so a gateway that could not have its live view does
	// not start without it.
	var uiLn net.Listener
	if *uiListen != "" {
		if uiLn, err = net.Listen("tcp", *uiListen); err != nil {
			ln.Close()
			fmt.Fprintf(stderr, "quartermaster: -ui: %v\n", err)
			return 1
		}
	}
	gw := gateway.New(m, logTo)
	gw.SetBuild(build())
	srv := &http.Server{
		Handler: gw.Handler(),
		// A client that connects and sends nothing is dropped. There is no limit on the answer:
		// a request waits and runs for as long as it takes.
		ReadHeaderTimeout: 10 * time.Second,
	}
	fmt.Fprintf(stderr, "quartermaster: listening on %s\n", ln.Addr())

	done := make(chan error, 2)
	go func() { done <- srv.Serve(ln) }()
	var uiSrv *http.Server
	if uiLn != nil {
		uiSrv = &http.Server{Handler: gw.UIHandler(webui.Files()), ReadHeaderTimeout: 10 * time.Second}
		fmt.Fprintf(stderr, "quartermaster: live view on %s\n", uiLn.Addr())
		go func() { done <- uiSrv.Serve(uiLn) }()
	}
	stop := make(chan os.Signal, 1)
	stopSignals(stop)
	select {
	case err := <-done:
		fmt.Fprintf(stderr, "quartermaster: %v\n", err)
		return 1
	case <-stop:
	}
	// Asked to stop: waiting requests are refused at once, since nothing new will start (D-018),
	// and running ones are given a short time to finish. Requests still running after that are
	// cut off, since the process is going away, and each is given a moment to write its log
	// line: closing a connection only starts a request's end.
	// The stop also ends the live view's streams, so its listener closes at once.
	gw.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), stopGrace)
	defer cancel()
	// Shut down beside the gateway's own listener and waited for below, so the process does not
	// exit part way through closing it.
	uiDone := make(chan struct{})
	go func() {
		defer close(uiDone)
		if uiSrv == nil {
			return
		}
		uiCtx, uiCancel := context.WithTimeout(ctx, uiGrace)
		defer uiCancel()
		if uiSrv.Shutdown(uiCtx) != nil {
			_ = uiSrv.Close()
		}
	}()
	if err := srv.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		gw.CutOff()
		_ = srv.Close()
	}
	if !gw.Wait(lastLines) {
		fmt.Fprintln(stderr, "quartermaster: some requests ended without a log line")
	}
	<-uiDone
	fmt.Fprintln(stderr, "quartermaster: stopped")
	return 0
}

// build names what the binary was built from, for the live view and the version command. A release
// is named by its version: an install of a tagged commit, or a build of a clean checkout at a tag,
// which is how the release workflow builds (D-027). Anything else is a short commit: the commit of
// the checkout it was built in, marked when the checkout had changes, or the commit a
// pseudo-version names (an install of a commit rather than a release). "unknown" when the build
// recorded none of these.
func build() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	rev, dirty := "", false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	return describeBuild(info.Main.Version, rev, dirty)
}

// pseudoVersion matches a Go pseudo-version and takes the commit at its end: the form before any
// release ("v0.0.0-20261210051431-a65e649d6100") and the forms after one, whose time follows a dot
// ("v0.1.1-0.20261212000000-abcdefabcdef", "v0.2.0-rc.1.0.20261212000000-abcdefabcdef").
var pseudoVersion = regexp.MustCompile(`[-.]\d{14}-([0-9a-f]{12})(?:\+dirty)?$`)

// releaseVersion matches a release's version, a pre-release included ("v0.2.0-rc.1"): no
// pseudo-version part and no "+dirty", which Go adds when the checkout had changes.
var releaseVersion = regexp.MustCompile(`^v\d+\.\d+\.\d+(?:-[0-9A-Za-z.]+)?$`)

// describeBuild is build's choice, apart from where the facts come from, so it can be tested.
func describeBuild(version, rev string, dirty bool) string {
	short := func(c string) string {
		if len(c) > 7 {
			return c[:7]
		}
		return c
	}
	switch {
	case rev != "" && dirty:
		return short(rev) + " (changed)"
	case releaseVersion.MatchString(version) && !pseudoVersion.MatchString(version):
		// Before the commit: a release built from its tag carries both, and is named as a release.
		return version
	case rev != "":
		return short(rev)
	case pseudoVersion.MatchString(version):
		return short(pseudoVersion.FindStringSubmatch(version)[1])
	case version != "" && version != "(devel)":
		return version
	}
	return "unknown"
}

// checkListen refuses an address the gateway should not answer on. An address with no host
// answers on every network the machine has, which D-012 allows only on purpose, so the host is
// always named: 127.0.0.1 for this machine only, another address to answer other machines.
func checkListen(addr string) error {
	if addr == "" {
		return errors.New("-listen is required: give HOST:PORT, such as 127.0.0.1:PORT for this machine only")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("-listen %q is not HOST:PORT", addr)
	}
	// An empty port lets the system choose one, which no client could know to call: the port is
	// given like the rest of the address (D-016).
	if port == "" {
		return fmt.Errorf("-listen %q names no port", addr)
	}
	if host == "" {
		return fmt.Errorf("-listen %q names no host, which answers every network the machine has; name it: 127.0.0.1 for this machine only", addr)
	}
	return nil
}

func sorted[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// plural says a count with its noun, so the check reads "1 backend" and "2 backends".
func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

var clientName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// key makes a key (D-012). It prints the key, once, and the line that holds its hash. It never
// writes the manifest: that file belongs to the machine's own setup, and whoever keeps it puts
// the line there.
func key(args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 || args[0] != "new" {
		fmt.Fprint(stderr, usage)
		return 2
	}
	name := args[1]
	if !clientName.MatchString(name) {
		fmt.Fprintf(stderr, "quartermaster: %q is not a name (lower-case letters, digits and hyphens)\n", name)
		return 2
	}
	k, hash, err := keys.New()
	if err != nil {
		fmt.Fprintf(stderr, "quartermaster: %v\n", err)
		return 1
	}
	// The administration and viewer keys each have a section of their own; any other name is a
	// client's.
	section := "[clients." + name + "]"
	if name == "admin" || name == "viewer" {
		section = "[" + name + "]"
	}
	fmt.Fprintf(stdout, "The key, shown this once. Keep it in the secret store of whatever sends it:\n\n  %s\n\n", k)
	fmt.Fprintf(stdout, "The line for %s in the manifest:\n\n  key = %q\n", section, hash)
	return 0
}
