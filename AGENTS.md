# Code Review Rules — lavadero

## Skill Index

Load only the skill matching the files under review:

| Trigger (file pattern) | Skill | Location |
|---|---|---|
| `cmd/**/*.go`, `internal/handlers/**/*.go`, `internal/service/**/*.go` | Go Web Architecture | `skills/go-web-architecture/SKILL.md` |
| `internal/auth/**/*.go`, `internal/handlers/auth.go`, `internal/handlers/middleware.go`, `internal/handlers/*.go` | Go + Auth + HTMX Security | `skills/go-auth-htmx-security/SKILL.md` |
| `internal/views/**/*.templ`, `internal/handlers/**/*.go` | Go + templ + HTMX | `skills/go-templ-htmx/SKILL.md` |
| `migrations/**/*.sql`, `internal/db/**/*.sql`, `internal/db/tx.go`, `internal/service/**/*.go` | Go + Postgres + sqlc + goose | `skills/go-postgres-sqlc-goose/SKILL.md` |
| `internal/service/queue.go`, `internal/service/swaps.go`, `internal/service/admin_queue.go`, `internal/db/queries/*.sql` | Postgres Concurrency & Idempotency | `skills/postgres-concurrency-idempotency/SKILL.md` |
| `**/*_test.go` | Go + Postgres Testing | `skills/go-postgres-testing/SKILL.md` |

---

## General Rules (ALL files)

REJECT if:
- Hardcoded secrets, credentials, tokens, or connection strings with real passwords
- Hand-editing generated files (`*_templ.go`, `*.sql.go`, `internal/db/models.go`, `internal/db/db.go`, `internal/db/querier.go`)
- Internal `err.Error()` or stack details leaked to HTTP responses or client-visible HTML
- Ignored errors or silent swallowing (`_ = ...` on critical I/O/DB/tx calls without justification)

REQUIRE:
- Explicit `context.Context` propagation on DB and service boundaries
- Parameterized `sqlc` queries (no string-concatenated SQL) and explicit column lists (`no SELECT *`)

---

## Go Layers & HTTP (`internal/handlers`, `internal/service`, `internal/domain`)

REJECT if:
- `internal/domain` or `internal/service` imports `net/http` or renders HTML
- State-changing HTTP routes lack `Origin`/`Referer` (`CrossOriginProtection` / `CheckOrigin`) or body size limits (`http.MaxBytesReader`)
- Multi-step state mutations run outside a single transaction (`InTx` / `pgx` tx with `defer tx.Rollback(ctx)`)
- Float types (`float32`, `float64`) used for money or exact base-unit values
- `time.Now()` called directly inside domain/service logic instead of an injected clock (`func() time.Time`)

PREFER:
- Concrete structs injected internally; interfaces only at external ports
- `log/slog` structured logging with `request_id` context

---

## templ & HTMX (`internal/views`, `internal/handlers`)

REJECT if:
- Business logic or DB access inside `.templ` components
- Editing an already-applied migration in `migrations/` instead of adding a new numbered migration

REQUIRE:
- Branch full-page vs partial responses via `r.Header.Get("HX-Request") == "true"`
- Use `HX-Redirect` (`200`) for HTMX redirects and `303 See Other` for standard HTTP redirects

---

## Tests (`**/*_test.go`)

REJECT if:
- Mocking PostgreSQL instead of using real Postgres integration tests (`testcontainers-go` + `goose`)
- Using `time.Sleep` or retry loops to paper over concurrency/race flakiness

---

## Response Format

FIRST LINE must be exactly:
STATUS: PASSED
or
STATUS: FAILED

If FAILED, list each violation as: `file:line - rule violated - issue`
