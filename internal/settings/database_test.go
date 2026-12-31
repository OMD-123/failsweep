package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const proxy = "127.0.0.1:7000"

func TestAddresses(t *testing.T) {
	for in, want := range map[string][3]string{ // host, port, and the address through the proxy
		"postgres://me:p%40ss@localhost:5433/shop?sslmode=require&x=1": {"localhost", "5433", "postgres://me:p%40ss@127.0.0.1:7000/shop?sslmode=disable&x=1"},
		"postgresql://localhost/shop":                                  {"localhost", "5432", "postgresql://127.0.0.1:7000/shop"},
		"postgresql+asyncpg://me@[::1]:5/shop?ssl=require":             {"::1", "5", "postgresql+asyncpg://me@127.0.0.1:7000/shop?ssl=disable"},
		"jdbc:postgresql://localhost:5432/shop?user=me&ssl=true":       {"localhost", "5432", "jdbc:postgresql://127.0.0.1:7000/shop?user=me&ssl=false"},
		"postgres:///shop?host=/var/run/postgresql&a=b":                {"/var/run/postgresql", "5432", "postgres://127.0.0.1:7000/shop?a=b"},
		"postgres://me:a@b@db:1/x":                                     {"db", "1", "postgres://me:a@b@127.0.0.1:7000/x"},
		"host=localhost user=me port=5433 sslmode=require":             {"localhost", "5433", "host=127.0.0.1 user=me port=7000 sslmode=disable"},
		"Host=localhost;Database=shop;SSL Mode=Require":                {"localhost", "5432", "Host=127.0.0.1;Database=shop;SSL Mode=disable;port=7000"},
	} {
		host, port, ok := parse(in)
		if !ok || host != want[0] || port != want[1] {
			t.Errorf("%s: got %q %q %v", in, host, port, ok)
		}
		if got := redirect(in, proxy); got != want[2] {
			t.Errorf("%s\n got %s\nwant %s", in, got, want[2])
		}
	}
	for _, in := range []string{"", "mysql://localhost/shop", "http://host=1", "postgres", "postgres://a:1,b:2/x", "user=me"} {
		if host, _, ok := parse(in); ok {
			t.Errorf("%q: got %q", in, host)
		}
	}
}

func TestFindDatabase(t *testing.T) {
	dir := t.TempDir()
	find := func(given string, env ...string) string {
		d, err := FindDatabase(given, dir, env)
		if err != nil {
			return err.Error()
		}
		return d.String() + " " + d.From
	}
	for _, c := range [][3]string{
		{"postgres://localhost:1/a", "DATABASE_URL=postgres://localhost:2/a", "localhost:1 given"},
		{"$MY_DB", "MY_DB=postgres://localhost:3/a", "localhost:3 MY_DB"},
		{"$MY_DB", "OTHER=1", "the variable MY_DB, which should hold the database address, is not set"},
		{"", "DATABASE_URL=postgres://localhost:2/a", "localhost:2 DATABASE_URL"},
		{"", "PGPORT=99", "localhost:99 PGHOST and PGPORT"},
		{"", "X=1", "localhost:5432 the usual address"},
	} {
		if got := find(c[0], c[1]); got != c[2] {
			t.Errorf("%q: got %s", c, got)
		}
	}
	if got := find("", "A_URL=postgres://localhost:1/a", "DATABASE_URL=postgres://localhost:2/a", "TEST_DB=postgres://localhost:3/a"); got != "localhost:3 TEST_DB" {
		t.Errorf("got %s", got)
	}
	if got := find("mysql://secret-word@x"); strings.Contains(got, "secret-word") || !strings.Contains(got, "should look like") {
		t.Errorf("got %s", got)
	}
	file := "# note\nexport DATABASE_URL=\"postgres://me@localhost:44/a?x#y\" # why\nOTHER=5\n"
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := find("", "X=1"); got != "localhost:44 DATABASE_URL in .env" {
		t.Errorf("got %s", got)
	}
	d, _ := FindDatabase("", dir, nil)
	env, _ := d.Redirect(nil, proxy, nil)
	if got := lookup(env, "DATABASE_URL"); got != "postgres://me@127.0.0.1:7000/a?x#y" {
		t.Errorf("got %s", got)
	}

	file = `FAILSWEEP_PORT=5433
FAILSWEEP_ADDR=localhost:${FAILSWEEP_PORT}
FAILSWEEP_LOGIN=me:pa$FAILSWEEP_PORT$
DATABASE_URL="postgres://${FAILSWEEP_LOGIN}@${FAILSWEEP_ADDR}/${FAILSWEEP_NAME}"
FAILSWEEP_NAME=shop
LITERAL='${FAILSWEEP_PORT}'
`
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := find(""); got != "localhost:5433 DATABASE_URL in .env" {
		t.Errorf("got %s", got)
	}
	d, err := FindDatabase("", dir, []string{"FAILSWEEP_PORT=5434"})
	if err != nil {
		t.Fatal(err)
	}
	if got := d.String(); got != "localhost:5434" {
		t.Errorf("got %s", got)
	}
	if got := d.vars["LITERAL"]; got != "${FAILSWEEP_PORT}" {
		t.Errorf("single quotes: got %q", got)
	}
	env, _ = d.Redirect(nil, proxy, nil)
	if got := lookup(env, "DATABASE_URL"); got != "postgres://me:pa$FAILSWEEP_PORT$@127.0.0.1:7000/${FAILSWEEP_NAME}" {
		t.Errorf("got %s", got)
	}
	d, err = FindDatabase("", dir, []string{"FAILSWEEP_PORT="})
	if err != nil {
		t.Fatal(err)
	}
	if got := d.vars["FAILSWEEP_ADDR"]; got != "localhost:" {
		t.Errorf("empty FAILSWEEP_PORT: got %q, want %q", got, "localhost:")
	}

	const pair = "DB_HOST=127.0.0.1\nDB_PORT=5433\nDB_DATABASE=shop\n"
	for _, c := range []struct {
		file string
		env  []string
		want string
	}{
		{"DB_CONNECTION=pgsql\n" + pair, nil, "127.0.0.1:5433 DB_HOST and DB_PORT in .env"},
		{"DB_CONNECTION=mysql\n" + pair, nil, "localhost:5432 the usual address"},
		{pair, nil, "localhost:5432 the usual address"},
		{pair, []string{"DB_CONNECTION=pgsql"}, "127.0.0.1:5433 DB_HOST and DB_PORT in .env"},
		{"DB_PORT=5432\n" + pair, []string{"DB_CONNECTION=pgsql"}, "127.0.0.1:5433 DB_HOST and DB_PORT in .env"},
		{"DB_HOST=db\n", []string{"DB_CONNECTION=pgsql", "DB_PORT=5433"}, "localhost:5432 the usual address"},
		{"DB_CONNECTION=pgsql\n" + pair, []string{"DB_CONNECTION=mysql"}, "localhost:5432 the usual address"},
		{"DB_CONNECTION=pgsql\n" + pair, []string{"DB_CONNECTION="}, "localhost:5432 the usual address"},
		{
			"DB_CONNECTION=mysql\n" + pair,
			[]string{"DB_CONNECTION=mysql", "DB_CONNECTION=pgsql", "DB_HOST=db", "DB_PORT=5438"},
			"db:5438 DB_HOST and DB_PORT in .env",
		},
		{"DB_CONNECTION=pgsql\nREDIS_HOST=cache\nREDIS_PORT=6379\n", nil, "localhost:5432 the usual address"},
		{
			"DB_CONNECTION=pgsql\n" + pair + "DATABASE_URL=postgres://localhost:5434/shop\n",
			nil,
			"localhost:5434 DATABASE_URL in .env",
		},
		{
			pair + "DATABASE_URL=postgres://localhost:5434/shop\n",
			[]string{"DB_CONNECTION=pgsql"},
			"localhost:5434 DATABASE_URL in .env",
		},
		{"POSTGRES_HOST=db\nPOSTGRES_PORT=5435\n", nil, "db:5435 POSTGRES_HOST and POSTGRES_PORT in .env"},
		{"PGHOST=db\nPGPORT=5436\n", nil, "db:5436 PGHOST and PGPORT in .env"},
		{"PGHOST=db\nPOSTGRES_PORT=5437\n", nil, "localhost:5432 the usual address"},
	} {
		if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(c.file), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := find("", c.env...); got != c.want {
			t.Errorf("file %q, env %q: got %s, want %s", c.file, c.env, got, c.want)
		}
	}
}

func TestLocal(t *testing.T) {
	for host, want := range map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true, "/tmp": true, "db": false, "10.0.0.1": false, "db.example.com": false} {
		if got := (Database{Host: host}).Local(); got != want {
			t.Errorf("%s: got %v", host, got)
		}
	}
}

func TestRedirect(t *testing.T) {
	env := []string{"DATABASE_URL=postgres://old@localhost:1/x", "DATABASE_URL=postgres://127.0.0.1:5432/a", "SHADOW=postgres://localhost/b",
		"PROD=postgres://db.example.com/a", "DB_HOST=localhost", "DB_PORT=5432", "WEB_PORT=5432", "PGSSLMODE=require", "GOFLAGS=-mod=mod", "HOME=/me"}
	d, err := FindDatabase("", t.TempDir(), env)
	if err != nil {
		t.Fatal(err)
	}
	if d.String() != "127.0.0.1:5432" {
		t.Errorf("the last value of a variable must count, got %s", d)
	}
	got, changed := d.Redirect(env, proxy, map[string]string{"MY_ADDR": "{host}/{port}", "MY_URL": "{url}/shop"})
	for name, want := range map[string]string{
		"DATABASE_URL": "postgres://127.0.0.1:7000/a", "SHADOW": "postgres://127.0.0.1:7000/b", "PROD": "postgres://db.example.com/a",
		"DB_HOST": "127.0.0.1", "DB_PORT": "7000", "WEB_PORT": "5432", "PGHOST": "127.0.0.1", "PGPORT": "7000", "PGSSLMODE": "disable",
		"GOFLAGS": "-mod=mod -count=1", "HOME": "/me", "MY_ADDR": "127.0.0.1/7000", "MY_URL": "postgres://127.0.0.1:7000/shop",
	} {
		if v := lookup(got, name); v != want {
			t.Errorf("%s: got %s, want %s", name, v, want)
		}
	}
	if strings.Join(changed, " ") != "DATABASE_URL DB_HOST DB_PORT SHADOW PGHOST PGPORT PGSSLMODE MY_ADDR MY_URL" {
		t.Errorf("got %s", changed)
	}
	// An address that is given by hand becomes DATABASE_URL.
	d, _ = FindDatabase("postgres://me@localhost:5432/a", t.TempDir(), nil)
	if got, _ := d.Redirect(nil, proxy, nil); lookup(got, "DATABASE_URL") != "postgres://me@127.0.0.1:7000/a" {
		t.Errorf("got %s", got)
	}
}
