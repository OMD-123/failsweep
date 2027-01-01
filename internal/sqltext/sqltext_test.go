package sqltext

import (
	"strings"
	"testing"
)

func TestShape(t *testing.T) {
	for in, want := range map[string]string{
		"SELECT * FROM users WHERE id = $1 AND name='O''Brien';":     "select * from users where id = ? and name=?",
		"select a from t where id IN ($1, $2,$3) -- note\n limit 10": "select a from t where id in (?) limit ?",
		"insert into t (a,b) VALUES($1,$2),($3,$4)":                  "insert into t (a,b) values(?)",
		"insert into t (a,b) VALUES($1,$2),($3,$4),($5,$6)":          "insert into t (a,b) values(?)",
		"insert into t values(default,$1),(default,$2) returning id": "insert into t values(default,?) returning id",
		"select get_values($1), ($2)":                                "select get_values(?), (?)",
		"select values from t union values($1),($2)":                 "select values from t union values(?)",
		`select "values(x), (x)"`:                                    `select "values(x), (x)"`,
		"INSERT INTO t (a,b) VALUES (1, 'x'), (2, 'y')":              "insert into t (a,b) values (?)",
		"insert into t values (default, $1, $2), (default, $3, $4)":  "insert into t values (default, ?, ?)",
		"insert into t values (now(), $1), ($2, now()) returning id": "insert into t values (now(), ?), (?, now()) returning id",
		`UPDATE "User" SET n = n + 1 /* hi /* in */ */ WHERE x = -5`: `update "User" set n = n + ? where x = ?`,
		"select a -5, 1.5e-3, .5 from t2":                            "select a -?, ?, ? from t2",
		`CREATE DATABASE "shop-users-1766912345"`:                    `create database "shop-users-#"`,
		"update s_1d6bd1cef862409789.resume set a = 1":               "update s_#.resume set a = ?",
		"drop database test1766912345":                               "drop database test#",
		"select facade, feedbacc from defaced_table":                 "select facade, feedbacc from defaced_table",
		`select E'it\'s; fine', $$a;b$$, $x$ ' $x$ from t`:           "select ?, ?, ? from t",
		`select "a;b", "say ""hi""" from t`:                          `select "a;b", "say ""hi""" from t`,
		"select u.id from u where name = 'नाव'":                      "select u.id from u where name = ?",
	} {
		got := Parse(in)
		if len(got) != 1 || got[0].Shape != want {
			t.Errorf("Parse(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestSameRowsUsesEarliestValues(t *testing.T) {
	got := sameRows("select values(?), (?) returning values (?)")
	want := "select values(?) returning values (?)"
	if got != want {
		t.Errorf("sameRows() = %q, want %q", got, want)
	}
}

func TestSeveralStatements(t *testing.T) {
	got := Parse("BEGIN; insert into a values (1, ';');; -- done;\nCOMMIT;")
	want := []Statement{{"begin", Begin, ""}, {"insert into a values (?)", Write, ""}, {"commit", Commit, ""}}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: got %+v, want %+v", i, got[i], want[i])
		}
	}
	for _, empty := range []string{"", ";", " ; -- x", "/* open"} {
		if got := Parse(empty); len(got) != 0 {
			t.Errorf("%q: got %+v", empty, got)
		}
	}
}

func TestKinds(t *testing.T) {
	for sql, want := range map[string]Kind{
		"insert into a values (1)":                                   Write,
		"with x as (insert into a values (1) returning id) select 1": Write,
		"with x as (select 1) update a set b = 2":                    Write,
		"with x as (select id from a for update) select * from x":    Read,
		"with x as (select 1) select * from x":                       Read,
		"select * from a for update":                                 Read,
		"select make_order($1)":                                      Read,

		"FETCH FORWARD 100 FROM orders":             Read,
		"fetch next in c":                           Read,
		"move forward 10 from c":                    Other,
		"close c":                                   Other,
		"declare c cursor for select * from orders": Other,

		"select 1":                                       Other,
		"select version()":                               Other,
		"select * from pg_class":                         Other,
		"select pg_advisory_lock(1)":                     Other,
		"copy a (b) from stdin":                          Write,
		"copy (select b from a) to stdout":               Other,
		"copy a to stdout":                               Other,
		"create table a (b int)":                         Other,
		"START TRANSACTION ISOLATION LEVEL SERIALIZABLE": Begin,
		"end":                        Commit,
		"commit prepared 'x'":        Other,
		"rollback":                   Rollback,
		"rollback to savepoint s1":   RollbackTo,
		"rollback transaction to s1": RollbackTo,
		"release savepoint s1":       Release,
	} {
		if got := Parse(sql); len(got) != 1 || got[0].Kind != want {
			t.Errorf("%q: got %+v, want %s", sql, got, want)
		}
	}
	// The shape hides what changes in the name, but the name must stay exact.
	if got := Parse(`SAVEPOINT "s140234567_x1"`)[0]; got.Name != `"s140234567_x1"` || strings.Contains(got.Shape, "140234567") {
		t.Errorf("got %+v", got)
	}
}

func TestAddsUp(t *testing.T) {
	for sql, want := range map[string]bool{
		"insert into a values (1)":                                                       true,
		"insert into a values (1) on conflict do nothing":                                true, // counted by rows saved, so harmless
		"insert into a (id, b) values (1, 2) on conflict (id) do update set b = 2":       false,
		"insert into a (id, n) values (1, 2) on conflict (id) do update set n = a.n + 1": true,
		"update a set n = n - 1":                                                         true,
		`update a set "n" = "a"."n" + 1`:                                                 true,
		"update a set n = coalesce(n, 0) + 1":                                            true,
		"update a set n = 5":                                                             false,
		"update a set n = m + 1":                                                         false,
		"delete from a where n = n + 1":                                                  false,
		"copy a from stdin":                                                              true,
		"with x as (insert into a values (1)) select 1":                                  true,
	} {
		if got := AddsUp(Parse(sql)[0].Shape); got != want {
			t.Errorf("%q: got %v", sql, got)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{"select 1", "'", `"`, "$a$", "/*/*", "E'\\", "values ((", "a;b", "$1$", "-- x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, sql string) {
		for _, st := range Parse(sql) {
			if st.Shape == "" {
				t.Fatal("empty shape")
			}
			if st.Kind == Write {
				AddsUp(st.Shape)
			}
		}
	})
}
