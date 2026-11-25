---
name: go-postgres-sqlc-goose
description: "Trigger: PostgreSQL, sqlc, goose, pgx, migrations, transactions, InTx. Implement type-safe Postgres persistence and transactions in Go without ORMs."
license: Apache-2.0
metadata:
  author: "facha"
  version: "1.0"
---

## Activation Contract

Load this skill when writing SQL schemas, `goose` migrations, `sqlc` queries, `pgx/v5` pool/transaction logic, or PostgreSQL data integrity constraints in Go.

## Hard Rules

- Use `pgx/v5` + `sqlc` + plain SQL `goose` migrations; do not introduce ORMs (e.g., GORM) or declarative migration tools (e.g., Atlas).
- Point `sqlc.yaml` `schema:` at the `goose` `migrations/` directory so migrations are the single schema source of truth.
- Never edit an already-applied migration; create a new expand/contract backwards-compatible migration instead, and never run migrations automatically on app startup.
- Write explicit column lists in SQL queries instead of `SELECT *` or `RETURNING *`; use `:execrows` and verify `rowsAffected` when 0 rows indicates an error.
- Commit generated `sqlc` Go files and never edit them by hand.
- Pass `context.Context` as the first parameter of every DB call and run multi-step atomic mutations in a single transaction (`pgxpool` `Begin` + `defer tx.Rollback(ctx)` + `q.WithTx(tx)`).
- Perform balance/counter updates with atomic SQL (`ON CONFLICT ... DO UPDATE` / guarded `WHERE`) instead of read-modify-write in Go; sort entity IDs deterministically before locking multiple rows.
- Store timestamps in `timestamptz` (UTC) and use `int64` integer base units (never `float32`/`float64`) for exact values like money or measurements.

## Decision Gates

| Scenario | Pattern |
|---|---|
| Multi-table or read+write invariant | Wrap in `InTx(ctx, func(*db.Queries) error)` |
| Multi-row update under concurrency | Sort IDs ascending before `SELECT ... FOR UPDATE` or updates |
| Balance/stock/counter mutation | Single atomic SQL `UPDATE`/`UPSERT` with `CHECK` constraint |
| Update/delete where missing row matters | `:execrows` annotation and explicit `rows == 0` error check |

## Execution Steps

1. Add a new numbered `.sql` migration in `migrations/` (`-- +goose Up` / `-- +goose Down`) and enforce invariants with DB `CHECK`/`UNIQUE`/foreign-key constraints.
2. Add explicit-column parameterized queries under `internal/db/queries/`.
3. Regenerate code with `go tool sqlc generate`.
4. Implement transactional service methods using `q.WithTx(tx)` and map Postgres constraint error codes (`pgconn.PgError`) to domain errors.

## Output Contract

Return migrations added, `sqlc` queries modified, `go tool sqlc generate` output status, and transactional/constraint guarantees verified.
