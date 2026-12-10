---
name: postgres-concurrency-idempotency
description: "Trigger: concurrency, race condition, lock, FOR UPDATE, InTx, swap, queue, idempotency, double submit. Design race-free PostgreSQL transactions and idempotent mutations in Go."
license: Apache-2.0
metadata:
  author: "facha"
  version: "1.0"
---

## Activation Contract

Load this skill when implementing or modifying concurrent state transitions (queue joins/advances, swaps, cancellations, admin reorders, notifications) or multi-step PostgreSQL transactions using `InTx` and `pgx/v5`.

## Hard Rules

- Execute every read-then-write state transition inside a single `store.InTx(ctx, func(q *db.Queries) error)` transaction (`defer tx.Rollback(ctx)`).
- Lock the parent module/aggregate row deterministically with `FOR UPDATE` (e.g., `lockModuleAndResetInTx`) before reading mutable queue/swap state; lock multiple rows in deterministic ascending ID/ordinal order to prevent deadlocks.
- Re-check all business preconditions (turn status, active status, ordinal rank, ownership) *after* acquiring the row locks, never before entering `InTx`.
- Guard state transitions in SQL (`WHERE id = $1 AND status = $2`, `:execrows`) and treat `rowsAffected == 0` as a conflict/stale-state domain error, never silent success.
- Persist side-effect records (such as in-app `sendNotificationInTx`) inside the same `InTx` transaction so rollbacks leave zero orphan notifications or partial state.
- Design HTMX mutation handlers and SQL constraints (`UNIQUE` partial indexes, `CHECK` constraints) to reject or cleanly no-op duplicate submits (double-click / retry) without corrupting queue ordinals.
- Verify concurrent mutations with real PostgreSQL (`testcontainers-go`) using `sync.WaitGroup` goroutine stress tests under `go test -race ./...`; never paper over races with `time.Sleep` or retry loops.

## Decision Gates

| Scenario | Pattern |
|---|---|
| Queue/swap/admin mutation | Acquire module `FOR UPDATE` lock first, then validate & mutate |
| Multi-row reorder or swap | Lock/update in deterministic order; enforce invariant constraints in SQL |
| Duplicate submit / stale UI | Guarded `UPDATE ... WHERE status = ...` + `:execrows` check |
| Notification on state change | Call `sendNotificationInTx` inside the same `InTx` callback |

## Execution Steps

1. Identify the aggregate lock boundary (module/machine rows) and acquire `FOR UPDATE` at the start of `InTx`.
2. Re-fetch current state after locking and validate actor, state machine transitions, and ranks.
3. Perform mutations + in-app notifications atomically inside `InTx` and map Postgres constraint/serialization errors to domain errors.
4. Write a `sync.WaitGroup` concurrency integration test against real Postgres (`go test -race`) verifying only valid transitions succeed and invariants hold.

## Output Contract

Report transaction lock order, SQL guards/constraints relied on, and `-race` integration test results.
