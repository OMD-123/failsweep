package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/OMD-123/failsweep/internal/fakepg"
	"github.com/OMD-123/failsweep/internal/settings"
	"github.com/OMD-123/failsweep/internal/sweep"
)

// The test program stands in for someone's test command when it is called
// with "shop".
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "shop" {
		os.Exit(shop(os.Args[2]))
	}
	os.Exit(m.Run())
}

func shop(test string) int {
	if test == "names" {
		os.Stdout.WriteString("TestRetry\nTestSafe\nok shop 0.1s\n")
		return 0
	}
	if test == "broken" {
		os.Stdout.WriteString("building shop\n")
		os.Stderr.WriteString("shop.go is missing\n")
		return 1
	}
	u, err := url.Parse(os.Getenv("DATABASE_URL"))
	if err != nil || test == "TestNothing" {
		return 0
	}
	try := func() bool {
		c, err := fakepg.Dial(u.Host)
		if err != nil {
			return false
		}
		defer c.Conn.Close()
		got := c.Query("insert into charges values (500)")
		if strings.Contains(got, "E57014") {
			os.Stdout.WriteString("canceling statement\n")
		}
		return got == "C Z"
	}
	if try() || test == "TestRetry" && try() {
		return 0
	}
	return 1
}

// project is an empty folder and a database.
func project(t *testing.T) *fakepg.Server {
	t.Helper()
	t.Chdir(t.TempDir())
	for _, name := range []string{"PGHOST", "PGPORT", "GITHUB_STEP_SUMMARY"} {
		t.Setenv(name, "")
	}
	f := fakepg.Start(t)
	t.Setenv("DATABASE_URL", "postgres://me:secret-word@"+f.Addr()+"/shop")
	return f
}

func failsweep(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out, errs bytes.Buffer
	code := run(args, &out, &errs)
	all := out.String() + errs.String()
	if strings.Contains(all, "secret-word") {
		t.Errorf("%q prints the password:\n%s", args, all)
	}
	return code, all
}

func expect(t *testing.T, code int, words string, args ...string) string {
	t.Helper()
	got, out := failsweep(t, args...)
	if got != code || !strings.Contains(out, words) {
		t.Errorf("%q: exit code %d, want %d and %q, got:\n%s", args, got, code, words, out)
	}
	return out
}

func TestWholeUse(t *testing.T) {
	project(t)
	me := []string{os.Args[0], "shop"}
	cfg := settings.Config{Command: append(me, "{test}"), List: append(me, "names"), ListMatch: "^Test"}
	if err := cfg.Save(settings.FileName); err != nil {
		t.Fatal(err)
	}
	expect(t, exitClean, "3 failures would be tried", "--dry-run", "--hangs", "0")
	if _, err := os.Stat(lastFile); err == nil {
		t.Error("a dry run must not write a result")
	}

	out := expect(t, exitFindings, "DUPLICATE WRITE", "--hangs", "0", "--markdown", "sum.md", "--json", "out.json")
	if !strings.Contains(out, "2 rows were saved instead of 1") || !strings.Contains(out, "1 finding in 2 tests, 3 failures tried") {
		t.Errorf("got:\n%s", out)
	}
	var r sweep.Report
	raw, _ := os.ReadFile("out.json")
	if err := json.Unmarshal(raw, &r); err != nil || len(r.Findings) != 1 || r.Findings[0].Test != "TestRetry" {
		t.Fatalf("got %s, %v", raw, err)
	}
	if md, _ := os.ReadFile("sum.md"); !strings.Contains(string(md), "| duplicate write | `"+r.Findings[0].ID+"` | `TestRetry` | lost-reply |") {
		t.Errorf("got %s", md)
	}
	if ignore, _ := os.ReadFile(filepath.Join(".failsweep", ".gitignore")); string(ignore) != "*\n" {
		t.Errorf("got %q", ignore)
	}

	id := r.Findings[0].ID
	expect(t, exitFindings, "THE ANSWER WAS LOST", "replay", id, "--patience", "8", "--test-timeout", "20m")
	for _, args := range [][]string{{"--patience", "0"}, {"--patience", "NaN"}, {"--test-timeout", "-1s"}} {
		expect(t, exitTrouble, "--patience must be at least 1, and no limit may be negative", append([]string{"replay", id}, args...)...)
	}
	expect(t, exitFindings, "THE ANSWER WAS LOST", "replay", id)
	expect(t, exitTrouble, "why this is fine", "accept", id)
	expect(t, exitTrouble, "no single finding", "accept", "ffffffff", "--reason", "x")
	expect(t, exitClean, "Accepted "+id, "accept", id[:5], "--reason", "a test shop")
	expect(t, exitClean, "No findings (and 1 accepted)", "--hangs", "0")
	if c, err := settings.Load(settings.FileName, true); err != nil || len(c.Accepted) != 1 || c.ListMatch != "^Test" {
		t.Errorf("got %+v, %v", c, err)
	}
}

func TestShow(t *testing.T) {
	project(t)
	me := []string{os.Args[0], "shop"}
	cfg := settings.Config{Command: append(me, "{test}"), List: append(me, "names"), ListMatch: "^Test"}
	if err := cfg.Save(settings.FileName); err != nil {
		t.Fatal(err)
	}
	expect(t, exitFindings, "DUPLICATE WRITE", "--hangs", "0", "--test", "TestRetry")
	raw, err := os.ReadFile(lastFile)
	if err != nil {
		t.Fatal(err)
	}
	var r sweep.Report
	if err := json.Unmarshal(raw, &r); err != nil || len(r.Findings) == 0 {
		t.Fatalf("got %s, %v", raw, err)
	}
	id := r.Findings[0].ID

	out := expect(t, exitClean, "DUPLICATE WRITE", "show")
	if !strings.Contains(out, "TestRetry") {
		t.Errorf("show lacks the test:\\n%s", out)
	}
	out = expect(t, exitClean, "DUPLICATE WRITE", "show", id[:5])
	if !strings.Contains(out, "failsweep replay "+id) {
		t.Errorf("show lacks the replay hint:\\n%s", out)
	}
	expect(t, exitTrouble, "no single finding", "show", "ffffffff")

	// An accept after the sweep still hides the finding from show.
	expect(t, exitClean, "Accepted "+id, "accept", id[:5], "--reason", "a test shop")
	expect(t, exitClean, "No findings (and 1 accepted)", "show")
}

func TestCommandLine(t *testing.T) {
	project(t)
	summary := filepath.Join(t.TempDir(), "summary.md")
	t.Setenv("GITHUB_STEP_SUMMARY", summary)
	test := func(name string) []string { return []string{"--", os.Args[0], "shop", name} }
	flags := func(a ...string) []string { return append(append(a, "--hangs", "0"), test("TestRetry")...) }
	expect(t, exitFindings, "1 finding", flags()...)
	expect(t, exitFindings, "1 finding", flags("--fail-on", "serious")...)
	expect(t, exitClean, "1 finding", flags("--fail-on", "never")...)
	expect(t, exitClean, "2 handled", append([]string{"--hangs", "0", "--faults", "error,drop"}, test("TestSafe")...)...)
	expect(t, exitClean, "NOT COMPLETE", append([]string{"--max", "1", "--faults", "error,drop"}, test("TestSafe")...)...)
	if md, _ := os.ReadFile(summary); strings.Count(string(md), "## failsweep") != 5 {
		t.Errorf("got %s", md)
	}
	out := expect(t, exitTrouble, "no database calls", test("TestNothing")...)
	if !strings.Contains(out, "failsweep set these variables: DATABASE_URL, PGHOST, PGPORT") {
		t.Errorf("got:\n%s", out)
	}
}

// A list command that fails shows everything that it printed.
func TestBrokenList(t *testing.T) {
	project(t)
	me := []string{os.Args[0], "shop"}
	cfg := settings.Config{Command: append(me, "{test}"), List: append(me, "broken"), ListMatch: "^Test"}
	if err := cfg.Save(settings.FileName); err != nil {
		t.Fatal(err)
	}
	out := expect(t, exitTrouble, "cannot list the tests")
	for _, words := range []string{"building shop", "shop.go is missing", "exit status 1"} {
		if !strings.Contains(out, words) {
			t.Errorf("the message lacks %q:\n%s", words, out)
		}
	}
}

func TestNoColorFlag(t *testing.T) {
	project(t)
	expect(t, exitClean, "do not color the output", "-no-color", "--help")
	expect(t, exitTrouble, "no result yet", "replay", "-no-color", "12345678")
}

func TestMistakes(t *testing.T) {
	project(t)
	expect(t, exitClean, "failsweep init", "help")
	expect(t, exitClean, "failsweep init", "--help")
	expect(t, exitClean, "failsweep ", "version")
	expect(t, exitTrouble, "not defined", "--wrong")
	expect(t, exitTrouble, "nothing to run")
	expect(t, exitTrouble, "no failure called", "--faults", "fire", "--", "x")
	expect(t, exitTrouble, "--fail-on must be", "--fail-on", "x", "--", "x")
	expect(t, exitTrouble, "needs names", "--", "x", "{test}")
	expect(t, exitTrouble, "needs a command with {test}", "--test", "a", "--", "x")
	expect(t, exitTrouble, "NAME=VALUE", "--env", "a", "--", "x")
	expect(t, exitTrouble, "cannot run the test command", "--", "failsweep-no-such-program")
	expect(t, exitTrouble, "not a Postgres address", "--db", "mysql://me:secret-word@localhost/x", "--", "x")
	expect(t, exitTrouble, "--allow-host db.example.com", "--db", "postgres://me:secret-word@db.example.com/x", "--", "x")
	expect(t, exitTrouble, "no result yet", "replay", "12345678")
	expect(t, exitTrouble, "cannot tell how", "init")

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gone := ln.Addr().String()
	expect(t, exitTrouble, "is not a port", "--port", "70000", "--", "x")
	expect(t, exitTrouble, "listen tcp "+gone, "--port", gone[strings.LastIndex(gone, ":")+1:], "--", "x")
	ln.Close()
	expect(t, exitTrouble, "Is it running?", "--db", "postgres://"+gone+"/x", "--", "x")

	os.WriteFile("go.mod", []byte("module x"), 0o644)
	expect(t, exitClean, "Wrote failsweep.json for go test", "init")
	expect(t, exitTrouble, "already there", "init")
	os.WriteFile(settings.FileName, []byte(`{"comand": []}`), 0o644)
	expect(t, exitTrouble, "comand", "--", "x")
}
