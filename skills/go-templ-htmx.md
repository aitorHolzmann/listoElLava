---
name: go-templ-htmx
description: "Trigger: templ, HTMX, SSR, HX-Request, hx-swap-oob, embed assets. Build type-safe server-rendered Go UIs with templ and HTMX."
license: Apache-2.0
metadata:
  author: "facha"
  version: "1.0"
---

## Activation Contract

Load this skill when building or modifying Go HTML views, `.templ` components, HTMX interactions, partial swaps, or embedded static asset serving.

## Hard Rules

- Use `a-h/templ` for HTML rendering; never use `html/template` or introduce a client-side SPA framework unless explicitly requested.
- Keep business logic out of `.templ` templates; pass precomputed view models and formatted strings from Go handlers/services.
- Share components between full-page renders and HTMX partial responses; branch via `r.Header.Get("HX-Request") == "true"`.
- Handle HTMX redirects with `HX-Redirect` header and `200 OK`, and non-HTMX redirects with `303 See Other`.
- Define and follow one consistent strategy for `4xx`/`5xx` HTMX responses (e.g., return an inline error fragment with explicit swap or configured `htmx:beforeSwap`) because HTMX skips swapping error statuses by default.
- Use `hx-swap-oob="true"` on shared components when one mutation must update decoupled targets (e.g., drawer + table row badge).
- Debounce live-search inputs on the client (`hx-trigger="input changed delay:300ms"`).
- Serve vendored static assets via `//go:embed` with `Cache-Control: no-cache` and content-hashed `ETag` (`304 Not Modified` on `If-None-Match`).
- Commit generated `*_templ.go` files and regenerate with `go tool templ generate`; never edit generated files by hand.

## Decision Gates

| Request / Interaction | Response Pattern |
|---|---|
| Initial page load (`HX-Request` absent) | Full `@Layout(...)` wrapping shared page/list components |
| Search, pagination, or partial update (`HX-Request: true`) | Fragment component only (e.g., rows + next-page sentinel) |
| Auth failure or navigation redirect | `HX-Redirect` (`200`) if HTMX; `http.Redirect(..., 303)` otherwise |
| Mutation updating form + secondary row/badge | Primary target fragment + `hx-swap-oob="true"` badge component |

## Execution Steps

1. Define view structs and pure formatting helpers in Go, keeping `.templ` strictly presentational.
2. Build composable `.templ` components supporting optional OOB attributes where reused across drawer/list views.
3. Implement `http.Handler` methods branching cleanly on `HX-Request` and setting `Content-Type: text/html; charset=utf-8`.
4. Run `go tool templ generate` and test rendered fragments with `httptest`.

## Output Contract

Return `.templ` and handler files updated, `HX-Request`/OOB contracts used, and `go tool templ generate` verification status.
