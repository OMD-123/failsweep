# failsweep: Postgres fault injection for the tests you already have

[![CI](https://github.com/OMD-123/failsweep/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/OMD-123/failsweep/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/OMD-123/failsweep)](https://github.com/OMD-123/failsweep/releases)
[![Go Reference](https://pkg.go.dev/badge/github.com/OMD-123/failsweep.svg)](https://pkg.go.dev/github.com/OMD-123/failsweep)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

**Find out what your app does when PostgreSQL fails, before your users do.**

failsweep runs your existing integration tests again and again, and each time it
makes **one** database call fail: a dropped connection, a lost `COMMIT` reply, a
statement timeout, or no answer at all. Then it tells you where your code saves
something twice, loses data without a word, crashes, or hangs.

```
go install github.com/OMD-123/failsweep@latest
failsweep -- npm test        # or pytest, go test ./..., or any other test command
```

- **No new tests and no change in your code.** It is a small proxy between your tests and your database.
- **Any language.** It understands the Postgres protocol, not your framework. Tried with Go, TypeScript, JavaScript and Python.
- **Every problem is confirmed** by a second run before you see it.
- **One file, no dependencies, nothing sent to anyone.**

[Example](#example-a-retry-that-charges-a-customer-twice) ·
[Install](#install) ·
[Quick start](#quick-start) ·
[Failures it causes](#failures-it-causes) ·
[What it finds](#what-it-finds) ·
[GitHub Actions](#run-it-in-ci-with-github-actions) ·
[Questions](#questions) ·
[Limits](#know-its-limits) ·
[Compared with Toxiproxy](#compared-with-toxiproxy-and-other-tools)

![failsweep finding and replaying a duplicate write caused by a lost commit reply](docs/img/demo.gif)

## Example: a retry that charges a customer twice

This code tries again when the connection breaks. It looks careful, and its
test passes:

```go
err := s.charge(ctx, user, amount)
if err != nil && !isAnswer(err) { // no answer from the database, so try again
	err = s.charge(ctx, user, amount)
}
```

```
$ cd examples/go-shop
$ failsweep --test TestChargeBad --hangs 0

1. DUPLICATE WRITE  3adab4c9
   test     TestChargeBad
   failure  the database did the work, and the connection closed before the answer
   at       commit after insert into charges_bad (username, amount) values (?)
   result   2 rows were saved instead of 1 by: insert into charges_bad (username, amount) values (?)
   means    The database had saved the work, but the answer got lost. The program tried again and saved it a second time.
   fix      Make the second try harmless: send a unique key with the write (ON CONFLICT DO NOTHING), or look first whether it was saved.
   again    failsweep replay 3adab4c9

1 finding in 1 test, 4 failures tried in 3.6s.
  1 handled, 2 recovered
```

The payment was saved, only the answer got lost, and the customer paid twice.
`failsweep replay` shows it step by step:

```
  connection 3   begin                                                    BEGIN
  connection 3   insert into charges_bad (username, amount) values (?)    INSERT 0 1
  connection 3   commit                                                   COMMIT, but THE ANSWER WAS LOST
  connection 4   begin                                                    BEGIN
  connection 4   insert into charges_bad (username, amount) values (?)    INSERT 0 1
  connection 4   commit                                                   COMMIT
```

The code is in [examples/go-shop](examples/go-shop).

## Install

On Linux or macOS, run the [install script](scripts/install.sh). It downloads
the release for your OS and processor, checks its SHA-256 sum, and puts the
binary in `/usr/local/bin` if that is writable, or in `~/.local/bin`:

```
curl -fsSL https://raw.githubusercontent.com/OMD-123/failsweep/main/scripts/install.sh | sh
```

Set `FAILSWEEP_INSTALL_DIR` to install somewhere else, or `FAILSWEEP_VERSION`
to choose a release tag. On Windows, or to install by hand, download one file
from the [releases](https://github.com/OMD-123/failsweep/releases).

With Go 1.24 or newer:

```
go install github.com/OMD-123/failsweep@latest
```

### Shell completion

After installing, run the line for your shell (after `compinit` in Zsh). Add it to your shell startup file to keep it across sessions.

```sh
source <(failsweep completion bash)  # Bash
source <(failsweep completion zsh)   # Zsh
failsweep completion fish | source   # Fish
```

## Quick start

You need tests that use a Postgres database on your own computer. Put
`failsweep --` in front of the command that runs them:

```
failsweep -- npm test
failsweep -- pytest
failsweep -- go test ./...
```

failsweep finds the address of the database in `DATABASE_URL`, in similar
variables, or in your `.env` files. If it does not, tell it:

```
failsweep --db postgres://me:secret@localhost:5432/shop_test -- npm test
```

Every failure is one more run of your tests, so run one test at a time if you
can. This writes a `failsweep.json` that does so for Go, Vitest, Jest, pytest
and Cargo:

```
failsweep init
failsweep --dry-run     # shows what would be tried
failsweep
```

When it finds something:

```
failsweep replay 3adab4c9                                   # run it again and show every step
failsweep show 3adab4c9                                     # just this one finding
failsweep show                                             # the last sweep again, no tests run
failsweep accept 3adab4c9 --reason "only a visitor counter" # it is fine, do not report it again
```

By default it stops after 10 minutes, with the most dangerous failures tried
first. `failsweep help` lists all flags, and [docs/settings.md](docs/settings.md)
explains the settings.

## Failures it causes

| Failure | What happens | In real life |
|---|---|---|
| `drop` | The connection closes before the database gets the call | A restart, a failover, a network fault |
| `lost-reply` | The database does the work, but the answer never arrives | The same, a moment later |
| `error` | "canceling statement due to statement timeout" | A slow or overloaded database |
| `hang` | No answer ever comes | A lock, or a network that swallows packets |

## What it finds

| Finding | What it means |
|---|---|
| duplicate write | The program tried again and saved the same thing twice |
| silent loss | Data was not saved, and nobody was told |
| crash | One failed call stopped the whole program |
| stuck | The program waits for ever |
| ignored error | A call failed, and the program went on as if nothing was wrong |
| hidden error | The program reported something else, such as "name already taken" |

A test that fails with a clear error is *not* a finding. That is what should
happen. [docs/how-it-works.md](docs/how-it-works.md) explains the failures and
how each finding is noticed.

## Run it in CI with GitHub Actions

failsweep ends with exit code 1 when there are findings, and writes a summary
in GitHub Actions by itself:

```yaml
- run: go install github.com/OMD-123/failsweep@latest
- run: failsweep --budget 15m
  env:
    DATABASE_URL: postgres://postgres:postgres@localhost:5432/postgres
```

To start in an existing project, use `--fail-on serious` (duplicate writes, lost
data and crashes) or `--fail-on never`.

## Questions

### How do I test what my app does when the database connection drops?

Run your normal tests through failsweep, with only that failure:

```
failsweep --faults drop -- npm test
```

It closes the connection at one read, write or commit, then at the next, until
each different one had its turn or the time is up (`--budget`, 10 minutes).
Left out are changes to the tables themselves (such as `CREATE TABLE`), the
bookkeeping of common migration tools, and calls that differ from run to run.

### How do I find retries that insert the same row twice?

Use `--faults lost-reply`. The database commits, and your program never hears
about it. A retry that is not idempotent then saves a second row, and failsweep
reports a duplicate write.

### Is this chaos engineering?

It is the same idea, made small: chaos testing for one program and its database,
on your computer or in CI, long before production. Nothing is random, so you can
run every finding again with `failsweep replay ID`.

### Which drivers and ORMs does it work with?

Any that speak the normal Postgres protocol. It has run with pgx and GORM (Go),
node-postgres and Drizzle (TypeScript) and pg8000 (Python).

### Does it work with MySQL, SQLite or MongoDB?

No, only with PostgreSQL.

## Know its limits

- **It cannot know what you meant.** Some findings are on purpose. Look at the
  code before you change anything, and before you report a bug to someone else.
- **It only tries what your tests run.** It finds most in tests that use your
  program the way a user does.
- **Postgres only**, without encryption between the tests and the database.
- **Not for tests that start their own database**, for example with
  Testcontainers. Give those tests a database that is already running.
- **It takes time.** 100 failures with a test that takes 2 seconds are more than
  3 minutes.
- **Use a test database.** It breaks connections on purpose. It refuses any
  database that is not on your computer, unless you allow it by name.

## Tried on real projects

An early version ran on three open source web applications, two in Go and one in
TypeScript, without changing their code:

- It tried 864 failures. The programs dealt well with 843 of them (98%).
- 16 reports were left. They led to four real mistakes, such as a database error
  that is shown as "user already exists", and to a missing time limit for
  database calls in all three projects.
- 3 of the 16 were about errors that the authors ignore on purpose.

So do not expect a long list. Expect a few places that no other test shows you.

## Compared with Toxiproxy and other tools

| | failsweep | [Toxiproxy](https://github.com/Shopify/toxiproxy) | [pg-faults](https://github.com/mnevfel/pg-faults) |
|---|---|---|---|
| Who chooses the failures | failsweep tries them one by one | You | You, with rules |
| Who judges the result | failsweep compares it with a normal run | A test that you write | A test that you write |
| Knows SQL statements | Yes | No | Yes |
| Can make a connection slow | No | Yes | Yes |
| Works with more than Postgres | No | Yes, anything over TCP | No |

Use Toxiproxy for slow networks, or for something other than Postgres. If you
want to test one exact failure with your own check, a rule in pg-faults fits
better. For browser tests with stand-ins for services such as Stripe, look at
[danwo](https://danwo.dev).

## Help

Did failsweep find something, or miss something? Please
[open an issue](https://github.com/OMD-123/failsweep/issues). False alarms count
as bugs. If it helped you, a star helps other people find it. See
[CONTRIBUTING.md](CONTRIBUTING.md). Please report security problems
[in private](SECURITY.md).

MIT licensed.
