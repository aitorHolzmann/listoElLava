# listoElLava — Project Brief & Current Baseline

`listoElLava` is a distraction-free, open-source web application that replaces a manual paper-and-receptionist arrival queue for one shared washing machine (`"Lavarropas"`) and one shared dryer (`"Secarropas"`), each running ~45-minute cycles.

## Current Baseline (What We Already Have)

| Area | Status | Details |
| --- | --- | --- |
| Repository | Ready | `github.com/aitorHolzmann/listoElLava` (`main`), containerized Go + Postgres workflow |
| Docker dev environment | Verified | `compose.yaml` (`postgres:16-alpine` + `golang:1.26-bookworm` with `docker.sock` for Testcontainers), `Dockerfile` (`dev` + `prod` distroless), `Makefile` |
| Go architecture | Verified skeleton | `cmd/listoellava/main.go`, `internal/handlers/health.go` (`GET /healthz`, `GET /{$}`), `internal/views/home.templ`, `sqlc.yaml`, `migrations/00001_init.sql` |
| Tests & checks | Passing (`-race`) | `go test -race ./...` passes unit (`httptest`) and real Postgres integration (`testcontainers-go` + `goose.Up` + `sqlc`) |
| Project skills | Indexed | `skills/go-web-architecture`, `skills/go-templ-htmx`, `skills/go-postgres-sqlc-goose`, `skills/go-postgres-testing`, plus `.agents/skills/{frontend-design,web-design-guidelines,webapp-testing}` |

## Problem & Real-World Workflow Today

1. A receptionist keeps a daily paper list of turns in arrival order.
2. Residents walk up to be added to the list and later ask the receptionist where the queue stands.
3. Residents notify the next person in line via WhatsApp, who then picks up the token/key from reception.
4. Pain points:
   - No live visibility into whose turn it is or how much wait time remains.
   - Frequent interruptions to ask the receptionist.
   - People forget to take their clothes out (~45 min cycle), stalling the queue.

## Core Product Scope

### Phase 1 — Domain Logic & Core Turn Queue (Current Focus)
Everything revolves around two independent FIFO queues: **`Lavarropas`** and **`Secarropas`**.

- **Public read access:** Anyone opening the site can see the current queue without logging in.
- **Authenticated write access:** Joining the queue requires a user session storing at least **email** and **phone number** (for reminders/notifications).
- **Two core screens (from initial wireframe):**
  1. **Queue View (Home):**
     - Machine tabs: `"Lavarropas"` | `"Secarropas"`.
     - `"Turno actual"`: active person + start/end window (`Quien - inicio y fin`).
     - Waiting queue stack (ordered FIFO).
     - Primary action: `"+ Anotame (Inicio y fin)"`.
  2. **Active Turn View (Timer / Machine Control):**
     - Drum indicator showing `"Tiempo transcurrido"` (elapsed time).
     - Primary action: `"Play"` to start the cycle when the user begins using the machine.
- **Visual design deferred:** Keep HTML/UI bare and functional during Phase 1; styling and polish belong to Phase 2.

### Phase 2 — Visual Design & Mobile UX Polish
- Apply `.agents/skills/frontend-design` and `web-design-guidelines` over `.templ` views.
- Verify real mobile browser flows using `.agents/skills/webapp-testing`.

### Phase 3 — Peak-Hour Analytics & Open Source Readiness
- **Statistics:** Persist turn timestamps in Postgres (`timestamptz`) so peak hours/days and usage metrics can be queried later without redesigning the schema.
- **Open Source:** Choose license (`MIT` or `Apache-2.0`), write `README.md`, `CONTRIBUTING.md`, and clean local setup instructions (`make up && make run`).

## Open Logic Decisions (For `grill-me` Session)

1. **Turn State Machine & Forgotten Clothes:** Exact states (`waiting` -> `ready/grace` -> `running` -> `completed` / `expired` / `cancelled`), grace period if someone does not press `"Play"`, and what happens if a cycle passes 45 minutes without being marked done.
2. **Time Window Estimates (`Inicio y fin`):** How estimated start/end times recalculate when turns finish early, run late, or cross closing/overnight hours.
3. **Queue Rules & Limits:** Max active turns per user per machine; whether a user can be queued in `"Lavarropas"` and `"Secarropas"` at the same time; daily reset vs continuous queue.
4. **Session & Identity:** Simplest auth flow that captures verified email + phone without hurting usability (e.g., passwordless/magic link vs simple account vs shared building PIN + profile).
5. **Notifications (Email / WhatsApp):** Automated messaging vs manual `wa.me` deep-link + email/push reminders (important due to WhatsApp API cost/setup vs OSS simplicity).
6. **Admin / Receptionist Role:** Whether an admin/moderator role is needed to skip/clear stalled turns and manage users, or whether self-service timeouts + neighbor actions suffice.
7. **Live Updates:** HTMX polling interval vs Server-Sent Events (SSE) for updating `"Turno actual"` and `"Tiempo transcurrido"`.

## Next Step

Run a `/skill:grill-me` session using `docs/project-brief.md` to close all open logic branches before writing database migrations and domain services.
