// Package report tells people what a sweep found.
package report

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/OMD-123/failsweep/internal/pgproxy"
	"github.com/OMD-123/failsweep/internal/sweep"
)

type advice struct{ title, means, fix string }

var advices = map[sweep.Verdict]advice{
	sweep.DuplicateWrite: {"DUPLICATE WRITE",
		"The database had saved the work, but the answer got lost. The program tried again and saved it a second time.",
		"Make the second try harmless: send a unique key with the write (ON CONFLICT DO NOTHING), or look first whether it was saved."},
	sweep.SilentLoss: {"SILENT LOSS",
		"A call failed, data was not saved, and the test still passed. Nobody would notice.",
		"Return the error, or at least log it. If losing this data is fine, accept the finding."},
	sweep.Crash: {"CRASH",
		"One failed call stopped the whole program.",
		"Handle the error where it happens. In Node, a connection pool also needs an 'error' listener. Check first that the crash is not in the test itself."},
	sweep.Stuck: {"STUCK",
		"The program waits for something that will never come.",
		"Give database calls a time limit: a deadline in the code, the driver's query timeout, or statement_timeout."},
	sweep.IgnoredError: {"IGNORED ERROR",
		"A call failed, and the program went on as if nothing was wrong.",
		"Return the error of this call. \"There is nothing\" and \"could not look\" are different answers."},
	sweep.HiddenError: {"HIDDEN ERROR",
		"The program reported something other than the real problem, so people would look in the wrong place.",
		"Pass the database error on, or log it."},
}

var faults = map[pgproxy.Fault]string{
	pgproxy.Drop:      "the connection closed before the database got the call",
	pgproxy.LostReply: "the database did the work, and the connection closed before the answer",
	pgproxy.Error:     "the database answered with an error (statement timeout)",
	pgproxy.Hang:      "the database never answered",
}

const (
	red   = "\x1b[31m"
	green = "\x1b[32m"
)

// Text prints progress and results for people.
type Text struct {
	Out   io.Writer
	Live  *os.File // shows a line that keeps changing; nil turns it off
	Color bool     // color the results; on only for a terminal

	live bool
}

// Terminal returns f if a person is looking at it, and nil otherwise.
func Terminal(f *os.File) *os.File {
	if st, err := f.Stat(); err != nil || st.Mode()&os.ModeCharDevice == 0 || os.Getenv("CI") != "" || os.Getenv("TERM") == "dumb" {
		return nil
	}
	return f
}

// Color reports whether f should use color: it needs a terminal, NO_COLOR
// unset and the flag off. On Windows it may switch color codes on in the
// console; the returned function puts the console back as it was, so call
// it when the program ends. With --no-color or NO_COLOR the console is not
// touched at all.
func Color(f *os.File, noColor bool) (bool, func()) {
	if noColor || os.Getenv("NO_COLOR") != "" || Terminal(f) == nil {
		return false, func() {}
	}
	return enableColor(f)
}

func (t *Text) clear() {
	if t.live {
		fmt.Fprintf(t.Live, "\r%78s\r", "")
		t.live = false
	}
}

func (t *Text) printf(format string, a ...any) {
	t.clear()
	fmt.Fprintf(t.Out, format, a...)
}

func (t *Text) paint(color, s string) string {
	if !t.Color {
		return s
	}
	return color + s + "\x1b[0m"
}

func (t *Text) verdict(v sweep.Verdict, s string) string {
	if v.IsSerious() {
		return t.paint(red, s)
	}
	return s
}

// Test is part of sweep.Log.
func (t *Text) Test(test string, took time.Duration, calls int, steps []sweep.Step) {
	about := time.Duration(len(steps)) * took
	t.printf("%s: %d database calls, %s to try (about %s)\n", sweep.Label(test), calls, plural(len(steps), "failure"), human(about))
}

// Skipped is part of sweep.Log.
func (t *Text) Skipped(s sweep.Skip) {
	t.printf("%s: skipped, %s\n", sweep.Label(s.Test), s.Why)
	if s.Output != "" {
		fmt.Fprintln(t.Out, indent(lastLines(s.Output, 12)))
	}
}

// Trying is part of sweep.Log.
func (t *Text) Trying(i, n int, s sweep.Step) {
	if t.Live == nil {
		return
	}
	t.clear()
	fmt.Fprintf(t.Live, "  %d of %d: %s", i, n, sweep.Short(string(s.Fault)+" on "+s.Site, 55))
	t.live = true
}

// Found is part of sweep.Log.
func (t *Text) Found(f sweep.Finding) {
	mark := ""
	if f.Accepted != "" {
		mark = " (accepted)"
	}
	title := strings.ToLower(advices[f.Verdict].title)
	t.printf("  found %s  %s%s\n", f.ID, t.verdict(f.Verdict, title), mark)
}

// Finding explains one finding.
func (t *Text) Finding(n int, f sweep.Finding) {
	a := advices[f.Verdict]
	t.printf("\n%d. %s  %s\n", n, t.verdict(f.Verdict, a.title), f.ID)
	line := func(name, text string) { fmt.Fprintf(t.Out, "   %-8s %s\n", name, text) }
	if f.Test != "" {
		line("test", f.Test)
	}
	line("failure", faults[f.Step.Fault])
	for _, x := range f.Also {
		line("", "also when "+faults[x])
	}
	line("at", sweep.Short(f.Step.Site, 300))
	line("result", sweep.Short(f.Why, 300))
	line("means", a.means)
	line("fix", a.fix)
	line("again", "failsweep replay "+f.ID)
}

// Summary prints the end of a sweep.
func (t *Text) Summary(r *sweep.Report) {
	fresh, accepted := split(r)
	for i, f := range fresh {
		t.Finding(i+1, f)
	}
	t.printf("\n%s\n", headline(r, len(fresh), len(accepted)))
	for i, n := range details(r) {
		if i == 0 { // how many failures were handled or recovered
			n = t.paint(green, n)
		}
		fmt.Fprintf(t.Out, "  %s\n", n)
	}
	if len(fresh) > 0 {
		fmt.Fprintf(t.Out, "\nLook at the code behind each finding: some may be on purpose. For those:\n  failsweep accept %s --reason \"why this is fine\"\n", fresh[0].ID)
	}
}

// split puts serious findings first and accepted ones apart.
func split(r *sweep.Report) (fresh, accepted []sweep.Finding) {
	rank := map[sweep.Verdict]int{}
	for i, v := range sweep.Findings {
		rank[v] = i
	}
	for _, f := range r.Findings {
		if f.Accepted != "" {
			accepted = append(accepted, f)
		} else {
			fresh = append(fresh, f)
		}
	}
	sort.SliceStable(fresh, func(i, j int) bool { return rank[fresh[i].Verdict] < rank[fresh[j].Verdict] })
	return fresh, accepted
}

func headline(r *sweep.Report, fresh, accepted int) string {
	s := plural(fresh, "finding")
	if fresh == 0 {
		s = "No findings"
	}
	if accepted > 0 {
		s += fmt.Sprintf(" (and %d accepted)", accepted)
	}
	return fmt.Sprintf("%s in %s, %s tried in %s.", s, plural(r.Tests, "test"), plural(len(r.Tries), "failure"), human(time.Duration(r.Seconds*float64(time.Second))))
}

// details lists what a reader must know to trust the result.
func details(r *sweep.Report) []string {
	n := r.Count()
	out := []string{fmt.Sprintf("%d handled, %d recovered", n[sweep.Handled], n[sweep.Recovered])}
	add := func(count int, format string, a ...any) {
		if count > 0 {
			out = append(out, fmt.Sprintf(format, a...))
		}
	}
	add(n[sweep.NotReached], "%d not reached: the call did not come up again", n[sweep.NotReached])
	add(n[sweep.NotRepeated], "%d not repeated: a problem showed up once, but not twice in a row", n[sweep.NotRepeated])
	add(r.Unsteady, "%s left out, because they differ from run to run", plural(r.Unsteady, "call"))
	add(len(r.Skipped), "%s skipped", plural(len(r.Skipped), "test"))
	if r.Stopped != "" {
		out = append(out, fmt.Sprintf("NOT COMPLETE: %s, %s not tried", r.Stopped, plural(r.Left, "planned failure")))
	}
	for _, s := range r.Notes {
		out = append(out, "note: "+s)
	}
	return out
}

// Markdown writes the result for a pull request or a CI summary. It leaves out
// what the tests printed, because that may hold private data.
func Markdown(w io.Writer, r *sweep.Report) {
	fresh, accepted := split(r)
	fmt.Fprintf(w, "## failsweep\n\n**%s**\n\n", headline(r, len(fresh), len(accepted)))
	if len(fresh) > 0 {
		fmt.Fprint(w, "| Finding | Id | Test | Failure | Statement |\n|---|---|---|---|---|\n")
		for _, f := range fresh {
			fmt.Fprintf(w, "| %s | `%s` | %s | %s | %s |\n", strings.ToLower(advices[f.Verdict].title), f.ID, cell(f.Test, 80), kinds(f), cell(f.Step.Site, 160))
		}
		fmt.Fprint(w, "\n")
		done := map[sweep.Verdict]bool{}
		for _, f := range fresh {
			if a := advices[f.Verdict]; !done[f.Verdict] {
				done[f.Verdict] = true
				fmt.Fprintf(w, "- **%s**: %s %s\n", strings.ToLower(a.title), a.means, a.fix)
			}
		}
		fmt.Fprint(w, "\n")
	}
	for _, s := range details(r) {
		fmt.Fprintf(w, "- %s\n", strings.NewReplacer("\n", " ", "<", "&lt;").Replace(s))
	}
}

// kinds lists the failures that lead to a finding.
func kinds(f sweep.Finding) string {
	s := string(f.Step.Fault)
	for _, x := range f.Also {
		s += ", " + string(x)
	}
	return s
}

// cell makes text safe inside a table.
func cell(s string, n int) string {
	if s == "" {
		return ""
	}
	s = strings.NewReplacer("`", "'", "|", "\\|", "\r", " ", "\n", " ").Replace(sweep.Short(s, n))
	return "`" + s + "`"
}

// Calls prints what went to the database around a failure.
func (t *Text) Calls(calls []pgproxy.Call) {
	for _, c := range calls {
		end := c.Tag
		switch {
		case c.Injected == pgproxy.LostReply:
			end = t.paint(red, c.Tag+", but THE ANSWER WAS LOST")
		case c.Injected != pgproxy.None:
			end = "FAILED HERE (" + string(c.Injected) + ")"
		case c.ErrCode != "":
			end = "error " + c.ErrCode
		case c.Tag == "":
			end = "no answer"
		}
		t.printf("  connection %-3d %-70s %s\n", c.Conn, sweep.Short(c.Shape, 67), end)
	}
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

func human(d time.Duration) string {
	switch {
	case d < 10*time.Second:
		return d.Round(100 * time.Millisecond).String()
	case d < time.Hour:
		return d.Round(time.Second).String()
	}
	return d.Round(time.Minute).String()
}

func indent(s string) string {
	return "    " + strings.ReplaceAll(strings.TrimSpace(s), "\n", "\n    ")
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(s, "\r", "")), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}
