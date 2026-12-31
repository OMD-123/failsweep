// Package settings finds out what to run and against which database.
package settings

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Database is the one that the tests use.
type Database struct {
	Host string // a name, an address, or a folder with a Unix socket
	Port string
	From string // where the address was found, for people to read

	url  string            // as it was given
	vars map[string]string // variables from a .env file that hold an address
}

// Network returns what net.Dial needs.
func (d Database) Network() (network, addr string) {
	if d.socket() {
		return "unix", d.Host + "/.s.PGSQL." + d.Port
	}
	return "tcp", net.JoinHostPort(d.Host, d.Port)
}

func (d Database) socket() bool { return strings.HasPrefix(d.Host, "/") }

func (d Database) String() string {
	_, addr := d.Network()
	return addr
}

// Local is true for a database on this computer.
func (d Database) Local() bool {
	ip := net.ParseIP(d.Host)
	return d.socket() || d.Host == "localhost" || ip != nil && ip.IsLoopback()
}

func (d Database) is(host, port string) bool {
	return port == d.Port && (host == d.Host || d.Local() && !d.socket() && Database{Host: host}.Local() && !strings.HasPrefix(host, "/"))
}

var (
	reURL     = regexp.MustCompile(`^((?:jdbc:)?postgres(?:ql)?(?:\+\w+)?://)([^/?#]*)(.*)$`)
	reSSLMode = regexp.MustCompile(`([?&](?:sslmode|channel_binding))=[^&#]*`)
	reSSL     = regexp.MustCompile(`([?&]ssl)=(\w*)`)
	reHostArg = regexp.MustCompile(`([?&])host=([^&#]*)&?`)
	reDSNHost = regexp.MustCompile(`(?i)(^|[;\s])(host)=([^;\s]+)`)
	reDSNPort = regexp.MustCompile(`(?i)(^|[;\s])(port)=(\d+)`)
	reDSNSSL  = regexp.MustCompile(`(?i)(^|[;\s])(ssl ?mode)=([^;\s]+)`)
	reEnvVar  = regexp.MustCompile(`\$\{[A-Za-z_]\w*\}`)
)

// parse reads the host and the port from a URL such as
// postgres://user:secret@localhost:5432/shop or from text such as
// "host=localhost port=5432 dbname=shop".
func parse(value string) (host, port string, ok bool) {
	if m := reURL.FindStringSubmatch(value); m != nil {
		at := m[2][strings.LastIndexByte(m[2], '@')+1:]
		if strings.Contains(at, ",") {
			return "", "", false // several servers
		}
		host, port = at, ""
		if i := strings.LastIndexByte(at, ':'); i >= 0 && !strings.HasSuffix(at, "]") {
			host, port = at[:i], at[i+1:]
		}
		host = strings.Trim(host, "[]")
		if a := reHostArg.FindStringSubmatch(m[3]); a != nil && host == "" {
			host = strings.ReplaceAll(a[2], "%2F", "/")
		}
	} else if m := reDSNHost.FindStringSubmatch(value); m != nil && !strings.Contains(value, "://") {
		host = strings.Trim(m[3], `'"`)
		if p := reDSNPort.FindStringSubmatch(value); p != nil {
			port = p[3]
		}
	} else {
		return "", "", false
	}
	if host == "" {
		host = "localhost"
	}
	if port == "" {
		port = "5432"
	}
	return host, port, true
}

// redirect points an address at the proxy. The proxy speaks without
// encryption, so the address must not insist on it.
func redirect(value, proxy string) string {
	host, port, _ := net.SplitHostPort(proxy)
	if m := reURL.FindStringSubmatch(value); m != nil {
		user := m[2][:strings.LastIndexByte(m[2], '@')+1]
		rest := reSSLMode.ReplaceAllString(m[3], "$1=disable")
		rest = reSSL.ReplaceAllStringFunc(rest, func(s string) string {
			name, v, _ := strings.Cut(s, "=")
			if v == "true" || v == "1" {
				return name + "=false"
			}
			return name + "=disable"
		})
		rest = strings.TrimRight(reHostArg.ReplaceAllString(rest, "$1"), "?&")
		return m[1] + user + proxy + rest
	}
	value = reDSNSSL.ReplaceAllString(value, "${1}${2}=disable")
	value = reDSNHost.ReplaceAllString(value, "${1}${2}="+host)
	if reDSNPort.MatchString(value) {
		return reDSNPort.ReplaceAllString(value, "${1}${2}="+port)
	}
	sep := " "
	if strings.Contains(value, ";") {
		sep = ";"
	}
	return strings.TrimRight(value, "; ") + sep + "port=" + port
}

// ErrAddress means that the given text is no Postgres address.
var ErrAddress = errors.New(`not a Postgres address; it should look like postgres://user:password@localhost:5432/name`)

// envFiles are read when the environment has no address. The first one that
// has an address wins.
var envFiles = []string{".env.test.local", ".env.test", ".env.testing", ".env.local", ".env"}

// FindDatabase looks for the address in this order: the given text, the
// environment, .env files, and last the usual address of a local Postgres.
func FindDatabase(given, dir string, env []string) (Database, error) {
	if name, ok := strings.CutPrefix(given, "$"); ok {
		value := lookup(env, name)
		if value == "" {
			return Database{}, fmt.Errorf("the variable %s, which should hold the database address, is not set", name)
		}
		host, port, ok := parse(value)
		if !ok {
			return Database{}, fmt.Errorf("the variable %s is %w", name, ErrAddress)
		}
		return Database{Host: host, Port: port, From: name, url: value}, nil
	}
	if given != "" {
		host, port, ok := parse(given)
		if !ok {
			return Database{}, fmt.Errorf("the database address is %w", ErrAddress)
		}
		return Database{Host: host, Port: port, From: "given", url: given}, nil
	}
	if d, ok := pick(env); ok {
		return d, nil
	}
	if port := lookup(env, "PGPORT"); port != "" || lookup(env, "PGHOST") != "" {
		d := Database{Host: lookup(env, "PGHOST"), Port: port, From: "PGHOST and PGPORT"}
		if d.Host == "" {
			d.Host = "localhost"
		}
		if d.Port == "" {
			d.Port = "5432"
		}
		return d, nil
	}
	for _, name := range envFiles {
		vars := readEnvFile(filepath.Join(dir, name), env)
		d, ok := pick(vars)
		if !ok {
			d, ok = pickPair(vars, env)
		}
		if ok {
			d.From += " in " + name
			d.vars = map[string]string{}
			for _, kv := range vars {
				k, v, _ := strings.Cut(kv, "=")
				if lookup(env, k) == "" {
					d.vars[k] = v
				}
			}
			return d, nil
		}
	}
	return Database{Host: "localhost", Port: "5432", From: "the usual address"}, nil
}

// pick chooses between several variables: one for tests first, then DATABASE_URL.
func pick(env []string) (Database, bool) {
	type found struct {
		rank int
		name string
		db   Database
	}
	last := map[string]string{} // the last value of a variable counts
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		last[name] = value
	}
	var all []found
	for name, value := range last {
		host, port, ok := parse(value)
		if !ok || !reURL.MatchString(value) {
			continue
		}
		rank := 2
		if strings.Contains(strings.ToUpper(name), "TEST") {
			rank = 0
		} else if name == "DATABASE_URL" {
			rank = 1
		}
		all = append(all, found{rank, name, Database{Host: host, Port: port, From: name}})
	}
	if len(all) == 0 {
		return Database{}, false
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].rank != all[j].rank {
			return all[i].rank < all[j].rank
		}
		return all[i].name < all[j].name
	})
	return all[0].db, true
}

func pickPair(vars, env []string) (Database, bool) {
	value := func(name string) string {
		if v, ok := lookupOK(env, name); ok {
			return v
		}
		return lookup(vars, name)
	}
	for _, kv := range vars {
		hostKey, _, _ := strings.Cut(kv, "=")
		prefix, ok := strings.CutSuffix(hostKey, "HOST")
		if !ok {
			continue
		}
		if prefix == "DB_" {
			driver := strings.ToLower(value("DB_CONNECTION"))
			if driver != "pgsql" && driver != "postgres" && driver != "postgresql" {
				continue
			}
		} else if !strings.HasPrefix(prefix, "POSTGRES_") && !strings.HasPrefix(prefix, "PG") {
			continue
		}
		portKey := prefix + "PORT"
		// The file must declare both keys, even when the environment overrides them.
		if _, ok := lookupOK(vars, portKey); !ok {
			continue
		}
		host, port := value(hostKey), value(portKey)
		if host != "" && port != "" {
			return Database{Host: host, Port: port, From: hostKey + " and " + portKey}, true
		}
	}
	return Database{}, false
}

func lookup(env []string, name string) string {
	value, _ := lookupOK(env, name)
	return value
}

func lookupOK(env []string, name string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		if k, v, ok := strings.Cut(env[i], "="); k == name {
			return v, ok
		}
	}
	return "", false
}

func readEnvFile(path string, env []string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	values := map[string]string{}
	expand := func(ref string) string {
		name := ref[2 : len(ref)-1]
		if v, ok := lookupOK(env, name); ok {
			return v
		}
		if v, ok := values[name]; ok {
			return v
		}
		return ref
	}
	var out []string
	for sc := bufio.NewScanner(f); sc.Scan(); {
		line := strings.TrimPrefix(strings.TrimSpace(sc.Text()), "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		singleQuoted := false
		if len(v) > 1 && (v[0] == '"' || v[0] == '\'') {
			if end := strings.IndexByte(v[1:], v[0]); end >= 0 {
				singleQuoted = v[0] == '\''
				v = v[1 : end+1]
			}
		} else if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		if !singleQuoted {
			v = reEnvVar.ReplaceAllStringFunc(v, expand)
		}
		values[k] = v
		out = append(out, k+"="+v)
	}
	return out
}

// Redirect returns the environment for the tests, in which every address of
// the database points at the proxy. It also names the variables it changed.
func (d Database) Redirect(env []string, proxy string, extra map[string]string) (out, changed []string) {
	out = append(out, env...)
	set := func(name, value string) {
		out = append(out, name+"="+value)
		changed = append(changed, name)
	}
	host, port, _ := net.SplitHostPort(proxy)
	last := map[string]string{}
	for k, v := range d.vars {
		last[k] = v
	}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		last[k] = v
	}
	names := make([]string, 0, len(last))
	for k := range last {
		names = append(names, k)
	}
	sort.Strings(names)
	hasURL := false
	for _, k := range names {
		v := last[k]
		if h, p, ok := parse(v); ok && d.is(h, p) {
			set(k, redirect(v, proxy))
			hasURL = hasURL || k == "DATABASE_URL"
			continue
		}
		// Pairs such as DB_HOST and DB_PORT.
		if prefix, ok := strings.CutSuffix(k, "PORT"); ok && v == d.Port && prefix != "PG" {
			if h, ok := last[prefix+"HOST"]; ok && d.is(h, v) {
				set(prefix+"HOST", host)
				set(k, port)
			}
		}
	}
	if d.url != "" && !hasURL {
		set("DATABASE_URL", redirect(d.url, proxy))
	}
	set("PGHOST", host)
	set("PGPORT", port)
	if last["PGSSLMODE"] != "" {
		set("PGSSLMODE", "disable")
	}
	// Go remembers the results of tests, and would not run them again.
	out = append(out, "GOFLAGS="+strings.TrimSpace(last["GOFLAGS"]+" -count=1"))

	url := d.url
	if url == "" {
		url = "postgres://" + proxy
	}
	fill := strings.NewReplacer("{url}", redirect(url, proxy), "{addr}", proxy, "{host}", host, "{port}", port)
	names = names[:0]
	for k := range extra {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		set(k, fill.Replace(extra[k]))
	}
	return out, changed
}
