# Changelog

## Unreleased

- One-line install script that checks release SHA-256 sums

## 0.1.0 (2026-12-29)

First version.

- Four kinds of failure: `drop`, `lost-reply`, `error` and `hang`
- Six kinds of finding, each confirmed by a second run
- Finds the database address in variables and `.env` files
- `--port` for projects that keep the database address in a file
- `init`, `replay` and `accept`
- Text, JSON and Markdown results, and a summary in GitHub Actions
