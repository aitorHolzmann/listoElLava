---
name: go-auth-htmx-security
description: "Trigger: auth, session, cookie, CSRF, CrossOriginProtection, IDOR, handler permissions, HTMX security. Enforce authentication, authorization, and HTTP boundary security in Go + templ + HTMX."
license: Apache-2.0
metadata:
  author: "facha"
  version: "1.0"
---

## Activation Contract

Load this skill when adding or modifying login/logout/session flows, cookies, CSRF/Origin checks, `requireAuth`/`requireAdmin` middleware, resource ownership checks, or HTMX mutation endpoints.

## Hard Rules

- Store only cryptographic digests (`SHA-256`) of high-entropy random session tokens (`crypto/rand`, >=32 bytes) in PostgreSQL; never persist raw session tokens or log tokens/passwords.
- Set session cookies with `HttpOnly: true`, `SameSite: http.SameSiteLaxMode` (or stricter), `Path: "/"`, and `Secure` enabled in non-local/HTTPS environments.
- Protect all state-changing routes (`POST`, `PUT`, `PATCH`, `DELETE`) with `http.CrossOriginProtection` (Go stdlib) and enforce body limits via `http.MaxBytesReader`.
- Enforce authentication and role gates (`requireAuth`, `requireAdmin`, `user.Active`) at the handler boundary and re-verify resource ownership/actor permissions inside `service` methods (`actor.ID`, `actor.IsAdmin()`).
- Never trust client-supplied user IDs, roles, ordinals, or hidden form fields without server-side ownership and state validation in the service layer (prevent IDOR).
- Return generic user-facing auth/permission errors (`401`/`403`) without leaking account existence, internal `err.Error()`, or stack details.
- For HTMX auth redirects, return `HX-Redirect: /login` with `200 OK`; for standard requests, return `303 See Other`.

## Decision Gates

| Concern | Pattern |
|---|---|
| Session token persistence | `crypto/rand` 32B raw token -> cookie; `SHA-256` hash -> DB |
| CSRF on HTMX & HTML forms | `http.NewCrossOriginProtection()` wrapping mux/unsafe routes |
| Endpoint authorization | Middleware checks session/role; service checks `actor` ownership |
| Oversized payload handling | `http.MaxBytesReader` -> `413 Request Entity Too Large` |
| Auth failure in HTMX | `HX-Redirect` (`200`) vs `303 See Other` on full navigation |

## Execution Steps

1. Verify every new state-changing route sits behind `CrossOriginProtection`, `withMaxBodyBytes`, and `requireAuth` or `requireAdmin`.
2. Verify `service` methods accept `actor domain.User`, check `actor.ID > 0 && actor.Active`, and enforce ownership/admin rules inside the transaction.
3. Confirm error paths log structured details via `slog` (`request_id`) and render safe generic messages.
4. Add `httptest` cases for unauthenticated access, non-owner IDOR attempts, non-admin forbidden access, cross-site `POST` rejection, and oversized bodies.

## Output Contract

Report routes/services modified, authorization and CSRF invariants enforced, and `httptest` security test results.
