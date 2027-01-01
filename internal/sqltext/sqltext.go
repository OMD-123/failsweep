// Package sqltext reads just enough SQL to tell statements apart. It is not a
// parser: it cuts a message into statements, removes the values, and says
// whether each one reads, writes or controls a transaction.
package sqltext

import (
	"regexp"
	"strings"
)

// Kind says what a statement is for.
type Kind string

const (
	Other      Kind = "other"
	Read       Kind = "read"
	Write      Kind = "write"
	Begin      Kind = "begin"
	Commit     Kind = "commit"
	Rollback   Kind = "rollback"
	Savepoint  Kind = "savepoint"
	RollbackTo Kind = "rollback-to"
	Release    Kind = "release"
)

// Statement is one SQL statement without its values.
type Statement struct {
	Shape string // the same for every run of the same statement
	Kind  Kind
	Name  string // the savepoint name, if there is one
}

// Parse cuts one message into statements.
func Parse(sql string) []Statement {
	var out []Statement
	for _, words := range split(sql) {
		shape := render(words)
		if shape == "" {
			continue
		}
		st := Statement{Shape: shape, Kind: kindOf(shape)}
		switch st.Kind {
		case Savepoint, RollbackTo, Release:
			// The shape hides changing names, so take the name from the original.
			st.Name = words[len(words)-1].raw
		}
		out = append(out, st)
	}
	return out
}

type class int

const (
	space class = iota // white space or a comment
	value              // a string, a number or a parameter
	name               // a quoted name
	word               // a keyword or a plain name
	mark               // any other character
)

type token struct {
	class class
	raw   string
}

// split cuts SQL into tokens, grouped by statement.
func split(sql string) [][]token {
	var all [][]token
	var cur []token
	add := func(c class, raw string) {
		if c == space && (len(cur) == 0 || cur[len(cur)-1].class == space) {
			return
		}
		cur = append(cur, token{c, raw})
	}
	end := func() {
		if n := len(cur); n > 0 && cur[n-1].class == space {
			cur = cur[:n-1]
		}
		if len(cur) > 0 {
			all = append(all, cur)
		}
		cur = nil
	}
	for i := 0; i < len(sql); {
		rest := sql[i:]
		c := sql[i]
		n := 1
		switch {
		case c == ';':
			end()
		case isSpace(c):
			for n < len(rest) && isSpace(rest[n]) {
				n++
			}
			add(space, " ")
		case strings.HasPrefix(rest, "--"):
			if n = strings.IndexByte(rest, '\n'); n < 0 {
				n = len(rest)
			}
			add(space, " ")
		case strings.HasPrefix(rest, "/*"):
			n = commentEnd(rest)
			add(space, " ")
		case c == '\'':
			n = quoteEnd(rest, '\'', false)
			add(value, "?")
		case c == '"':
			n = quoteEnd(rest, '"', false)
			add(name, rest[:n])
		case c == '$':
			if n = digits(rest[1:]) + 1; n > 1 {
				add(value, "?")
			} else if n = dollarEnd(rest); n > 0 {
				add(value, "?")
			} else {
				n = 1
				add(mark, "$")
			}
		case isDigit(c) || c == '.' && len(rest) > 1 && isDigit(rest[1]):
			for n < len(rest) && (isWord(rest[n]) || rest[n] == '.' ||
				(rest[n] == '+' || rest[n] == '-') && (rest[n-1] == 'e' || rest[n-1] == 'E') && isDigit(c)) {
				n++
			}
			add(value, "?")
		case isWord(c):
			for n < len(rest) && (isWord(rest[n]) || rest[n] == '$') {
				n++
			}
			// A letter may stand in front of a string, as in E'it\'s'.
			if n == 1 && len(rest) > 1 && rest[1] == '\'' && strings.IndexByte("eEbBxXnN", c) >= 0 {
				n = 1 + quoteEnd(rest[1:], '\'', c == 'e' || c == 'E')
				add(value, "?")
				break
			}
			add(word, strings.ToLower(rest[:n]))
		default:
			add(mark, rest[:1])
		}
		i += n
	}
	end()
	return all
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }
func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isWord(c byte) bool {
	return c == '_' || isDigit(c) || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

func digits(s string) int {
	n := 0
	for n < len(s) && isDigit(s[n]) {
		n++
	}
	return n
}

// quoteEnd returns the length of the quoted text at the start of s.
func quoteEnd(s string, q byte, backslash bool) int {
	for i := 1; i < len(s); i++ {
		switch {
		case backslash && s[i] == '\\':
			i++
		case s[i] == q:
			if i+1 < len(s) && s[i+1] == q {
				i++
				continue
			}
			return i + 1
		}
	}
	return len(s)
}

// commentEnd returns the length of the comment at the start of s. They nest.
func commentEnd(s string) int {
	depth := 0
	for i := 0; i+1 < len(s); i++ {
		switch s[i : i+2] {
		case "/*":
			depth++
			i++
		case "*/":
			depth--
			i++
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

// dollarEnd returns the length of a $tag$...$tag$ string at the start of s, or 0.
func dollarEnd(s string) int {
	n := 1
	for n < len(s) && isWord(s[n]) {
		n++
	}
	if n >= len(s) || s[n] != '$' {
		return 0
	}
	tag := s[:n+1]
	if end := strings.Index(s[n+1:], tag); end >= 0 {
		return n + 1 + end + len(tag)
	}
	return len(s)
}

var reList = regexp.MustCompile(`\(\s*\?(\s*,\s*\?)+\s*\)`)

func render(words []token) string {
	var b strings.Builder
	for i, t := range words {
		switch t.class {
		case name, word:
			b.WriteString(steady(t.raw))
		case mark:
			// "-5" is a value as a whole, but "a -5" is a sum.
			if t.raw == "-" && i+1 < len(words) && words[i+1].class == value && signAt(words[:i]) {
				continue
			}
			b.WriteString(t.raw)
		default:
			b.WriteString(t.raw)
		}
	}
	return sameRows(reList.ReplaceAllString(b.String(), "(?)"))
}

// signAt is true when a minus after these words can only be a sign.
func signAt(before []token) bool {
	for i := len(before) - 1; i >= 0; i-- {
		if before[i].class != space {
			return before[i].class == mark && strings.Contains("(,=<>", before[i].raw)
		}
	}
	return false
}

// steady replaces the parts of a name that look like a time or a random id,
// so that "test_1766912345" and "test_1766912399" are the same name.
func steady(s string) string {
	var b strings.Builder
	start := 0
	flush := func(end int) {
		part := s[start:end]
		if n := digits(part); n == len(part) && n >= 4 || len(part) >= 8 && isRandomHex(part) {
			part = "#"
		} else {
			cut := len(part)
			for cut > 0 && isDigit(part[cut-1]) {
				cut--
			}
			if len(part)-cut >= 6 {
				part = part[:cut] + "#"
			}
		}
		b.WriteString(part)
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !isWord(c) || c == '_' {
			flush(i)
			b.WriteByte(c)
			start = i + 1
		}
	}
	flush(len(s))
	return b.String()
}

func isRandomHex(s string) bool {
	number := false
	for i := 0; i < len(s); i++ {
		c := s[i] | 0x20
		if isDigit(s[i]) {
			number = true
		} else if c < 'a' || c > 'f' {
			return false
		}
	}
	return number
}

// sameRows turns "values (a), (a), (a)" into "values (a)", so that saving two
// rows at once has the same shape as saving three.
func sameRows(s string) string {
	at := -1
	for from := 0; from < len(s); {
		found := strings.Index(s[from:], "values")
		quoted := strings.IndexByte(s[from:], '"')
		if quoted >= 0 && (found < 0 || quoted < found) {
			from += quoted + quoteEnd(s[from+quoted:], '"', false)
			continue
		}
		if found < 0 {
			return s
		}
		found += from
		end := found + len("values")
		if (found == 0 || !isWord(s[found-1])) && end < len(s) {
			switch s[end] {
			case '(':
				at = end
			case ' ':
				if end+1 < len(s) && s[end+1] == '(' {
					at = end + 1
				}
			}
			if at >= 0 {
				break
			}
		}
		from = end
	}
	if at < 0 {
		return s
	}
	first := group(s[at:])
	if first == 0 {
		return s
	}
	end := at + first
	for {
		next := end
		for next < len(s) && s[next] == ' ' {
			next++
		}
		if next >= len(s) || s[next] != ',' {
			break
		}
		next++
		for next < len(s) && s[next] == ' ' {
			next++
		}
		n := group(s[next:])
		if n == 0 || s[next:next+n] != s[at:at+first] {
			return s
		}
		end = next + n
	}
	return s[:at+first] + s[end:]
}

// group returns the length of the "(...)" at the start of s, or 0.
func group(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
		if depth == 0 {
			return 0
		}
	}
	return 0
}

var (
	// Inside WITH, a change starts after a bracket: "with x as (insert ...". The
	// words "for update" and "do update" never do.
	reWithWrite = regexp.MustCompile(`[()] ?(insert into|update|delete from|merge into) `)
	reSystem    = regexp.MustCompile(`pg_|information_schema|\bversion\(\)|current_database|current_schema|set_config|to_regclass`)
	reSelfMath  = regexp.MustCompile(`"?(\w+)"? ?= ?(?:coalesce\( ?)?(?:"?\w+"? ?\. ?)*"?(\w+)"?(?: ?, ?\? ?\))? ?[-+*|]`)
)

func kindOf(shape string) Kind {
	first, rest, _ := strings.Cut(shape, " ")
	switch first {
	case "begin":
		return Begin
	case "start":
		if strings.HasPrefix(rest, "transaction") {
			return Begin
		}
	case "commit", "end":
		if !strings.HasPrefix(rest, "prepared") {
			return Commit
		}
	case "abort":
		return Rollback
	case "rollback":
		if strings.HasPrefix(rest, "prepared") {
			return Other
		}
		if strings.HasPrefix(rest, "to ") || strings.Contains(rest, " to ") {
			return RollbackTo
		}
		return Rollback
	case "savepoint":
		return Savepoint
	case "release":
		return Release
	case "insert", "update", "delete", "merge", "call":
		return Write
	case "copy":
		if strings.Contains(rest, " from ") && !strings.HasPrefix(rest, "(") {
			return Write
		}
	case "with":
		if reWithWrite.MatchString(shape) {
			return Write
		}
		return readKind(shape)
	case "fetch":
		return Read
	case "select":
		return readKind(shape)
	}
	return Other
}

// readKind leaves out questions about the database itself and "are you there"
// calls such as "select 1".
func readKind(shape string) Kind {
	if reSystem.MatchString(shape) || !strings.Contains(shape, " from ") && !strings.Contains(shape, "(") {
		return Other
	}
	return Read
}

// AddsUp is true when running the statement twice leaves more behind than
// running it once.
func AddsUp(shape string) bool {
	switch {
	case strings.HasPrefix(shape, "merge"), strings.HasPrefix(shape, "delete"), strings.HasPrefix(shape, "call"):
		return false
	case strings.HasPrefix(shape, "copy"):
		return true
	case strings.Contains(shape, "insert into "):
		// "on conflict do update" changes the row that is already there.
		_, after, upsert := strings.Cut(shape, " do update ")
		return !upsert || selfMath(after)
	}
	return selfMath(shape)
}

// selfMath finds "n = n + ?".
func selfMath(s string) bool {
	for _, m := range reSelfMath.FindAllStringSubmatch(s, -1) {
		if m[1] == m[2] {
			return true
		}
	}
	return false
}
