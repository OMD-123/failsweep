package report

import (
	"bytes"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/OMD-123/failsweep/internal/pgproxy"
	"github.com/OMD-123/failsweep/internal/sweep"
)

func finding(v sweep.Verdict, f pgproxy.Fault, site string) sweep.Finding {
	x := sweep.Finding{ID: sweep.ID(v, site), Verdict: v, Test: "TestPay", Why: "2 rows instead of 1"}
	x.Step.Fault, x.Step.Site = f, site
	return x
}

func sample() *sweep.Report {
	loss := finding(sweep.SilentLoss, pgproxy.Error, "insert into audit values (?)")
	loss.Also = []pgproxy.Fault{pgproxy.Drop}
	ok := finding(sweep.IgnoredError, pgproxy.Error, "select ?")
	ok.Accepted = "a visitor counter"
	return &sweep.Report{Tests: 2, Seconds: 75, Findings: []sweep.Finding{
		finding(sweep.DuplicateWrite, pgproxy.LostReply, "commit after insert into a|b values (`?`)\n<b>"), loss, ok,
	}, Tries: make([]sweep.Try, 9)}
}

func has(t *testing.T, got string, words ...string) {
	t.Helper()
	for _, w := range words {
		if !strings.Contains(got, w) {
			t.Errorf("%q is missing in:\n%s", w, got)
		}
	}
}

func TestText(t *testing.T) {
	var out bytes.Buffer
	(&Text{Out: &out}).Summary(sample())
	got := out.String()
	r := sample()
	has(t, got, "1. DUPLICATE WRITE", "2. SILENT LOSS", "also when the connection closed",
		"2 findings", "1 accepted", "9 failures tried in 1m15s", "failsweep accept "+r.Findings[0].ID)
	if strings.Contains(got, "3. ") || strings.Contains(got, "\x1b") {
		t.Errorf("accepted findings and colours do not belong here:\n%s", got)
	}
}

func TestMarkdown(t *testing.T) {
	var out bytes.Buffer
	Markdown(&out, sample())
	got := out.String()
	has(t, got, "## failsweep", "| silent loss |", "| error, drop |", "a\\|b values ('?') <b>`")
	rows := 0
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, "| ") {
			rows++
			if n := strings.Count(strings.ReplaceAll(line, "\\|", ""), "|"); n != 6 {
				t.Errorf("%d bars, want 6: %s", n, line)
			}
		}
	}
	if rows != 3 {
		t.Errorf("%d rows, want a head and 2 findings:\n%s", rows, got)
	}
}

func TestNothingFound(t *testing.T) {
	var text, md bytes.Buffer
	r := &sweep.Report{Tests: 1}
	(&Text{Out: &text}).Summary(r)
	Markdown(&md, r)
	has(t, text.String(), "No findings")
	has(t, md.String(), "No findings")
	if strings.Contains(text.String()+md.String(), "accept") || strings.Contains(md.String(), "| Finding") {
		t.Errorf("got:\n%s\n%s", text.String(), md.String())
	}
}

func TestEveryVerdictHasAdvice(t *testing.T) {
	for _, v := range []sweep.Verdict{sweep.DuplicateWrite, sweep.SilentLoss, sweep.Crash, sweep.Stuck, sweep.IgnoredError, sweep.HiddenError} {
		if a := advices[v]; a.title == "" || a.means == "" || a.fix == "" {
			t.Errorf("%s has no advice", v)
		}
	}
}

// colorOn is Color with the console put back straight away.
func colorOn(f *os.File, noColor bool) bool {
	color, restore := Color(f, noColor)
	defer restore()
	return color
}

func TestColor(t *testing.T) {
	t.Setenv("CI", "")
	t.Setenv("TERM", "xterm")
	t.Setenv("NO_COLOR", "")
	dev, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	if colorOn(dev, false) {
		t.Error("a nonterminal character device should have no color")
	}
	// Exercise the positive case when run with an actual terminal. On Windows
	// /dev/tty can be an ordinary file.
	if term, err := os.Open("/dev/tty"); err == nil && runtime.GOOS != "windows" {
		defer term.Close()
		if !colorOn(term, false) || colorOn(term, true) {
			t.Error("a terminal should have color unless -no-color is set")
		}
		t.Setenv("NO_COLOR", "1")
		if colorOn(term, false) {
			t.Error("NO_COLOR should turn color off")
		}
		t.Setenv("NO_COLOR", "")
	}
	file, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if colorOn(file, false) {
		t.Error("a file should have no color")
	}
}

func TestTextColor(t *testing.T) {
	var out, found bytes.Buffer
	r := sample()
	r.Findings = append(r.Findings, finding(sweep.Crash, pgproxy.Drop, "select ?"))
	r.Tries[0].Verdict = sweep.Handled
	r.Tries[1].Verdict = sweep.Recovered
	(&Text{Out: &out, Color: true}).Summary(r)
	got := out.String()
	has(t, got, "\x1b[31mDUPLICATE WRITE\x1b[0m", "\x1b[31mSILENT LOSS\x1b[0m",
		"\x1b[31mCRASH\x1b[0m", "\x1b[32m1 handled, 1 recovered\x1b[0m")
	for _, line := range strings.Split(got, "\n") {
		if strings.Contains(line, "insert into") && strings.Contains(line, "\x1b") {
			t.Errorf("SQL text should not be colored: %q", line)
		}
	}
	f := finding(sweep.DuplicateWrite, pgproxy.LostReply, "commit")
	(&Text{Out: &found, Color: true}).Found(f)
	has(t, found.String(), "\x1b[31mduplicate write\x1b[0m")
	(&Text{Out: &found, Color: true}).Found(finding(sweep.Crash, pgproxy.Drop, "select ?"))
	has(t, found.String(), "\x1b[31mcrash\x1b[0m")
}

func TestCallsColor(t *testing.T) {
	var out bytes.Buffer
	calls := []pgproxy.Call{
		{Conn: 3, Shape: "commit", Tag: "COMMIT", Injected: pgproxy.LostReply},
		{Conn: 4, Shape: "insert into charges values (?)", Tag: "INSERT 0 1"},
	}
	(&Text{Out: &out, Color: true}).Calls(calls)
	got := out.String()
	has(t, got, "\x1b[31mCOMMIT, but THE ANSWER WAS LOST\x1b[0m")
	for _, line := range strings.Split(strings.TrimSpace(got), "\n") {
		if strings.Contains(line, "insert into") && strings.Contains(line, "\x1b") {
			t.Errorf("SQL text should not be colored: %q", line)
		}
	}
	if strings.Contains(got, "\x1b[31mcommit") {
		t.Errorf("SQL text should not be colored:\n%s", got)
	}
}

func TestSmall(t *testing.T) {
	for d, want := range map[time.Duration]string{75 * time.Second: "1m15s", 300 * time.Millisecond: "300ms"} {
		if got := human(d); got != want {
			t.Errorf("human(%v) = %q, want %q", d, got, want)
		}
	}
	if got := plural(1, "test") + ", " + plural(2, "test"); got != "1 test, 2 tests" {
		t.Error(got)
	}
	if got := lastLines("a\nb\nc\n", 2); strings.Contains(got, "a") || !strings.Contains(got, "c") {
		t.Errorf("got %q", got)
	}
}
