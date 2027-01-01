package sweep

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/OMD-123/failsweep/internal/pgproxy"
	"github.com/OMD-123/failsweep/internal/sqltext"
)

// Verdict says how the program dealt with a failure.
type Verdict string

const (
	DuplicateWrite Verdict = "duplicate-write"
	SilentLoss     Verdict = "silent-loss"
	Crash          Verdict = "crash"
	Stuck          Verdict = "stuck"
	IgnoredError   Verdict = "ignored-error"
	HiddenError    Verdict = "hidden-error"

	Handled     Verdict = "handled"
	Recovered   Verdict = "recovered"
	NotReached  Verdict = "not-reached"
	NotRepeated Verdict = "not-repeated"
)

// Findings lists the verdicts that need a look, the most serious first.
var Findings = []Verdict{DuplicateWrite, SilentLoss, Crash, Stuck, IgnoredError, HiddenError}

// IsFinding is true if a person should look at it.
func (v Verdict) IsFinding() bool {
	for _, f := range Findings {
		if f == v {
			return true
		}
	}
	return false
}

// IsSerious is true for wrong data and for crashes.
func (v Verdict) IsSerious() bool { return v == DuplicateWrite || v == SilentLoss || v == Crash }

// Outcome is one run of a test.
type Outcome struct {
	Passed   bool
	TimedOut bool
	Took     time.Duration
	Output   *Output
	Rec      pgproxy.Recording
}

// normal is what a test does when nothing fails.
type normal struct {
	took  time.Duration
	saved map[string]int // only what is the same in both normal runs
	signs signs
	fails map[place]bool // calls that the database refuses in both normal runs
	idle  map[place]bool // writes that change nothing in both normal runs
}

// place is a call that can be found again in another run.
type place struct {
	shape string
	nth   int
}

// expected says why a test that passes in spite of a failure is right: there
// was nothing to lose, or the test is about an error, and it got one. Without this, every test that checks for a
// refused statement would look like an ignored error.
func (n normal) expected(calls []pgproxy.Call, t Step) string {
	if n.fails[place{t.Shape, t.Nth}] {
		return "this call fails in a normal run too, so the test expects an error"
	}
	if n.idle[place{t.Shape, t.Nth}] {
		return "this call changes nothing in a normal run, so nothing was lost"
	}
	if len(n.fails) == 0 {
		return ""
	}
	came := map[place]bool{}
	for _, c := range calls {
		came[place{c.Shape, c.Nth}] = true
	}
	for p := range n.fails {
		if !came[p] {
			return "the program stopped, and the test expects an error"
		}
	}
	return ""
}

func newNormal(a, b Outcome) normal {
	n := normal{took: max(a.Took, b.Took), saved: map[string]int{}, signs: a.Output.signs | b.Output.signs,
		fails: map[place]bool{}, idle: map[place]bool{}}
	idle := func(c pgproxy.Call) bool { return c.Kind == sqltext.Write && c.Tag != "" && rowCount(c.Tag) == 0 }
	before := map[place]pgproxy.Call{}
	for _, c := range a.Rec.Calls {
		before[place{c.Shape, c.Nth}] = c
	}
	for _, c := range b.Rec.Calls {
		p := place{c.Shape, c.Nth}
		if c.ErrCode != "" && before[p].ErrCode != "" {
			n.fails[p] = true
		}
		if idle(c) && idle(before[p]) {
			n.idle[p] = true
		}
	}
	first, second := savedRows(a.Rec.Calls), savedRows(b.Rec.Calls)
	for shape, rows := range second {
		if first[shape] == rows {
			n.saved[shape] = rows
		}
	}
	return n
}

// judge compares a run with one failure to the normal runs.
func judge(n normal, r Outcome, t Step) (Verdict, string) {
	if !r.Rec.Applied {
		return NotReached, "the call did not happen this time"
	}
	took, usual := r.Took.Round(100*time.Millisecond), n.took.Round(100*time.Millisecond)
	if r.TimedOut {
		if t.Fault == pgproxy.Hang {
			return Stuck, fmt.Sprintf("the database never answered, and after %s nothing had given up (normally the test takes %s)", took, usual)
		}
		return Stuck, fmt.Sprintf("the test was still running after %s (normally it takes %s)", took, usual)
	}
	saved := savedRows(r.Rec.Calls)
	if t.Fault == pgproxy.LostReply {
		for _, s := range order(n.saved, t.Shape) {
			if saved[s] > n.saved[s] && sqltext.AddsUp(s) {
				return DuplicateWrite, fmt.Sprintf("%s saved instead of %d by: %s", rows(saved[s]), n.saved[s], s)
			}
		}
	}
	// Signs that a normal run shows too mean nothing.
	seen := r.Output.signs &^ n.signs
	if seen&signCrash != 0 {
		return Crash, "the output shows a crash: " + r.Output.crash
	}
	if !r.Passed {
		cause := signCause
		switch t.SQLState {
		case "40001":
			cause = signSerialization
		case "40P01":
			cause = signDeadlock
		}
		told := seen&cause != 0 || seen&signServer != 0
		if t.Fault == pgproxy.Error && !told {
			if r.Output.signs&signAborted == 0 {
				return HiddenError, "the test failed, but nothing in its output mentions the database error"
			}
			return Handled, "nothing was saved, but the message hides the first error"
		}
		return Handled, "the test failed with an error"
	}
	for _, s := range order(n.saved, t.Shape) {
		if saved[s] < n.saved[s] {
			return SilentLoss, fmt.Sprintf("the test passed, but %s saved instead of %d by: %s", rows(saved[s]), n.saved[s], s)
		}
	}
	for _, c := range r.Rec.Calls {
		if c.Shape == t.Shape && c.Nth > t.Nth && c.Delivered && c.ErrCode == "" {
			return Recovered, "the call was tried again"
		}
	}
	if why := n.expected(r.Rec.Calls, t); why != "" {
		return Handled, why
	}
	switch {
	case t.Fault == pgproxy.LostReply:
		return Recovered, "the same rows were saved, once"
	case t.Kind == sqltext.Read:
		return IgnoredError, "reading failed, nothing tried again, and the test still passed"
	case n.saved[t.Shape] > 0 || t.Kind == sqltext.Commit:
		return Recovered, "the same rows were saved"
	}
	return IgnoredError, "the call failed, nothing tried again, and the test still passed"
}

func rows(n int) string {
	if n == 1 {
		return "1 row was"
	}
	return fmt.Sprintf("%d rows were", n)
}

// order returns the statements in a fixed order, the one that failed first.
func order(m map[string]int, first string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if (keys[i] == first) != (keys[j] == first) {
			return keys[i] == first
		}
		return keys[i] < keys[j]
	})
	return keys
}

// signs are things that a test's output shows.
type signs uint8

const (
	signCause   signs = 1 << iota // the error that we gave
	signAborted                   // an error that follows from it
	signServer                    // a web app that answered "server error"
	signCrash
	signSerialization
	signDeadlock
)

var (
	// Go, Node, Vitest, and Node's own test runner, which survives a crash and
	// mentions it at the end.
	reCrash = regexp.MustCompile(`(?m)^.*(?:^panic: |^fatal error: |Unhandled 'error' event|Unhandled Rejection|UnhandledPromiseRejection|Uncaught Exception|an (?:uncaughtException|unhandledRejection) event|failureType: '(?:uncaughtException|unhandledRejection)').*$`)
	// Our own error. Its code must stand alone, and the name of this tool is no
	// proof: it may be part of a path.
	reSerialization = regexp.MustCompile(`\b40001\b|could not serialize access`)
	reDeadlock      = regexp.MustCompile(`\b40P01\b|deadlock detected`)
	reCause         = regexp.MustCompile(`\b` + pgproxy.ErrorCode + `\b|canceling statement|\(failsweep\)`)
	// An answer such as "500", but not a line of a file (shop.go:500), a time
	// (0.500s) or a part of a number (1,500).
	reServer = regexp.MustCompile(`(?i)(?:^|[^\w:.,]|["']:|status:)50[0-4]\b|internal server error|service unavailable`)
)

// Output keeps the end of what a test printed and what it showed on the way.
type Output struct {
	buf   []byte
	seen  int // how much of buf was already searched
	signs signs
	crash string
}

const (
	keepOutput = 64 << 10
	maxOutput  = 1 << 20
)

func (o *Output) Write(p []byte) (int, error) {
	o.buf = append(o.buf, p...)
	if len(o.buf) > maxOutput {
		o.search()
		o.buf = append([]byte(nil), o.buf[len(o.buf)-keepOutput:]...)
		o.seen = len(o.buf)
	}
	return len(p), nil
}

// search looks for signs in what is new, with some overlap.
func (o *Output) search() {
	s := string(o.buf[max(0, o.seen-512):])
	o.seen = len(o.buf)
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(s, w) {
				return true
			}
		}
		return false
	}
	if reSerialization.MatchString(s) {
		o.signs |= signSerialization
	}
	if reDeadlock.MatchString(s) {
		o.signs |= signDeadlock
	}
	if reCause.MatchString(s) {
		o.signs |= signCause
	}
	if has("25P02", "current transaction is aborted") {
		o.signs |= signAborted
	}
	if reServer.MatchString(s) {
		o.signs |= signServer
	}
	if m := reCrash.FindString(s); m != "" {
		o.signs |= signCrash
		if o.crash == "" {
			o.crash = Short(strings.TrimSpace(m), 200)
		}
	}
}

// Tail returns the last part of the output.
func (o *Output) Tail(n int) string {
	if len(o.buf) <= n {
		return string(o.buf)
	}
	return "..." + strings.ToValidUTF8(string(o.buf[len(o.buf)-n:]), "")
}

// Short cuts long text.
func Short(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "..."
}
