# Changelog

## Unreleased

- The Go example returns an error when a key comes back with another user or amount
- Color in plain Windows `cmd` and PowerShell windows too: failsweep switches
  color codes on for the run and puts the console mode back afterwards.

## 0.2.0 (2026-12-31)

- Color in the text report at a terminal, off with `NO_COLOR` or `--no-color`
- Install script for Linux and macOS that checks the SHA-256 sum of the download
- `failsweep show [ID]` prints the last sweep, or one finding from it
- `replay` accepts `--patience` and `--test-timeout`
- `${NAME}` in `.env` files is replaced, from the environment or earlier lines
- Bulk inserts written as `VALUES(` without a space count as one statement, however
  many rows they have. Accepted findings for such statements get a new id, so accept
  them again

## 0.1.0 (2026-12-29)

First version.

- Four kinds of failure: `drop`, `lost-reply`, `error` and `hang`
- Six kinds of finding, each confirmed by a second run
- Finds the database address in variables and `.env` files
- `--port` for projects that keep the database address in a file
- `init`, `replay` and `accept`
- Text, JSON and Markdown results, and a summary in GitHub Actions
