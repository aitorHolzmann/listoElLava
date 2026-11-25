---
name: go-postgres-testing
description: "Trigger: Testcontainers, Postgres integration test, -race, httptest, templ test. Verify Go web and Postgres apps with real DBs and race checks."
license: Apache-2.0
metadata:
  author: "facha"
  version: "1.0"
---

## Activation Contract

Load this skill when writing or running integration tests, handler `httptest` suites, concurrency tests, or CI verification for Go + PostgreSQL + `templ` + HTMX projects. Complements `go-testing`.

## Hard Rules

- Test SQL queries, migrations, transactions, and constraints against real PostgreSQL via `testcontainers-go` matching the production Postgres major version and applying `goose.Up` from scratch; never mock the database.
- Run all test suites with race detection enabled: `go test -race ./...`.
- Fix flaky tests at the root cause (synchronization, isolation, lock ordering); never mask flakiness with `time.Sleep` or retry loops.
- Test `net/http` + `templ` handlers with `httptest` checking status codes, headers (`HX-Redirect`, `Content-Type`), and targeted fragment/OOB markers instead of brittle full-DOM snapshots.
- Explicitly test failure and degradation modes (e.g., `503` on lost DB connectivity, constraint violation mapping, body-size limits) and confirm internal errors are not leaked.
- Verify generated code synchronization (`go tool sqlc generate && go tool templ generate && git diff --exit-code`) alongside `go vet ./...`.

## Decision Gates

| Layer Under Test | Verification Pattern |
|---|---|
| Pure domain / parsing / rounding | Table-driven unit test (`go-testing`) |
| `sqlc` queries, migrations, invariants | `testcontainers-go` Postgres + `goose.Up` |
| Multi-goroutine ledger / balance updates | Concurrent goroutine stress test (`sync.WaitGroup`) + `go test -race` |
| HTTP / `templ` / HTMX handlers | `httptest.NewRequest` + `httptest.NewRecorder` asserting status, headers, key HTML markers |
| Generated artifacts in CI | Regenerate `sqlc` & `templ` and assert `git diff --exit-code` |

## Execution Steps

1. Spin up an isolated Postgres container in tests, apply `migrations/` via `goose.Up`, and register `t.Cleanup` to terminate the container.
2. Write vertical integration tests covering happy path, constraint failures, and concurrent mutations.
3. Write `httptest` tests for full-page vs `HX-Request: true` responses and error status handling.
4. Run `go tool sqlc generate && go tool templ generate`, `go vet ./...`, and `go test -race ./...`, reporting real command output.

## Output Contract

Report test files modified, Testcontainers/concurrency/handler scenarios covered, and exact output of `go vet` and `go test -race`.
