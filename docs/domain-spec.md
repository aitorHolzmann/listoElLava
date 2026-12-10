# listoElLava — Domain Specification & Functional Architecture

This document locks in the complete business logic, invariants, PostgreSQL data model, and Go layered architecture for **Phase 1** of `listoElLava` (settled across rounds Q1–Q26). Visual styling and mobile UX polish remain out of scope for Phase 2.

---

## Decision Summary

| Area | Settled Decision |
| --- | --- |
| Scope & modules | 2 buildings (`Módulo 1`, `Módulo 2`), each with 1 `"Lavarropas"` + 1 `"Secarropas"` (4 independent machines, default 45 min cycle) |
| Public vs private data | Public read of all modules showing strictly `Name (Room)`; email and phone are never exposed publicly |
| Accounts & auth | Admin-only user creation (no self-signup); random 6-char unambiguous alphanumeric initial password stored as `argon2id` hash; 30-day Postgres cookie sessions (`HttpOnly`, `Secure`, `SameSite=Lax`) |
| Operating schedule | Mon–Fri (`TZ`, default `America/Argentina/Buenos_Aires`); daily reset + booking open at `06:00`; machine start from `08:00`; booking allowed while `estimated_start <= 19:59` |
| Turn lifecycle | `waiting` -> `ready` (indefinite, `"Esperando Start"` timer) -> `running` (`"Tiempo transcurrido"`) -> derived `overtime` (`"Tiempo desde que terminó"`) -> `completed` / `cancelled` / `expired` |
| Forgotten clothes | Once a cycle enters `overtime`, the next user in line can send a WhatsApp nudge (`"Avisar atraso"`) or press `"Start"` to atomically take over the machine (`taken_over_by_next`) |
| `Lavarropas` ↔ `Secarropas` | Booking `"Lavarropas"` always auto-enrolls `"Secarropas"` (even if disabled); no manual resident dryer booking; cancelling washer cascades to dryer; cancelling dryer is independent |
| Weekly quota | Max 1 `"Lavarropas"` wash per Mon–Fri calendar week per user; `cancelled` and `expired` refund quota; admin turns bypass limit |
| Turn swaps | Request -> accept/reject between two unstarted (`waiting`/`ready`) turns in the same module and day; swaps `"Lavarropas"` + linked `"Secarropas"` atomically |
| Notifications (Phase 1) | Always persist in-app notifications in Postgres + open prefilled `wa.me` link for direct recipients with a phone number (no SMTP); `Notifier` port left ready for future webhooks (e.g. n8n) or email |
| Admin role | Global across both modules: manage users/passwords, add turns with overrides, cancel/release/reorder turns, toggle machines |
| Live updates | HTMX polling (`10–15s`) for queue/notification fragments + lightweight client tick for live timers from server timestamps |
| Persistence & style | Hybrid PostgreSQL (`turns` real timestamps + append-only `turn_events` in `InTx`; estimates computed on the fly); OOP-friendly layered Go (`internal/domain` structs + methods) |

---

## 1. Modules & Machines

- **Structure:** Two buildings (`Módulo 1`, `Módulo 2`), modeled as rows in `modules` so future buildings require no schema change.
- **Machines per module:** Each module owns exactly one `"Lavarropas"` (`kind = 'washer'`) and one `"Secarropas"` (`kind = 'dryer'`).
- **Cycle duration:** Configurable per machine (`cycle_duration_minutes`, default `45`).
- **Access boundaries:**
  - Unauthenticated visitors can switch freely between `Módulo 1` and `Módulo 2` and inspect both queues.
  - Residents belong to exactly one module and may only join queues or swap turns within their assigned module.
  - Admins are global and may operate across all modules.
- **Disabling machines (asymmetric by design):**
  - **Disabled `"Secarropas"`** (e.g. sunny day, dryer not needed): auto-enrollment from `"Lavarropas"` **continues normally**, turns are rendered with a dimmed/greyed-out visual indicator, and all direct resident interactions on that `"Secarropas"` (`Start`, `Marcar libre`, manual dryer cancel) are blocked. Cascade cancel from cancelling `"Lavarropas"` still applies. If re-enabled later the same day, the queue is already ordered and ready.
  - **Disabled `"Lavarropas"`** (e.g. broken / maintenance): blocks new resident bookings in that module and blocks `"Start"` on `ready` turns, showing an out-of-service banner. Existing turns are kept intact so the admin decides whether to cancel them or re-enable the machine.

---

## 2. Users, Authentication & Privacy

### Account Lifecycle
- **No public self-signup:** Only an admin creates user accounts.
- **User fields:**
  - `name` (required) — editable by user and admin.
  - `email` (required, unique, case-insensitive) — editable by admin only.
  - `module_id` (required) — editable by admin only.
  - `room` (required, e.g. `"3B"`, `"Hab 12"`) — editable by admin only.
  - `phone` (optional) — editable by user and admin; normalized to digits with configurable default country prefix (`DEFAULT_PHONE_PREFIX`, default `549`) for `wa.me` compatibility.
  - `role` (`resident` | `admin`) — managed by admin.
  - `active` (boolean, default `true`) — admin can soft-deactivate a user who moved out; deactivation revokes all active sessions and blocks login/booking while preserving turn history for analytics.
- **Every turn requires a registered `user_id`:** Walk-in residents receive an account created by the admin before or while assigning their turn.

### Passwords & Sessions
- **Initial & reset passwords:** Randomly generated 6-character alphanumeric code using an unambiguous alphabet (`23456789ABCDEFGHJKLMNPQRSTUVWXYZ` — excludes `0/O/1/I/l`). Displayed **once** to the admin in the creation/reset response; only the `argon2id` hash (`golang.org/x/crypto/argon2`) is stored in PostgreSQL.
- **User password change:** Optional at any time from the user's profile. Admins can never view current passwords; resetting generates a new 6-char code and invalidates all active sessions for that user.
- **Sessions:** Stored in PostgreSQL (`sessions` table, opaque random token hashed in DB), delivered via cookie (`HttpOnly`, `SameSite=Lax`, `Secure` enabled in non-local/HTTPS environments), 30-day TTL, explicit logout deletes the session row.
- **First admin bootstrap:** On startup (or via dedicated bootstrap step), if zero admin users exist and both `BOOTSTRAP_ADMIN_EMAIL` and `BOOTSTRAP_ADMIN_PASSWORD` are set, the app idempotently creates the first admin. Existing admins can create additional admins from the admin UI.

### Public Privacy Boundary
- Public views display only `Name (Room)` (e.g. `"Juan (Hab 12)"`).
- `email` and `phone` are never rendered in public HTML or exposed to anonymous callers.
- `wa.me` links are rendered only for authenticated users entitled to contact that specific counterparty (see Section 7).

---

## 3. Operating Schedule, Daily Reset & Dynamic Estimates

All wall-clock schedule rules evaluate in the server's configured timezone (`TZ`, default `America/Argentina/Buenos_Aires`, embedded via `_ "time/tzdata"`).

### Operating Window
1. **Operating days:** Monday through Friday. Saturdays and Sundays reject resident booking requests (admin overrides remain allowed).
2. **Daily reset (`06:00`):** Every day at `06:00` (including Saturday `06:00` to clear Friday leftovers), every non-terminal turn from a prior operating day (`waiting`, `ready`, `running`/`overtime`) transitions to `expired` with `close_reason = 'daily_reset'`.
   - Enforced both lazily at the start of queue reads/writes (deterministic in tests, zero external cron required) and via a lightweight background ticker in the Go process.
3. **Booking window (`06:00` to `estimated_start <= 19:59`):**
   - Residents may click `"+ Anotame"` on Mon–Fri from `06:00` onward **if and only if** the newly computed `estimated_start` for their `"Lavarropas"` turn is strictly before `20:00` (`<= 19:59`).
   - Once booked, if delays later push a turn past `20:00`, the turn is **not** cancelled; it remains active until completed, cancelled, or expired at `06:00` the next morning.
4. **Physical machine start (`08:00`):**
   - Turns booked between `06:00` and `07:59` remain in `waiting`; the first `"Lavarropas"` turn estimates `08:00–08:45` and `"Start"` stays disabled until `08:00`.
   - At `08:00`, the first eligible `"Lavarropas"` turn promotes to `ready` and its `"Esperando Start"` timer begins.

### Dynamic Schedule Formula (`Inicio y fin`)
Estimated windows are **never stored as mutable columns in Postgres**; they are computed live in `internal/domain` from the current ordered queue and `now`:

- Let `dayOpen = 08:00` on the active service date, and `cursor = max(now, dayOpen)`.
- **For `"Lavarropas"` (ordered by `queue_position` among active turns):**
  - If turn is `running`: `est_start = started_at`, `est_end = max(started_at + duration, now)` (in `overtime`, `est_end = now` because takeover is immediately available).
  - If turn is `ready`: `est_start = cursor`, `est_end = cursor + duration`.
  - If turn is `waiting`: `est_start = max(cursor, prev_est_end)`, `est_end = est_start + duration`.
- **For `"Secarropas"` (ordered by `queue_position` among active turns):**
  - Same base chaining, **plus** if the turn has a `linked_turn_id` pointing to an active `"Lavarropas"` turn:
    - `est_start = max(prev_dryer_est_end, own_washer_est_end, cursor)`
    - `est_end = est_start + duration`
  - Example at `06:00`: Resident #1 books `"Lavarropas"` -> Washer `08:00–08:45`, linked Dryer `08:45–09:30`. Resident #2 books -> Washer `08:45–09:30`, linked Dryer `09:30–10:15`.

---

## 4. Turn State Machine & Timers

### Persisted States vs Derived State
- **Persisted `status`:** `waiting`, `ready`, `running`, `completed`, `cancelled`, `expired`.
- **Active set:** `{waiting, ready, running}`.
- **Terminal set:** `{completed, cancelled, expired}`.
- **Derived `overtime`:** A turn is in `overtime` iff `status == 'running' && now >= started_at + cycle_duration_minutes`.

### Transitions

| Transition | Trigger & Actor | Preconditions | Recorded Fields & Side Effects |
| --- | --- | --- | --- |
| `(new) -> waiting` | Resident books (`+ Anotame`) or Admin adds | Active operating window (or admin bypass), weekly quota available (or admin bypass), no active turn on same machine | Creates `"Lavarropas"` turn + auto-creates linked `"Secarropas"` turn (unless admin omits dryer). Promotes immediately to `ready` if eligible (`>= 08:00`, machine enabled, first in queue). |
| `waiting -> ready` | Automatic promotion (at `08:00`, or when prior turn finishes/cancels, or linked washer enters `completed`/`overtime`) | First active turn on machine, machine enabled, `now >= 08:00`; if linked dryer, linked washer is `completed` or `overtime` | Sets `ready_at = now`; starts `"Esperando Start"` timer; records `turn_ready` event. Stays `ready` indefinitely (no auto-expiry timeout). |
| `ready -> running` | Owner presses `"Start"` | `status == 'ready'`, machine enabled, `now >= 08:00` | Sets `started_at = now`; starts `"Tiempo transcurrido"` timer; invalidates pending swaps touching this turn; records `turn_started` event. |
| `running -> completed` | Owner presses `"Marcar libre"` (anytime during `running`, early or in `overtime`) or Admin releases | `status == 'running'` | Sets `finished_at = now`, `close_reason = 'owner_released'` (or `'admin_completed'`); promotes next turn to `ready`; creates in-app notification + `wa.me` link to next user; checks if owner's linked dryer can promote to `ready`. |
| `running (overtime) -> completed` + Next `waiting -> running` | Next user in queue presses `"Start"` while current turn is in `overtime` | Current turn `status == 'running'` and `now >= started_at + duration`; actor owns immediate next active turn; machine enabled | Single atomic `InTx`: closes current turn (`status = 'completed'`, `finished_at = now`, `close_reason = 'taken_over_by_next'`, `closed_by_user_id = next.user_id`), starts next turn (`status = 'running'`, `ready_at = now`, `started_at = now`), invalidates pending swaps on next turn, logs `turn_taken_over` + `turn_started`. |
| `waiting / ready -> cancelled` | Owner cancels or Admin cancels | Resident: `status IN ('waiting','ready')` (and for dryer, dryer must be enabled). Admin: any active turn (including `running`). | Sets `cancelled_at = now`, `close_reason = 'owner_cancelled'` / `'admin_cancelled'` / `'cascade_from_washer'`. Cancelling washer cascades to unstarted linked dryer. Promotes next turn if cancelled turn was front/running. Invalidates pending swaps. Notifies shifted users behind in-app + `wa.me` to immediate next. |
| `waiting / ready / running -> expired` | Daily `06:00` reset | Turn belongs to a previous `service_date` and `status IN ('waiting','ready','running')` | Sets `finished_at = reset_time`, `close_reason = 'daily_reset'`, invalidates pending swaps, logs `turn_expired`. |

### Live Timers in Active Turn View
1. **Waiting to start (`ready`):** `"Esperando Start"` = `now - ready_at`.
2. **Cycle running (`running`, not overtime):** `"Tiempo transcurrido"` = `now - started_at` (with cycle target e.g. `45:00`).
3. **Cycle elapsed (`running`, overtime):** `"Tiempo desde que terminó"` = `now - (started_at + duration)` (distinct counter showing how long the clothes have been waiting to be removed).

---

## 5. `Lavarropas` ↔ `Secarropas` Coupling & Weekly Quota

### Coupling Rules
- Booking `"Lavarropas"` **always** creates a linked `"Secarropas"` turn (`linked_turn_id = washer_turn.id`) in the same transaction, even when `"Secarropas"` is disabled.
- Residents cannot book `"Secarropas"` directly (only admins may add a standalone `"Secarropas"` turn if needed).
- Cancelling `"Lavarropas"` before it starts automatically cancels the linked `"Secarropas"` turn if still in `waiting`/`ready`.
- Cancelling `"Secarropas"` independently leaves `"Lavarropas"` untouched (blocked while `"Secarropas"` is disabled).
- **Linked `"Secarropas"` promotion to `ready`:** Requires **both**:
  1. It is the first active turn on `"Secarropas"` (prior dryer turn is terminal or absent), `"Secarropas"` is enabled, and `now >= 08:00`, **AND**
  2. Its linked `"Lavarropas"` turn is either `completed` **or** currently in `overtime` (`status == 'running' && now >= started_at + duration`).
  *(A standalone admin-created `"Secarropas"` turn with `linked_turn_id IS NULL` requires only condition 1.)*

### Fairness & Weekly Quota
- **Per-machine active limit:** At most **1 active turn** (`waiting`, `ready`, `running`) per `(user_id, machine_id)` for residents.
- **Weekly wash limit:** At most **1 `"Lavarropas"` turn per calendar week (Monday–Friday in server `TZ`) per user**.
  - **Counts toward quota:** `"Lavarropas"` turns for that user in the current Mon–Fri week where `bypass_weekly_limit = false` AND `status IN ('waiting', 'ready', 'running', 'completed')`.
  - **Does NOT count (refunds quota):** Turns in `cancelled` (by resident or admin, even if cancelled mid-cycle) or `expired`, plus any turn created by an admin with `bypass_weekly_limit = true`.

---

## 6. Turn Swaps Between Residents

- **Eligibility:** Two turns in the **same module** and **same `service_date`**, both in `waiting` or `ready` (never `running`).
- **Scope:** Requests are created on `"Lavarropas"` turns. Accepting a swap atomically exchanges:
  1. The `queue_position` (and `status`/`ready_at` if one of the turns was `ready`) of the two `"Lavarropas"` turns, **AND**
  2. The `queue_position` (and `status`/`ready_at`) of their linked unstarted `"Secarropas"` turns, when both still have an active `waiting`/`ready` dryer turn — preventing anyone from drying before washing.
- **Request limits & invalidation:**
  - Maximum **1 pending outgoing swap request** per requester turn (requester may cancel it while `pending`).
  - Accepting one request automatically marks any other `pending` requests touching either turn as `cancelled`.
  - Any state change (`start`, `cancel`, `expire`) or admin reorder affecting either turn automatically cancels related `pending` swap requests.
- **Notifications:** Request created -> notifies target; Accepted / Rejected -> notifies requester (in-app + `wa.me` link).

---

## 7. Notifications & `wa.me` Integration

Phase 1 has **no external SMTP or WhatsApp Business API dependency**.

### Two-Layer Behavior
1. **In-app notifications (always persisted in Postgres):**
   - Rendered in a polled inbox/banner for authenticated users with unread count and mark-as-read action.
   - Guarantees delivery even when a resident has no phone registered or when multiple residents are affected at once (e.g. a cancellation shifts 4 people earlier — all 4 receive an in-app notification).
2. **Prefilled `wa.me` deep links (direct 1-to-1 recipient):**
   - Triggered immediately on user action when the direct recipient has a normalized `phone` stored; UI also renders a visible fallback `"Abrir WhatsApp"` action in the response fragment in case mobile browsers block automatic tab opening.
   - When the recipient has no phone, the action succeeds normally and reports `"Notificado en la app (sin teléfono registrado)"`.

| Action | In-App Recipients | Direct `wa.me` Recipient & Prefilled Message Intent |
| --- | --- | --- |
| `"Marcar libre"` | Next active user on that machine | Next user: *"Ya liberé el [Máquina] ([Módulo]), es tu turno."* |
| `"Cancelar"` turn | All active users queued behind the cancelled turn | Immediate next user: *"Cancelé mi turno en [Máquina] ([Módulo]), se adelantó tu turno."* |
| `"Avisar atraso"` (in `overtime`) | Current overtime turn owner | Current owner: *"Terminó tu ciclo en [Máquina] ([Módulo]) hace X min, ¿podés retirar la ropa?"* |
| Swap requested | Target turn owner | Target owner: *"Te pedí intercambiar turno en Lavarropas ([Módulo]). Revisalo en la web."* |
| Swap accepted / rejected | Requester | Requester: *"Acepté / Rechacé el intercambio de turno en Lavarropas ([Módulo])."* |
| Admin coordination | — | Admin sees `wa.me` link on any turn whose user has a phone |

### Future Extensibility (`Notifier` Port)
Define a narrow `Notifier` interface at the service boundary (`Notify(ctx, EventNotification)`). Phase 1 implements `InAppNotifier` (writes to `notifications` inside `InTx`). Future Phase 2/3 adapters (webhook to **n8n**, Meta Cloud API, SMTP, or Web Push) plug in without modifying domain or service logic.

---

## 8. Admin Capabilities (Global)

Admins manage both `Módulo 1` and `Módulo 2`:

| Category | Capabilities |
| --- | --- |
| Users | Create user (generates one-time 6-char password), edit `name`/`email`/`module`/`room`/`phone`/`role`, reset password (new one-time 6-char code + revoke sessions), deactivate/reactivate user |
| Queues | Add turn for any registered user in any module bypassing weekly limit, module ownership, and operating window (with option to include/omit linked `"Secarropas"`); cancel any turn (including `running`); force-release (`"Marcar libre"`) a stalled turn; reorder active `waiting`/`ready` turns |
| Machines | Enable/disable `"Lavarropas"` and `"Secarropas"` per module (preserving existing queues) |

---

## 9. PostgreSQL Schema Blueprint (`migrations/` + `sqlc`)

All timestamps use `timestamptz` (UTC). Schema changes live solely in plain SQL `goose` migrations under `migrations/` (never auto-run on app startup).

### Core Tables

1. **`modules`**
   - `id bigserial PRIMARY KEY`, `slug text UNIQUE NOT NULL` (`modulo-1`, `modulo-2`), `name text NOT NULL` (`Módulo 1`, `Módulo 2`), `created_at timestamptz NOT NULL DEFAULT now()`.
2. **`machines`**
   - `id bigserial PRIMARY KEY`, `module_id bigint NOT NULL REFERENCES modules(id)`, `kind text NOT NULL CHECK (kind IN ('washer', 'dryer'))`, `name text NOT NULL`, `enabled boolean NOT NULL DEFAULT true`, `cycle_duration_minutes int NOT NULL DEFAULT 45 CHECK (cycle_duration_minutes > 0)`, `UNIQUE (module_id, kind)`.
3. **`users`**
   - `id bigserial PRIMARY KEY`, `module_id bigint NOT NULL REFERENCES modules(id)`, `name text NOT NULL`, `email text NOT NULL`, `room text NOT NULL`, `phone text` (nullable normalized digits), `password_hash text NOT NULL`, `role text NOT NULL DEFAULT 'resident' CHECK (role IN ('resident', 'admin'))`, `active boolean NOT NULL DEFAULT true`, `created_at timestamptz NOT NULL DEFAULT now()`, `updated_at timestamptz NOT NULL DEFAULT now()`.
   - Unique index on `lower(email)`.
4. **`sessions`**
   - `token_hash bytea PRIMARY KEY`, `user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE`, `expires_at timestamptz NOT NULL`, `created_at timestamptz NOT NULL DEFAULT now()`.
5. **`turns`**
   - `id bigserial PRIMARY KEY`
   - `machine_id bigint NOT NULL REFERENCES machines(id)`
   - `user_id bigint NOT NULL REFERENCES users(id)`
   - `linked_turn_id bigint REFERENCES turns(id)` (on dryer turn, points to its washer turn)
   - `service_date date NOT NULL` (operating date in server `TZ`, e.g. `2026-05-12`)
   - `queue_position int NOT NULL CHECK (queue_position > 0)` (re-indexed/swapped cleanly under machine lock)
   - `status text NOT NULL CHECK (status IN ('waiting', 'ready', 'running', 'completed', 'cancelled', 'expired'))`
   - `cycle_duration_minutes int NOT NULL CHECK (cycle_duration_minutes > 0)` (snapshot of machine duration at creation so later config changes don't corrupt history)
   - `bypass_weekly_limit boolean NOT NULL DEFAULT false`
   - `created_by_user_id bigint NOT NULL REFERENCES users(id)`
   - `closed_by_user_id bigint REFERENCES users(id)`
   - `close_reason text CHECK (close_reason IN ('owner_released', 'taken_over_by_next', 'admin_completed', 'owner_cancelled', 'admin_cancelled', 'cascade_from_washer', 'daily_reset'))`
   - `requested_at timestamptz NOT NULL DEFAULT now()`
   - `ready_at timestamptz`
   - `started_at timestamptz`
   - `finished_at timestamptz`
   - `cancelled_at timestamptz`
   - **Key partial unique indexes:**
     - At most one `running` turn per machine: `UNIQUE (machine_id) WHERE status = 'running'`.
     - At most one `ready` turn per machine: `UNIQUE (machine_id) WHERE status = 'ready'`.
     - At most one active turn per resident per machine (for non-bypass turns): `UNIQUE (machine_id, user_id) WHERE status IN ('waiting', 'ready', 'running') AND bypass_weekly_limit = false`.
6. **`turn_swap_requests`**
   - `id bigserial PRIMARY KEY`, `requester_turn_id bigint NOT NULL REFERENCES turns(id)`, `target_turn_id bigint NOT NULL REFERENCES turns(id)`, `status text NOT NULL CHECK (status IN ('pending', 'accepted', 'rejected', 'cancelled'))`, `created_at timestamptz NOT NULL DEFAULT now()`, `resolved_at timestamptz`, `CHECK (requester_turn_id <> target_turn_id)`.
   - Partial unique index: `UNIQUE (requester_turn_id) WHERE status = 'pending'` (max 1 pending outgoing request per turn).
7. **`notifications`**
   - `id bigserial PRIMARY KEY`, `user_id bigint NOT NULL REFERENCES users(id)`, `turn_id bigint REFERENCES turns(id)`, `kind text NOT NULL`, `message text NOT NULL`, `read_at timestamptz`, `created_at timestamptz NOT NULL DEFAULT now()`.
8. **`turn_events`** *(append-only analytics & audit log)*
   - `id bigserial PRIMARY KEY`, `turn_id bigint REFERENCES turns(id)`, `machine_id bigint NOT NULL REFERENCES machines(id)`, `actor_user_id bigint REFERENCES users(id)`, `event_type text NOT NULL` (`turn_created`, `turn_ready`, `turn_started`, `turn_released`, `turn_taken_over`, `turn_cancelled`, `turn_expired`, `queue_reordered`, `swap_requested`, `swap_accepted`, `swap_rejected`, `nudge_sent`, `machine_toggled`), `payload jsonb NOT NULL DEFAULT '{}'::jsonb`, `occurred_at timestamptz NOT NULL DEFAULT now()`.
   - Always written inside the **same `InTx` transaction** as the state mutation.

### Concurrency & Locking Strategy
- Every queue mutation (book, start, mark free, takeover, cancel, swap, reorder, daily reset) runs inside `InTx(ctx, func(*db.Queries) error)`.
- Before mutating a machine's queue, acquire `SELECT id FROM machines WHERE id = ANY($1) ORDER BY id ASC FOR UPDATE` (always sorted ascending by `machine.id` when touching both washer and dryer). This guarantees zero deadlocks and serializes concurrent turns per module cleanly.

---

## 10. Go Layered Architecture & HTTP/HTMX Contract

Strictly aligned with `skills/go-web-architecture` and `skills/go-templ-htmx`:

### Package Boundaries
```text
cmd/listoellava/        # Wiring: slog JSON, config + TZ, pgxpool, bootstrap admin, ticker, http.Server
internal/
  domain/               # OOP-friendly pure Go structs + methods (Turn, Machine, Schedule, Policy, Swap)
                        # Zero SQL, zero net/http; time injected via func() time.Time
  auth/                 # Password generation (6-char unambiguous), argon2id hash/verify, session token hashing
  db/                   # sqlc generated code + queries/ + InTx helper
  notify/               # Notifier interface + InAppNotifier + wa.me URL builder & phone normalizer
  service/              # AuthService, QueueService, SwapService, AdminService, NotificationService
  handlers/             # stdlib net/http ServeMux, middleware (request_id, session, authz, MaxBytesReader, CrossOriginProtection)
  views/                # Presentational templ components + bare Phase 1 HTML + HTMX fragments/OOB + static timer tick JS
migrations/             # Plain SQL goose migrations (schema source of truth for sqlc)
```

### Core HTTP / HTMX Routes

| Route | Auth | Purpose |
| --- | --- | --- |
| `GET /healthz` | Public | DB ping health check (`200` / `503`) |
| `GET /{$}` | Public | Home queue view (supports `?module=modulo-1&machine=washer`; returns fragment on `HX-Request: true` for polling every `10–15s`) |
| `GET /turns/{id}` | Public (actions gated) | Active Turn view with live timer (`Esperando Start` / `Tiempo transcurrido` / `Tiempo desde que terminó`) and state actions |
| `GET /login`, `POST /login`, `POST /logout` | Public / Auth | Session authentication |
| `GET /profile`, `POST /profile`, `POST /profile/password` | Resident / Admin | Edit `name`, `phone`, `password` |
| `POST /modules/{slug}/join` | Resident (own module) | Book `"Lavarropas"` + auto-enroll `"Secarropas"` |
| `POST /turns/{id}/start` | Turn owner or next (overtime takeover) | Start cycle (`ready -> running` or `overtime` takeover) |
| `POST /turns/{id}/release` | Turn owner or Admin | `"Marcar libre"` (`running -> completed`, returns `wa.me` prompt for next) |
| `POST /turns/{id}/cancel` | Turn owner or Admin | Cancel turn (cascades dryer when cancelling washer; returns `wa.me` prompt for immediate next) |
| `POST /turns/{id}/nudge` | Next turn owner | Record overtime nudge (`nudge_sent` + in-app) and return `wa.me` link to overtime owner |
| `POST /swaps`, `POST /swaps/{id}/accept`, `POST /swaps/{id}/reject`, `POST /swaps/{id}/cancel` | Resident (own module) | Turn swap lifecycle |
| `GET /notifications`, `POST /notifications/{id}/read` | Auth | Polled in-app notification inbox |
| `GET /admin`, `POST /admin/users`, `POST /admin/users/{id}`, `POST /admin/users/{id}/reset-password`, `POST /admin/users/{id}/toggle-active` | Admin | User management |
| `POST /admin/turns`, `POST /admin/machines/{id}/reorder`, `POST /admin/machines/{id}/toggle` | Admin | Manual turn override, queue reorder, machine enable/disable |

---

## 11. Configuration (Environment Variables)

| Variable | Required | Default | Purpose |
| --- | --- | --- | --- |
| `DATABASE_URL` | Yes | — | PostgreSQL connection string |
| `PORT` | No | `8080` | HTTP server port |
| `TZ` | No | `America/Argentina/Buenos_Aires` | Operating schedule & calendar-week timezone |
| `DEFAULT_PHONE_PREFIX` | No | `549` | Country/mobile prefix for normalizing `wa.me` numbers |
| `SECURE_COOKIES` | No | `true` (`false` in local dev) | Sets `Secure` attribute on session cookies |
| `BOOTSTRAP_ADMIN_EMAIL` | First run | — | Seed email if zero admins exist |
| `BOOTSTRAP_ADMIN_PASSWORD` | First run | — | Seed password if zero admins exist |

---

## 12. Suggested Phase 1 Implementation Order

Each slice ships with unit + real PostgreSQL (`testcontainers-go`) + `httptest` tests passing `go test -race ./...`:

1. **Slice 1 — Schema, `sqlc`, & Pure Domain (`migrations/`, `internal/db`, `internal/domain`):** Tables, constraints, partial unique indexes, `Turn`/`Machine`/`Schedule`/`Policy` methods and pure unit tests (06:00/08:00/19:59, weekly quota, overtime, linked dryer `ready`).
2. **Slice 2 — Auth, Sessions & Admin User Management (`internal/auth`, `internal/service`, `internal/handlers`):** `argon2id`, 6-char generator, Postgres sessions, login/logout, profile editing, bootstrap admin, admin user CRUD + password reset + deactivation.
3. **Slice 3 — Queue Lifecycle, Coupling & Daily Reset:** Book washer+dryer, start, mark free, overtime takeover, cancel + cascade, lazy + ticker `06:00` reset, concurrency tests under `go test -race`.
4. **Slice 4 — Turn Swaps, Notifications (`wa.me` + In-App) & Admin Queue/Machine Controls:** Atomic washer+dryer swap, auto-invalidation, `Notifier` port + `wa.me` builder, admin add override / reorder / machine toggle.
5. **Slice 5 — Bare Functional `templ` + HTMX Views:** Public module/machine queue tabs, HTMX polling (`10–15s`), Active Turn timer view with local JS tick, login/profile/notifications/admin forms, verified with `httptest`.
