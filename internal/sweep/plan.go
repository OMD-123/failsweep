package sweep

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"sort"
	"strings"

	"github.com/OMD-123/failsweep/internal/pgproxy"
	"github.com/OMD-123/failsweep/internal/sqltext"
)

// AllFaults lists every failure, in the order in which they are explained.
var AllFaults = []pgproxy.Fault{pgproxy.Drop, pgproxy.LostReply, pgproxy.Error, pgproxy.Hang}

// Step is one failure to try.
type Step struct {
	pgproxy.Target
	Site string       `json:"site"` // the statement, or "commit after <the last write>"
	Kind sqltext.Kind `json:"kind"`
}

// Planner chooses the failures that are worth trying.
type Planner struct {
	SQLState string
	Faults   []pgproxy.Fault
	Ignore   []*regexp.Regexp // statements to leave alone
	Only     string           // when set, only statements that contain this text
	Hangs    int              // how many calls are left without an answer; each one is slow

	tried map[string]bool
}

// Tables where tools remember which upgrades they have run.
var reUpgrades = regexp.MustCompile(`migrations?\b|goose_db_version|flyway_schema_history|alembic_version|ar_internal_metadata|typeorm_metadata`)

// Plan compares two normal runs and returns the failures to try. The same
// statement is tried once, even if many tests run it. It also returns how many
// calls were left out because they differ from run to run.
func (p *Planner) Plan(a, b []pgproxy.Call) (steps []Step, unsteady int) {
	if p.tried == nil {
		p.tried = map[string]bool{}
	}
	inA, inB := map[string]int{}, map[string]int{}
	for _, c := range a {
		inA[c.Shape]++
	}
	for _, c := range b {
		inB[c.Shape]++
	}
	lastWrite := map[int]string{}
	hang := p.Hangs > 0 && p.wants(pgproxy.Hang)
	for _, c := range b {
		site := c.Shape
		var faults []pgproxy.Fault
		switch c.Kind {
		case sqltext.Begin, sqltext.Rollback:
			delete(lastWrite, c.Conn)
			continue
		case sqltext.Commit:
			w := lastWrite[c.Conn]
			delete(lastWrite, c.Conn)
			if w == "" {
				continue // nothing to lose
			}
			site = "commit after " + w
			faults = []pgproxy.Fault{pgproxy.LostReply, pgproxy.Drop}
		case sqltext.Write:
			if c.InTx {
				lastWrite[c.Conn] = c.Shape
				faults = []pgproxy.Fault{pgproxy.Error, pgproxy.Drop}
			} else {
				faults = []pgproxy.Fault{pgproxy.LostReply, pgproxy.Error, pgproxy.Drop}
			}
			if hang {
				faults = append(faults, pgproxy.Hang)
			}
		case sqltext.Read:
			faults = []pgproxy.Fault{pgproxy.Error, pgproxy.Drop}
		default:
			continue
		}
		if p.skip(site) {
			continue
		}
		if inA[c.Shape] != inB[c.Shape] {
			unsteady++
			continue
		}
		for _, f := range faults {
			key := string(f) + " " + site
			if !p.wants(f) || p.tried[key] {
				continue
			}
			if f == pgproxy.Hang {
				hang = false
				p.Hangs--
			}
			p.tried[key] = true
			target := pgproxy.Target{Shape: c.Shape, Nth: c.Nth, Fault: f}
			if f == pgproxy.Error && p.SQLState != pgproxy.ErrorCode {
				target.SQLState = p.SQLState
			}
			steps = append(steps, Step{target, site, c.Kind})
		}
	}
	// The most useful ones first, in case time runs out.
	sort.SliceStable(steps, func(i, j int) bool { return rank(steps[i]) < rank(steps[j]) })
	return steps, unsteady
}

func rank(s Step) int {
	switch {
	case s.Fault == pgproxy.LostReply:
		return 0
	case s.Fault == pgproxy.Hang:
		return 4
	case s.Kind != sqltext.Read:
		return 1
	case s.Fault == pgproxy.Error:
		return 2
	}
	return 3
}

func (p *Planner) wants(f pgproxy.Fault) bool {
	for _, x := range p.Faults {
		if x == f {
			return true
		}
	}
	return len(p.Faults) == 0
}

func (p *Planner) skip(site string) bool {
	if reUpgrades.MatchString(site) {
		return true
	}
	for _, r := range p.Ignore {
		if r.MatchString(site) {
			return true
		}
	}
	return !strings.Contains(site, strings.ToLower(p.Only)) && !strings.Contains(site, p.Only)
}

// ID names a finding. It stays the same from run to run, and it is the same
// for every kind of failure that leads to the same problem.
func ID(v Verdict, site string) string {
	h := sha256.Sum256([]byte(string(v) + "\n" + site))
	return hex.EncodeToString(h[:4])
}
