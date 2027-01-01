package sweep

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/OMD-123/failsweep/internal/pgproxy"
	"github.com/OMD-123/failsweep/internal/sqltext"
)

// session writes down calls on one connection. "|" starts a new batch, "!"
// marks an error, "x" a call that never ran.
func session(conn int, script string) []pgproxy.Call {
	var out []pgproxy.Call
	nth := map[string]int{}
	for batch, part := range strings.Split(script, "|") {
		inTx := false
		for _, sql := range strings.Split(part, ";") {
			sql = strings.TrimSpace(sql)
			c := pgproxy.Call{Conn: conn, Batch: batch, Delivered: true}
			switch {
			case strings.HasPrefix(sql, "!"):
				c.ErrCode, sql = "57014", sql[1:]
			case strings.HasPrefix(sql, "x "):
				c.Delivered, sql = false, sql[2:]
			default:
				c.Tag = "OK 1"
			}
			st := sqltext.Parse(sql)[0]
			c.Shape, c.Kind, c.Name = st.Shape, st.Kind, st.Name
			if c.Shape == "delete from nobody" && c.Tag != "" {
				c.Tag = "DELETE 0"
			}
			if c.Kind == sqltext.Commit && c.Tag != "" {
				c.Tag = "COMMIT"
			}
			nth[c.Shape]++
			c.Nth, c.InTx = nth[c.Shape], inTx
			out = append(out, c)
		}
	}
	return out
}

const ins = "insert into a values (?)"

func TestSavedRows(t *testing.T) {
	const w = "insert into a values (1)"
	for script, want := range map[string]int{
		w + "|" + w:                2,
		"begin|" + w + "|commit":   1,
		"begin|" + w + "|rollback": 0,
		"begin|" + w:               0, // never committed
		"begin|" + w + "|!" + w + "|" + w + "|rollback":                        0,
		w + ";" + w + ";!" + w:                                                 0, // one batch, undone as a whole
		w + ";!" + w + "|" + w:                                                 1,
		w + ";begin;" + w + ";commit":                                          2,
		"begin|" + w + "|savepoint a|" + w + "|rollback to a|release a|commit": 1,
		"begin|savepoint a|" + w + "|release savepoint a|commit":               1,
		"begin|savepoint a|" + w + "|savepoint b|" + w + "|rollback to savepoint a|" + w + "|rollback to a|" + w + "|commit": 1,
		"x " + w: 0,
	} {
		if got := savedRows(session(1, script))[ins]; got != want {
			t.Errorf("%s: got %d, want %d", script, got, want)
		}
	}
	two := append(session(1, "begin|"+w), session(2, "begin|"+w+"|commit")...)
	if got := savedRows(two)[ins]; got != 1 {
		t.Errorf("two connections: got %d", got)
	}
}

func outcome(passed bool, output, script string) Outcome {
	o := Outcome{Passed: passed, Took: time.Second, Output: &Output{}}
	o.Output.Write([]byte(output))
	o.Output.search()
	o.Rec.Calls = session(1, script)
	o.Rec.Applied = true
	return o
}

func TestJudge(t *testing.T) {
	const w, r, none = "insert into a values (1)", "select b from a", "delete from nobody"
	step := func(sql string, f pgproxy.Fault) Step {
		st := sqltext.Parse(sql)[0]
		return Step{pgproxy.Target{Shape: st.Shape, Nth: 1, Fault: f}, st.Shape, st.Kind}
	}
	late := outcome(false, "", w)
	late.TimedOut = true
	missed := outcome(true, "", w)
	missed.Rec.Applied = false
	for name, c := range map[string]struct {
		normal, output string // what a normal run does and prints
		r              Outcome
		step           Step
		want           Verdict
	}{
		"not there":                      {w, "", missed, step(w, pgproxy.Drop), NotReached},
		"too slow":                       {w, "", late, step(w, pgproxy.Hang), Stuck},
		"saved twice":                    {w, "", outcome(true, "", w+"|"+w), step(w, pgproxy.LostReply), DuplicateWrite},
		"saved twice and told":           {w, "", outcome(false, "", w+"|"+w), step(w, pgproxy.LostReply), DuplicateWrite},
		"same value twice":               {"update a set b = 1", "", outcome(true, "", "update a set b = 1|update a set b = 1"), step("update a set b = 1", pgproxy.LostReply), Recovered},
		"saved once":                     {w, "", outcome(true, "", w), step(w, pgproxy.LostReply), Recovered},
		"lost":                           {w, "", outcome(true, "", "x "+w), step(w, pgproxy.Drop), SilentLoss},
		"later step lost":                {w + "|insert into z values (1)", "", outcome(true, "", w), step(w, pgproxy.Error), SilentLoss},
		"tried again":                    {w, "", outcome(true, "", "!"+w+"|"+w), step(w, pgproxy.Error), Recovered},
		"read tried again":               {r, "", outcome(true, "", "!"+r+"|"+r), step(r, pgproxy.Error), Recovered},
		"read ignored":                   {r, "", outcome(true, "", "!"+r), step(r, pgproxy.Error), IgnoredError},
		"an error is expected here":      {"!" + w, "", outcome(true, "", "!"+w), step(w, pgproxy.Error), Handled},
		"an error is expected later":     {r + "|!" + w, "", outcome(true, "", "!"+r), step(r, pgproxy.Error), Handled},
		"nothing to change":              {none, "", outcome(true, "", "!"+none), step(none, pgproxy.Error), Handled},
		"ignored before an error":        {r + "|!" + w, "", outcome(true, "", "!"+r+"|!"+w), step(r, pgproxy.Error), IgnoredError},
		"tells":                          {r, "", outcome(false, "find a: canceling statement", "!"+r), step(r, pgproxy.Error), Handled},
		"tells something else":           {r, "", outcome(false, "name already taken", "!"+r), step(r, pgproxy.Error), HiddenError},
		"tells a later error":            {r, "", outcome(false, "ERROR 25P02", "!"+r), step(r, pgproxy.Error), Handled},
		"web app says 500":               {r, "", outcome(false, "expected 200, got 500", "!"+r), step(r, pgproxy.Error), Handled},
		"500 is only a price":            {r, "price 500", outcome(false, "price 500: name already taken", "!"+r), step(r, pgproxy.Error), HiddenError},
		"a closed line may say anything": {r, "", outcome(false, "oh no", "x "+r), step(r, pgproxy.Drop), Handled},
		"go panic":                       {r, "", outcome(false, "ok\npanic: nil map\n", "!"+r), step(r, pgproxy.Error), Crash},
		"node crash":                     {r, "", outcome(false, "x\nError: Unhandled 'error' event\n", "x "+r), step(r, pgproxy.Drop), Crash},
		"crash that the runner caught":   {r, "", outcome(false, "not ok 1\n# Error: This activity created the error \"x\", but instead triggered an uncaughtException event.\n", "x "+r), step(r, pgproxy.Drop), Crash},
		"always says panic":              {r, "panic: as usual", outcome(false, "panic: as usual\ncanceling statement", "!"+r), step(r, pgproxy.Error), Handled},
	} {
		n := newNormal(outcome(true, c.output, c.normal), outcome(true, c.output, c.normal))
		if got, why := judge(n, c.r, c.step); got != c.want || why == "" {
			t.Errorf("%s: got %s (%s), want %s", name, got, why, c.want)
		}
	}
}

// Rows that differ between two normal runs prove nothing.
func TestUnsteadyRows(t *testing.T) {
	const w = "insert into a values (1)"
	n := newNormal(outcome(true, "", w), outcome(true, "", w+"|"+w))
	if v, _ := judge(n, outcome(true, "", "x "+w), Step{pgproxy.Target{Shape: ins, Nth: 1, Fault: pgproxy.Drop}, ins, sqltext.Write}); v == SilentLoss {
		t.Errorf("got %s", v)
	}
}

func TestSigns(t *testing.T) {
	for text, want := range map[string]signs{
		"ERROR: canceling statement due to statement timeout (failsweep) (SQLSTATE 57014)": signCause,
		"code: '57014'": signCause,
		"D:/failsweep-trial/shop_test.go:147: user already exists": 0,
		"order 157014 is missing":                                  0,
		"ERROR 25P02":                                              signAborted,
		"expected 200, got 500":                                    signServer,
		"500 Internal Server Error":                                signServer,
		"{\"status\":503}":                                         signServer,
		"status:502":                                               signServer,
		"[500]":                                                    signServer,
		"shop.go:501: name taken":                                  0,
		"--- FAIL: TestShop (0.500s)":                              0,
		"took 500ms, 1,500 rows, id 5001":                          0,
		"panic: runtime error: nil map":                            signCrash,
		"the text says panic: do not worry":                        0,
	} {
		o := &Output{}
		o.Write([]byte("first line\n" + text + "\n"))
		o.search()
		if o.signs != want {
			t.Errorf("%q: got %04b, want %04b", text, o.signs, want)
		}
	}
}

func TestOutputIsBounded(t *testing.T) {
	o := &Output{}
	o.Write([]byte("canceling statement due to"))
	for range 40 {
		o.Write([]byte(strings.Repeat("नाव ", 20000)))
	}
	o.search()
	if len(o.buf) > maxOutput || o.signs != signCause {
		t.Errorf("%d bytes, signs %b", len(o.buf), o.signs)
	}
	if got := o.Tail(100); len(got) > 103 || !strings.HasPrefix(got, "...") {
		t.Errorf("got %q", got)
	}
}

func TestPlan(t *testing.T) {
	calls := session(1, "select b from a|begin|insert into a values (1)|commit|update z set b = 2|create table q (b int)|insert into schema_migrations values (1)|begin|select 1|commit")
	calls[2].InTx, calls[3].InTx = true, true
	brief := func(steps []Step) []string {
		out := []string{}
		for _, s := range steps {
			out = append(out, string(s.Fault)+" "+s.Site)
		}
		return out
	}
	p := &Planner{Hangs: 1}
	steps, unsteady := p.Plan(calls, calls)
	want := []string{
		"lost-reply commit after insert into a values (?)", "lost-reply update z set b = ?",
		"error insert into a values (?)", "drop insert into a values (?)", "drop commit after insert into a values (?)",
		"error update z set b = ?", "drop update z set b = ?",
		"error select b from a", "drop select b from a",
		"hang insert into a values (?)",
	}
	if got := brief(steps); !reflect.DeepEqual(got, want) || unsteady != 0 {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if again, _ := p.Plan(calls, calls); len(again) != 0 {
		t.Errorf("tried twice: %q", brief(again))
	}
	p = &Planner{Faults: []pgproxy.Fault{pgproxy.Error}, Ignore: []*regexp.Regexp{regexp.MustCompile("^update")}}
	if got := brief(first(p.Plan(calls, calls))); !reflect.DeepEqual(got, []string{"error insert into a values (?)", "error select b from a"}) {
		t.Errorf("got %q", got)
	}
	p = &Planner{Only: "SELECT b"}
	if got := brief(first(p.Plan(calls, calls))); len(got) != 2 {
		t.Errorf("got %q", got)
	}
	if _, unsteady := (&Planner{}).Plan(calls[:1], calls); unsteady != 3 {
		t.Errorf("got %d unsteady calls", unsteady)
	}
}

func first(s []Step, _ int) []Step { return s }

func TestReplayKeepsSQLState(t *testing.T) {
	calls := session(1, "select b from a")
	p := Planner{Faults: []pgproxy.Fault{pgproxy.Error}, SQLState: "40001"}
	steps, _ := p.Plan(calls, calls)
	if len(steps) != 1 {
		t.Fatalf("unexpected steps: %v", steps)
	}
	data, err := json.Marshal(Finding{Step: steps[0]})
	if err != nil {
		t.Fatal(err)
	}
	var saved Finding
	if err := json.Unmarshal(data, &saved); err != nil || saved.Step.SQLState != "40001" {
		t.Fatalf("replay lost SQLSTATE: %s (%v)", data, err)
	}
	for _, tc := range []struct {
		code, text string
		want       Verdict
	}{
		{"40001", "SQLSTATE 40001", Handled}, {"40P01", "deadlock detected", Handled},
		{"40001", "order 140001", HiddenError}, {"40P01", "SQLSTATE 40001", HiddenError},
	} {
		saved.Step.SQLState = tc.code
		if got, _ := judge(normal{}, outcome(false, tc.text, "select b from a"), saved.Step); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestRetryableErrorInNormalOutput(t *testing.T) {
	const sql = "select b from a"
	for _, code := range []string{"40001", "40P01"} {
		target := Step{Target: pgproxy.Target{Shape: sql, Nth: 1, Fault: pgproxy.Error}, Site: sql, Kind: sqltext.Read}
		target.SQLState = code
		baseline := outcome(true, "SQLSTATE "+code, sql)
		if got, _ := judge(newNormal(baseline, baseline), outcome(false, "SQLSTATE "+code, sql), target); got != HiddenError {
			t.Errorf("%s: got %v, want HiddenError", code, got)
		}
	}
}
