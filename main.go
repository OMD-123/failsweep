// Command failsweep is a Postgres fault injection tool for the tests that you
// already have. It runs them again and again, each time with one database call
// failing, and reports duplicate writes, lost data, crashes, hangs and errors
// that are ignored or hidden.
//
//	failsweep -- go test ./...
//
// It works with programs in any language. See
// https://github.com/OMD-123/failsweep for examples and settings.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/OMD-123/failsweep/internal/pgproxy"
	"github.com/OMD-123/failsweep/internal/report"
	"github.com/OMD-123/failsweep/internal/settings"
	"github.com/OMD-123/failsweep/internal/sweep"
)

// Exit codes.
const (
	exitClean    = 0
	exitFindings = 1
	exitTrouble  = 2
	exitStopped  = 130
)

const usage = `failsweep finds out what your program does when its database fails.
It runs your own tests again and again, each time with one Postgres call failing.

  failsweep [flags] -- COMMAND     run your tests, for example: failsweep -- go test ./...
  failsweep [flags]                run what failsweep.json says
  failsweep init                   write a failsweep.json for this project
  failsweep replay ID              run one finding again and show every step
  failsweep accept ID --reason ""  a finding is fine: do not report it again
  failsweep show [ID]              print the last sweep, or one finding from it
  failsweep completion SHELL       print completions for bash, zsh or fish
  failsweep version

Flags:
`

// lastFile keeps the newest result, for replay and accept.
var lastFile = filepath.Join(".failsweep", "last.json")

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, out, errs io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() { // a second Ctrl+C ends at once
		<-ctx.Done()
		stop()
	}()
	code, err := dispatch(ctx, args, out, errs)
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(errs, "failsweep:", err)
		return exitTrouble
	}
	return code
}

func dispatch(ctx context.Context, args []string, out, errs io.Writer) (int, error) {
	verb := ""
	if len(args) > 0 {
		verb = args[0]
	}
	switch verb {
	case "completion":
		return sweepTests(ctx, nil, out, errs, args[1:])
	case "init":
		return initProject(args[1:], out, errs)
	case "accept":
		return accept(args[1:], out, errs)
	case "show":
		return show(args[1:], out, errs)
	case "replay":
		return replay(ctx, args[1:], out, errs)
	case "run":
		return sweepTests(ctx, args[1:], out, errs, nil)
	case "version", "--version", "-version":
		fmt.Fprintln(out, "failsweep", version())
		return exitClean, nil
	case "help":
		args = []string{"-h"}
	}
	return sweepTests(ctx, args, out, errs, nil)
}

// release is set when a release is built.
var release string

func version() string {
	if release != "" {
		return release
	}
	if b, ok := debug.ReadBuildInfo(); ok && b.Main.Version != "" {
		return b.Main.Version
	}
	return "unknown"
}

// list is a flag that may be given more than once.
type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(s string) error { *l = append(*l, s); return nil }

// options are the flags that say what to run and against what.
type options struct {
	file, db   string
	port       int
	env, hosts list
}

func (o *options) add(f *flag.FlagSet) {
	f.StringVar(&o.file, "config", settings.FileName, "settings `file`")
	f.StringVar(&o.db, "db", "", "`address` of the test database, or $NAME for a variable; found by itself if you leave it out")
	f.IntVar(&o.port, "port", 0, "always listen on this port, for projects with the database address in a file; 0 means any free port")
	f.Var(&o.env, "env", "`NAME=VALUE` for the tests; {url}, {addr}, {host} and {port} stand for the address of failsweep")
	f.Var(&o.hosts, "allow-host", "allow a test database on this `host`; without it, only databases on this computer are allowed")
}

func addShowFlags(f *flag.FlagSet) *bool {
	return f.Bool("no-color", false, "do not color the output")
}

func addAcceptFlags(f *flag.FlagSet) (*string, *string) {
	file := f.String("config", settings.FileName, "settings `file`")
	reason := f.String("reason", "", "why this finding is fine")
	return file, reason
}

type replayFlagValues struct {
	patience *float64
	longest  *time.Duration
	noColor  *bool
}

func addReplayFlags(f *flag.FlagSet, o *options) replayFlagValues {
	o.add(f)
	return replayFlagValues{
		patience: f.Float64("patience", 4, "a run is stuck after this many times its normal time, plus 15 seconds"),
		longest:  f.Duration("test-timeout", 10*time.Minute, "limit for a normal run of one test"),
		noColor:  f.Bool("no-color", false, "do not color the output"),
	}
}

func newFlags(name string, errs io.Writer) *flag.FlagSet {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(errs)
	return f
}

// newText makes the text report for out. Color is on only for a terminal.
func newText(out io.Writer, noColor bool) *report.Text {
	text := &report.Text{Out: out}
	if f, ok := out.(*os.File); ok {
		text.Color = report.Color(f, noColor)
	}
	return text
}

// bench is everything that is ready to run tests.
type bench struct {
	cfg     settings.Config
	proxy   *pgproxy.Proxy
	db      settings.Database
	env     []string // for the tests, through the proxy
	changed []string
}

// prepare reads the settings, finds the database and starts the proxy.
func prepare(o options) (*bench, error) {
	cfg, err := settings.Load(o.file, o.file != settings.FileName)
	if err != nil {
		return nil, err
	}
	given := o.db
	if given == "" {
		given = cfg.Database
	}
	db, err := settings.FindDatabase(given, ".", os.Environ())
	if err != nil {
		return nil, err
	}
	allowed := db.Local()
	for _, h := range append(o.hosts, cfg.AllowHosts...) {
		allowed = allowed || h == db.Host
	}
	if !allowed {
		return nil, fmt.Errorf("the database is on %s, which is not this computer.\nfailsweep breaks connections on purpose, so use a test database. If this is one, add: --allow-host %s", db.Host, db.Host)
	}
	network, addr := db.Network()
	c, err := net.DialTimeout(network, addr, 5*time.Second)
	if err != nil {
		return nil, fmt.Errorf("cannot reach the database at %s (%s). Is it running?\n%w", db, db.From, err)
	}
	c.Close()
	extra := map[string]string{}
	for k, v := range cfg.Env {
		extra[k] = v
	}
	for _, kv := range o.env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("--env needs NAME=VALUE, not %q", kv)
		}
		extra[k] = v
	}
	port := o.port
	if port == 0 {
		port = cfg.Port
	}
	if port < 0 || port > 65535 {
		return nil, fmt.Errorf("%d is not a port", port)
	}
	p, err := pgproxy.Start(net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), pgproxy.Address{Network: network, Addr: addr})
	if err != nil {
		return nil, err
	}
	b := &bench{cfg: cfg, proxy: p, db: db}
	b.env, b.changed = db.Redirect(os.Environ(), p.Addr(), extra)
	return b, nil
}

func sweepTests(ctx context.Context, args []string, out, errs io.Writer, complete []string) (int, error) {
	f := newFlags("failsweep", errs)
	f.Usage = func() { fmt.Fprint(errs, usage); f.PrintDefaults() }
	var o options
	o.add(f)
	var tests list
	f.Var(&tests, "test", "`name` of a test to run in place of {test}; may be repeated")
	which := f.String("faults", "", "only these failures, with commas between: drop, lost-reply, error, hang")
	only := f.String("only", "", "only statements that contain this `text`")
	budget := f.Duration("budget", 10*time.Minute, "stop after this long; 0 means no limit")
	most := f.Int("max", 0, "stop after this many failures; 0 means no limit")
	hangs := f.Int("hangs", 1, "how many calls to leave without an answer; each one takes about a minute")
	patience := f.Float64("patience", 4, "a run is stuck after this many times its normal time, plus 15 seconds")
	longest := f.Duration("test-timeout", 10*time.Minute, "limit for a normal run of one test")
	dry := f.Bool("dry-run", false, "show what would be tried, and stop")
	failOn := f.String("fail-on", "any", "which findings give exit code 1: any, serious or never")
	jsonFile := f.String("json", "", "also write the result to this `file`")
	markdown := f.String("markdown", "", "also write a summary to this `file`")
	noColor := f.Bool("no-color", false, "do not color the output")
	if complete != nil {
		return completion(complete, out, f)
	}
	if err := f.Parse(args); err != nil {
		return exitClean, helpOr(err)
	}
	if *failOn != "any" && *failOn != "serious" && *failOn != "never" {
		return 0, fmt.Errorf("--fail-on must be any, serious or never, not %q", *failOn)
	}
	if !validWait(*patience, *longest) || *hangs < 0 || *most < 0 || *budget < 0 {
		return 0, errors.New("--patience must be at least 1, and no limit may be negative")
	}
	faults, err := parseFaults(*which)
	if err != nil {
		return 0, err
	}
	b, err := prepare(o)
	if err != nil {
		return 0, err
	}
	defer b.proxy.Close()
	cfg := b.cfg
	budgetGiven := false
	f.Visit(func(g *flag.Flag) { budgetGiven = budgetGiven || g.Name == "budget" })
	if !budgetGiven {
		if *budget, err = cfg.TimeBudget(*budget); err != nil {
			return 0, err
		}
	}
	ignore, err := settings.Compile(cfg.Ignore)
	if err != nil {
		return 0, err
	}
	command := f.Args()
	fromFile := len(command) == 0
	if fromFile {
		command = cfg.Command
	}
	if len(command) == 0 {
		return 0, errors.New("nothing to run. Give the command that runs your tests, for example\n  failsweep -- go test ./...\nor write a failsweep.json with\n  failsweep init")
	}
	names := []string(tests)
	if wantsNames := strings.Contains(strings.Join(command, " "), "{test}"); !wantsNames {
		if len(names) > 0 {
			return 0, errors.New("--test needs a command with {test} in it, for example: go test -run ^{test}$ ./...")
		}
	} else if len(names) == 0 {
		if names = cfg.Tests; len(names) == 0 {
			if names, err = listTests(ctx, cfg); err != nil {
				return 0, err
			}
		}
	}

	text := newText(out, *noColor)
	if e, ok := errs.(*os.File); ok {
		text.Live = report.Terminal(e)
	}
	fmt.Fprintf(out, "database %s (%s)\n", b.db, b.db.From)
	accepted := map[string]string{}
	for _, a := range cfg.Accepted {
		accepted[a.ID] = a.Reason
	}
	s := &sweep.Sweep{Command: command, Env: b.env, Tests: names, Proxy: b.proxy,
		Planner: &sweep.Planner{Faults: faults, Ignore: ignore, Only: *only, Hangs: *hangs},
		Budget:  *budget, Max: *most, Patience: *patience, Longest: *longest, DryRun: *dry, Accepted: accepted, Log: text}
	if *dry {
		s.Log = plan{text}
	}
	r, err := s.Run(ctx)
	if errors.Is(err, sweep.ErrNoCalls) {
		return 0, noCalls(b, r)
	}
	if err != nil {
		return 0, err
	}
	r.Tool = version()
	if *dry {
		fmt.Fprintf(out, "\n%d failures would be tried.\n", r.Left)
		return exitClean, nil
	}
	text.Summary(r)
	if err := save(r, *jsonFile, *markdown); err != nil {
		return 0, err
	}
	if ctx.Err() != nil {
		return exitStopped, nil
	}
	for _, x := range r.Findings {
		if x.Accepted == "" && (*failOn == "any" || *failOn == "serious" && x.Verdict.IsSerious()) {
			return exitFindings, nil
		}
	}
	return exitClean, nil
}

// plan prints the steps of a dry run.
type plan struct{ *report.Text }

func (p plan) Test(test string, took time.Duration, calls int, steps []sweep.Step) {
	p.Text.Test(test, took, calls, steps)
	for _, s := range steps {
		fmt.Fprintf(p.Out, "  %-10s %s\n", s.Fault, sweep.Short(s.Site, 160))
	}
}

func helpOr(err error) error {
	if errors.Is(err, flag.ErrHelp) {
		return err
	}
	return fmt.Errorf("%w (see failsweep help)", err)
}

func parseFaults(s string) ([]pgproxy.Fault, error) {
	if s == "" {
		return nil, nil
	}
	var out []pgproxy.Fault
	for _, name := range strings.Split(s, ",") {
		known := false
		for _, f := range sweep.AllFaults {
			if string(f) == strings.TrimSpace(name) {
				out, known = append(out, f), true
			}
		}
		if !known {
			return nil, fmt.Errorf("--faults: there is no failure called %q; choose from drop, lost-reply, error, hang", name)
		}
	}
	return out, nil
}

// listTests runs the command that prints the names of the tests.
func listTests(ctx context.Context, cfg settings.Config) ([]string, error) {
	if len(cfg.List) == 0 {
		return nil, errors.New(`the command has {test} in it, so failsweep needs names: use --test NAME, or "tests" or "list" in failsweep.json`)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, cfg.List[0], cfg.List[1:]...)
	// Two buffers: both are written at the same time.
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 3 * time.Second
	err := cmd.Run()
	names, err2 := settings.Names(stdout.String(), cfg.ListMatch)
	if err2 != nil {
		return nil, err2
	}
	if len(names) == 0 {
		why := "it printed no names"
		if err != nil {
			why = err.Error()
		}
		tail := strings.TrimSpace(stdout.String() + "\n" + stderr.String())
		return nil, fmt.Errorf("cannot list the tests with %q: %s\n%s", strings.Join(cfg.List, " "), why, tail[max(0, len(tail)-1500):])
	}
	return names, nil
}

// noCalls explains the most common mistake in the setup.
func noCalls(b *bench, r *sweep.Report) error {
	var s strings.Builder
	fmt.Fprintf(&s, "%v.\nThe tests ran, but they did not use the address that failsweep gave them.\n", sweep.ErrNoCalls)
	fmt.Fprintf(&s, "failsweep set these variables: %s\n", strings.Join(b.changed, ", "))
	s.WriteString("What usually helps:\n")
	s.WriteString("  - the tests read another variable: add --env NAME={url} (or {host} and {port})\n")
	s.WriteString("  - the address is in a file of the project: use --port 6543, and that port in the file\n")
	s.WriteString("  - the address is fixed in the code or in a settings file: read it from a variable instead\n")
	s.WriteString("  - the tests start their own database, for example with Testcontainers: give them a running one\n")
	s.WriteString("  - the tests run in a container, which cannot reach 127.0.0.1 on this computer: run them outside\n")
	s.WriteString("  - the tests were skipped, or none of them needs the database")
	for _, n := range r.Notes {
		fmt.Fprintf(&s, "\nnote: %s", n)
	}
	return errors.New(s.String())
}

// save keeps the result for later commands and writes the files that were
// asked for.
func save(r *sweep.Report, jsonFile, markdown string) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(r); err != nil {
		return err
	}
	dir := filepath.Dir(lastFile)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// The folder holds what the tests printed, so it must stay out of Git.
	if err := settings.WriteFile(filepath.Join(dir, ".gitignore"), []byte("*\n")); err != nil {
		return err
	}
	if err := settings.WriteFile(lastFile, b.Bytes()); err != nil {
		return err
	}
	if jsonFile != "" {
		if err := settings.WriteFile(jsonFile, b.Bytes()); err != nil {
			return err
		}
	}
	var md bytes.Buffer
	report.Markdown(&md, r)
	if markdown != "" {
		if err := settings.WriteFile(markdown, md.Bytes()); err != nil {
			return err
		}
	}
	if path := os.Getenv("GITHUB_STEP_SUMMARY"); path != "" {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_, err = f.Write(md.Bytes())
		return errors.Join(err, f.Close())
	}
	return nil
}

// readLast reads the newest result and marks the findings that the project
// accepted in failsweep.json since that sweep.
func readLast() (*sweep.Report, error) {
	raw, err := os.ReadFile(lastFile)
	if err != nil {
		return nil, errors.New("there is no result yet in this folder. Run failsweep first")
	}
	var r sweep.Report
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", lastFile, err)
	}
	cfg, err := settings.Load(settings.FileName, false)
	if err != nil {
		return nil, err
	}
	for _, a := range cfg.Accepted {
		for i := range r.Findings {
			if r.Findings[i].ID == a.ID {
				r.Findings[i].Accepted = a.Reason
			}
		}
	}
	return &r, nil
}

// finding picks one finding by the start of its id.
func finding(r *sweep.Report, id string) (sweep.Finding, error) {
	var hits []sweep.Finding
	for _, f := range r.Findings {
		if len(id) >= 4 && strings.HasPrefix(f.ID, id) {
			hits = append(hits, f)
		}
	}
	if len(hits) != 1 {
		return sweep.Finding{}, fmt.Errorf("the last result has no single finding %q", id)
	}
	return hits[0], nil
}

// find reads the newest result and picks one finding by the start of its id.
func find(id string) (*sweep.Report, sweep.Finding, error) {
	r, err := readLast()
	if err != nil {
		return nil, sweep.Finding{}, err
	}
	x, err := finding(r, id)
	if err != nil {
		return nil, sweep.Finding{}, err
	}
	return r, x, nil
}

// show prints the last sweep, or one finding from it.
func show(args []string, out, errs io.Writer) (int, error) {
	f := newFlags("failsweep show ID", errs)
	noColor := addShowFlags(f)
	id, err := flagsAnywhere(f, args)
	if err != nil {
		return exitClean, err
	}
	r, err := readLast()
	if err != nil {
		return exitClean, err
	}
	text := newText(out, *noColor)
	if id == "" {
		text.Summary(r)
		return exitClean, nil
	}
	x, err := finding(r, id)
	if err != nil {
		return exitClean, err
	}
	text.Finding(1, x)
	return exitClean, nil
}

// flagsAnywhere lets flags stand before and after the id.
func flagsAnywhere(f *flag.FlagSet, args []string) (string, error) {
	if err := f.Parse(args); err != nil {
		return "", helpOr(err)
	}
	id := f.Arg(0)
	if f.NArg() > 1 {
		if err := f.Parse(f.Args()[1:]); err != nil {
			return "", helpOr(err)
		}
		if f.NArg() > 0 {
			return "", fmt.Errorf("too much text: %q", f.Args())
		}
	}
	return id, nil
}

func accept(args []string, out, errs io.Writer) (int, error) {
	f := newFlags("failsweep accept ID", errs)
	file, reason := addAcceptFlags(f)
	id, err := flagsAnywhere(f, args)
	if err != nil {
		return exitClean, err
	}
	if id == "" || strings.TrimSpace(*reason) == "" {
		return 0, errors.New(`use: failsweep accept ID --reason "why this is fine"`)
	}
	_, x, err := find(id)
	if err != nil {
		return 0, err
	}
	cfg, err := settings.Load(*file, false)
	if err != nil {
		return 0, err
	}
	entry := settings.Accepted{ID: x.ID, Finding: string(x.Verdict), SQL: sweep.Short(x.Step.Site, 200), Reason: *reason}
	found := false
	for i := range cfg.Accepted {
		if cfg.Accepted[i].ID == x.ID {
			cfg.Accepted[i], found = entry, true
		}
	}
	if !found {
		cfg.Accepted = append(cfg.Accepted, entry)
	}
	if err := cfg.Save(*file); err != nil {
		return 0, err
	}
	fmt.Fprintf(out, "Accepted %s (%s). It is written down in %s.\n", x.ID, entry.Finding, *file)
	return exitClean, nil
}

func validWait(patience float64, longest time.Duration) bool {
	return patience >= 1 && !math.IsInf(patience, 0) && longest >= 0
}

func replay(ctx context.Context, args []string, out, errs io.Writer) (int, error) {
	f := newFlags("failsweep replay ID", errs)
	var o options
	flags := addReplayFlags(f, &o)
	id, err := flagsAnywhere(f, args)
	if err != nil {
		return exitClean, err
	}
	if id == "" {
		return 0, errors.New("use: failsweep replay ID")
	}
	if !validWait(*flags.patience, *flags.longest) {
		return 0, errors.New("--patience must be at least 1, and no limit may be negative")
	}
	last, x, err := find(id)
	if err != nil {
		return 0, err
	}
	b, err := prepare(o)
	if err != nil {
		return 0, err
	}
	defer b.proxy.Close()
	text := newText(out, *flags.noColor)
	s := &sweep.Sweep{Command: last.Command, Env: b.env, Proxy: b.proxy, Patience: *flags.patience, Longest: *flags.longest}
	got, err := s.Replay(ctx, x)
	if err != nil {
		return 0, err
	}
	text.Finding(1, got.Finding)
	fmt.Fprint(out, "\nWhat went to the database around the failure:\n")
	text.Calls(got.Finding.Calls)
	fmt.Fprintf(out, "\nWhat the test printed:\n%s\n", strings.TrimSpace(got.Finding.Output))
	if !got.Same {
		fmt.Fprintln(out, "\nThis time it did not happen. If you just fixed it: well done.")
		return exitClean, nil
	}
	return exitFindings, nil
}

func initProject(args []string, out, errs io.Writer) (int, error) {
	f := newFlags("failsweep init", errs)
	if err := f.Parse(args); err != nil {
		return exitClean, helpOr(err)
	}
	if _, err := os.Stat(settings.FileName); err == nil {
		return 0, fmt.Errorf("%s is already there", settings.FileName)
	}
	cfg, tool, err := settings.Detect(".")
	if err != nil {
		return 0, fmt.Errorf("%w.\nGive the command yourself, for example: failsweep -- make test", err)
	}
	if err := cfg.Save(settings.FileName); err != nil {
		return 0, err
	}
	fmt.Fprintf(out, "Wrote %s for %s:\n  %s\n", settings.FileName, tool, strings.Join(cfg.Command, " "))
	fmt.Fprintln(out, "Point it at the tests that use the database if you can; fewer tests make it faster.")
	fmt.Fprintln(out, "Next: failsweep --dry-run")
	return exitClean, nil
}
