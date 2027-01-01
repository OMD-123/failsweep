# How failsweep works

failsweep is a small proxy between your tests and your Postgres. It needs no
change in your code and no new tests.

1. **It runs each test twice, normally.** It writes down every statement, with
   the values removed, and how many rows were saved. Anything that differs
   between the two runs is left out, so that random behaviour proves nothing.
2. **It makes a list of failures.** Each different read, write and commit gets one
   try per kind of failure that fits it, even if many tests run it. Changes to
   the tables themselves (such as `CREATE TABLE`) and the bookkeeping of common
   migration tools are left out. Use `ignore` for anything else.
3. **It runs the test again for each failure**, and makes that one call fail.
   Every other call works normally.
4. **It compares** the saved rows, the result of the test and what the test
   printed with the normal runs.
5. **It repeats every problem.** Only a problem that happens twice in a row is
   reported.

## The failures

| Name | What happens | In real life |
|---|---|---|
| `drop` | The connection closes before the database gets the call. | A restart, a failover, a network fault |
| `lost-reply` | The database does the work, then the connection closes before the answer. | The same, a moment later. This is how people get charged twice |
| `error` | The database answers with error 57014, "canceling statement due to statement timeout". | A slow or overloaded database |
| `hang` | No answer ever comes. | A lock, or a network that swallows packets |

`lost-reply` is tried only where it matters: for a commit, and for a write
outside a transaction. `hang` is slow to test, so by default only one call gets
it (`--hangs`).

For `error`, failsweep sends the database a statement that cannot work and
changes the text of the error. So an open transaction really is aborted, just as
with a real error.

Use `--error-code 40001` for a serialization failure or `--error-code 40P01`
for a deadlock. For example, run `failsweep --faults error --error-code 40001 -- go test ./...`
to exercise transaction retries. The default is still 57014. Replay uses the
code saved in the finding. Other faults are unchanged.

## The findings

| Finding | What it means | How it is noticed |
|---|---|---|
| `duplicate-write` | The program tried again and saved the same thing twice. | More rows saved than in a normal run |
| `silent-loss` | Data was not saved, and nobody was told. | Fewer rows saved, and the test still passed |
| `crash` | One failed call stopped the whole program. | A Go panic, or an unhandled error in Node |
| `stuck` | The program waits for ever. | The test takes far longer than normal |
| `ignored-error` | A call failed and the program went on as if nothing was wrong. | The test passed, and nothing tried again |
| `hidden-error` | The program reported something else, such as "name already taken". | The test failed, but never mentions the database error. An answer of 500 to 504 counts as telling |

These are not problems, and are only counted:

- `handled`: the test failed with an error. That is right: the program told someone.
  A test that passes because it expects an error also counts.
- `recovered`: the program tried again and all is well.
- `not-reached`: the call did not come up this time.
- `not-repeated`: something went wrong once, but not twice in a row.

## What it cannot see

- **It cannot know your intentions.** Ignoring an error may be right, for
  example for a visitor counter. Read the code, then use `failsweep accept`.
- **Tests that accept any error** hide what happened. If a test only checks that
  there is some error, it also passes with the error from failsweep, and a read
  may then be reported as an `ignored-error`. Checking for the right error makes
  the test better, too.
- **It cannot tell your program from your tests.** Statements that a test sends
  itself, to prepare or clean up, are tried too. Use `ignore` for those.
- **Only what your tests run is tried.** Tests that call the program the way a
  user does find much more than tests of single database functions.
- **Tests that undo everything at the end** (a transaction around each test, as
  Django and Rails do) never save anything. There, `duplicate-write` and
  `silent-loss` cannot show up. The other findings work.
- **Programs in languages other than Go and Node**: a crash is reported as
  `handled`, because the test fails.
