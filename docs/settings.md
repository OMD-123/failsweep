# Settings

failsweep works without any settings: `failsweep -- your test command`. A file
called `failsweep.json` saves typing, and `failsweep init` writes one for Go,
Vitest, Jest, pytest, Cargo, Django and RSpec projects.
It has been tried with Go, Vitest, Jest and pytest. The others follow
their documentation, so please open an issue if one does not work.

```json
{
  "command": ["go", "test", "-run", "^{test}$", "./store"],
  "list": ["go", "test", "-list", ".", "./store"],
  "listMatch": "^Test",
  "database": "$TEST_DATABASE_URL",
  "ignore": ["^delete from sessions"],
  "budget": "20m"
}
```

| Setting | Meaning |
|---|---|
| `command` | Runs your tests. `{test}` stands for the name of one test. Without it, the whole command runs for every failure, which is slower. |
| `tests` | The names, if you want to write them down. |
| `list`, `listMatch` | A command that prints the names, and a pattern for the lines that are names. If the pattern has a group called `name`, only that part is used. |
| `database` | The address of the test database. `$NAME` reads a variable, so that no password is in the file. |
| `port` | Always listen on this port of 127.0.0.1. See below. |
| `env` | More variables for the tests, for example `{"SHOP_DB": "{url}"}`. `{url}`, `{addr}`, `{host}` and `{port}` stand for the address of failsweep. |
| `allowHosts` | Test databases that are not on this computer, for example `["postgres"]` in a CI job. |
| `ignore` | Patterns for statements to leave alone. Statements are in small letters, with `?` for values; look at `--dry-run` to see them. |
| `budget` | Stop after this long. `--budget` does the same. The usual value is 10 minutes. |
| `accepted` | Findings that are fine. `failsweep accept` writes them. |

## How it finds your database

In this order:

1. `--db`, then `database` in the settings
2. variables that hold a Postgres address: first one with TEST in its name, then
   `DATABASE_URL`, then any other
3. `PGHOST` and `PGPORT`
4. the files `.env.test.local`, `.env.test`, `.env.testing`, `.env.local`, `.env`
   in that order. In each file a Postgres URL wins over a host and port pair.
   failsweep uses `DB_HOST` and `DB_PORT` when `DB_CONNECTION` is `pgsql`,
   `postgres` or `postgresql`. It also recognizes pairs with a matching prefix
   starting with `POSTGRES_` or `PG`, such as `POSTGRES_HOST` and `POSTGRES_PORT`.
5. `localhost:5432`

In `.env` files, failsweep expands only `${NAME}` outside single quotes, looking
first in the environment and then on earlier lines in the file, leaving unknown
names unchanged.

For the tests, every variable that holds this address is changed to the address
of failsweep. So are pairs such as `DB_HOST` and `DB_PORT`, and `PGHOST` and
`PGPORT`. Your files are never changed.

## When the address is in a file

Some projects keep the address of the test database in a file of their own, such
as `config/database.yml`. failsweep does not change files, so tell both sides
about a fixed port:

1. Make a copy of that file for failsweep, with the host `127.0.0.1` and a free
   port such as 6543.
2. Run `failsweep --port 6543 --db postgres://me:secret@localhost:5432/shop_test -- your test command`,
   where `--db` is the real address.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | No findings, or only accepted ones |
| 1 | There are findings. `--fail-on serious` counts only duplicate writes, lost data and crashes; `--fail-on never` counts none |
| 2 | failsweep could not do its work |
| 130 | You stopped it |

## Color

The report has color when it goes to a terminal that supports it, and never in a
file or in CI. `--no-color` or the variable `NO_COLOR` turns it off. On Windows,
some `cmd` and PowerShell windows do not have color codes switched on; the report
is plain there.

## Slow tests

A run counts as stuck after four times its normal time, plus 15 seconds, and a
normal run may take 10 minutes. `--patience` and `--test-timeout` change these.
Give `failsweep replay` the same values, because it does not remember them.

## Making it faster

Every failure is one run of a test, so the time of one run is what counts.

- Point `command` at the tests that use the database.
- Use `{test}`, so that only one test runs at a time.
- In Go, build the tests once: `go test -c -o shop.test ./store`, then use
  `["./shop.test", "-test.run", "^{test}$"]` as the command, and run it in the
  folder of the package.
- Try the most dangerous failures first: `--faults lost-reply`.
