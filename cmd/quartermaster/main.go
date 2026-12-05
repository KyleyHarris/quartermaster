// quartermaster shares one machine's local models between client programs by weighted shares.
//
//	quartermaster serve -manifest FILE -listen HOST:PORT   run the gateway
//	quartermaster check -manifest FILE                     check a manifest and say what it defines
//	quartermaster key new NAME                             make a key and print its manifest line
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"sort"
	"syscall"
	"time"

	"github.com/KyleyHarris/quartermaster/internal/gateway"
	"github.com/KyleyHarris/quartermaster/internal/keys"
	"github.com/KyleyHarris/quartermaster/internal/manifest"
)

const usage = `usage:
  quartermaster serve -manifest FILE -listen HOST:PORT
  quartermaster check -manifest FILE
  quartermaster key new NAME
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
	m, code := load("check", args, stderr, nil)
	if m == nil {
		return code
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

// stopSignals registers the channel that tells serve to stop. A test replaces it to stop the
// gateway without sending a signal to its own process.
var stopSignals = func(c chan<- os.Signal) { signal.Notify(c, os.Interrupt, syscall.SIGTERM) }

// stopGrace is how long running requests have to finish once a stop begins, and lastLines how
// long, after that, the requests cut off have to write their log lines. Variables so a test
// need not wait the full time.
var (
	stopGrace = 20 * time.Second
	lastLines = 2 * time.Second
)

func serve(args []string, stdout, stderr io.Writer) int {
	var listen *string
	m, code := load("serve", args, stderr, func(fs *flag.FlagSet) {
		listen = fs.String("listen", "", "the address to answer on, HOST:PORT")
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
	// The address is taken before anything is said, so "listening" is only printed when it is true.
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintf(stderr, "quartermaster: %v\n", err)
		return 1
	}
	// The request log goes to standard output, one JSON line a request. Whatever runs the gateway
	// decides where that is kept.
	gw := gateway.New(m, stdout)
	srv := &http.Server{
		Handler: gw.Handler(),
		// A client that connects and sends nothing is dropped. There is no limit on the answer:
		// a request waits and runs for as long as it takes.
		ReadHeaderTimeout: 10 * time.Second,
	}
	fmt.Fprintf(stderr, "quartermaster: listening on %s\n", ln.Addr())

	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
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
	gw.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), stopGrace)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		gw.CutOff()
		_ = srv.Close()
	}
	if !gw.Wait(lastLines) {
		fmt.Fprintln(stderr, "quartermaster: some requests ended without a log line")
	}
	fmt.Fprintln(stderr, "quartermaster: stopped")
	return 0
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
	section := "[clients." + name + "]"
	if name == "admin" {
		section = "[admin]"
	}
	fmt.Fprintf(stdout, "The key, shown this once. Keep it in the secret store of whatever sends it:\n\n  %s\n\n", k)
	fmt.Fprintf(stdout, "The line for %s in the manifest:\n\n  key = %q\n", section, hash)
	return 0
}
