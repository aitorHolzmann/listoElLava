---
name: go-web-architecture
description: "Trigger: Go web app, net/http, ServeMux, slog, CSRF, layered architecture. Structure Go web services with stdlib HTTP, clean layers, and slog."
license: Apache-2.0
metadata:
  author: "facha"
  version: "1.0"
---

## Activation Contract

Load this skill when scaffolding, designing, or modifying a Go web backend using standard-library `net/http`, layered packages, `log/slog`, or `go.mod` tool pinning.

## Hard Rules

- Route with stdlib `net/http` `ServeMux` patterns (`"GET /items/{id}"`, `r.PathValue("id")`); do not add third-party HTTP routers or frameworks.
- Keep strict layer boundaries: `models` (domain structs, zero SQL/HTTP), `repository` (DB access), `logic`/`service` (business rules, never imports `net/http`), `handlers` (parse, call service, render).
- Define interfaces only at real external boundaries; inject concrete structs internally and `func() time.Time` for clocks.
- Configure explicit `http.Server` timeouts (`ReadHeaderTimeout`, `ReadTimeout`, `WriteTimeout`, `IdleTimeout`) and graceful signal shutdown (`SIGINT`, `SIGTERM`).
- Enforce `http.MaxBytesReader` on request bodies and `Origin`/`Referer` validation (`CheckOrigin` or Go's `http.CrossOriginProtection`) on state-changing routes.
- Log structured JSON via `log/slog` with context attributes (`request_id`); never leak internal `err.Error()` or secrets in HTTP responses or logs.
- Pin codegen CLIs via `go.mod` `tool (...)` directives and embed `_ "time/tzdata"` when targeting minimal/scratch containers.

## Decision Gates

| Need | Choice |
|---|---|
| HTTP routing & path params | Stdlib `http.ServeMux` method+path patterns |
| Internal service dependency | Concrete struct pointer; interfaces only at external ports |
| Time dependency in logic | Inject `func() time.Time` |
| Health check endpoint | `GET /healthz` with short DB ping timeout, generic `503` on failure |
| Error propagation | Wrap internally with `%w`, log with `request_id`, return generic client error |

## Execution Steps

1. Separate domain logic from transport (`handlers` call `service`, `service` calls `db`/`repository`).
2. Wire `cmd/<app>/main.go` with `slog` JSON context handler, validated config + `time.LoadLocation`, DB pool, middleware chain, `http.Server`, and graceful shutdown.
3. Wrap unsafe HTTP methods with origin/CSRF protection and wrap handlers reading bodies with `http.MaxBytesReader`.
4. Verify no `net/http` imports exist in domain/service packages and run `go vet ./...`.

## Output Contract

Report packages/layers touched, middleware and timeout configuration applied, and `go vet` / test verification results.
