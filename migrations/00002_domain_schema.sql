-- +goose Up
CREATE TABLE modules (
    id bigserial PRIMARY KEY,
    slug text NOT NULL UNIQUE,
    name text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE machines (
    id bigserial PRIMARY KEY,
    module_id bigint NOT NULL REFERENCES modules(id),
    kind text NOT NULL CHECK (kind IN ('washer', 'dryer')),
    name text NOT NULL,
    enabled boolean NOT NULL DEFAULT true,
    cycle_duration_minutes int NOT NULL DEFAULT 45 CHECK (cycle_duration_minutes > 0),
    UNIQUE (module_id, kind)
);

CREATE TABLE users (
    id bigserial PRIMARY KEY,
    module_id bigint NOT NULL REFERENCES modules(id),
    name text NOT NULL,
    email text NOT NULL,
    room text NOT NULL,
    phone text,
    password_hash text NOT NULL,
    role text NOT NULL DEFAULT 'resident' CHECK (role IN ('resident', 'admin')),
    active boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX users_email_lower_uq ON users (lower(email));

CREATE TABLE sessions (
    token_hash bytea PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX sessions_user_id_idx ON sessions (user_id);

CREATE TABLE turns (
    id bigserial PRIMARY KEY,
    machine_id bigint NOT NULL REFERENCES machines(id),
    user_id bigint NOT NULL REFERENCES users(id),
    linked_turn_id bigint REFERENCES turns(id),
    service_date date NOT NULL,
    queue_position int NOT NULL CHECK (queue_position > 0),
    status text NOT NULL CHECK (status IN ('waiting', 'ready', 'running', 'completed', 'cancelled', 'expired')),
    cycle_duration_minutes int NOT NULL CHECK (cycle_duration_minutes > 0),
    bypass_weekly_limit boolean NOT NULL DEFAULT false,
    created_by_user_id bigint NOT NULL REFERENCES users(id),
    closed_by_user_id bigint REFERENCES users(id),
    close_reason text CHECK (close_reason IN (
        'owner_released',
        'taken_over_by_next',
        'admin_completed',
        'owner_cancelled',
        'admin_cancelled',
        'cascade_from_washer',
        'daily_reset'
    )),
    requested_at timestamptz NOT NULL DEFAULT now(),
    ready_at timestamptz,
    started_at timestamptz,
    finished_at timestamptz,
    cancelled_at timestamptz
);

CREATE UNIQUE INDEX turns_one_running_per_machine_uq
    ON turns (machine_id)
    WHERE status = 'running';

CREATE UNIQUE INDEX turns_one_ready_per_machine_uq
    ON turns (machine_id)
    WHERE status = 'ready';

CREATE UNIQUE INDEX turns_one_active_resident_per_machine_uq
    ON turns (machine_id, user_id)
    WHERE status IN ('waiting', 'ready', 'running') AND bypass_weekly_limit = false;

CREATE INDEX turns_machine_active_pos_idx
    ON turns (machine_id, queue_position)
    WHERE status IN ('waiting', 'ready', 'running');

CREATE INDEX turns_linked_turn_id_idx
    ON turns (linked_turn_id)
    WHERE linked_turn_id IS NOT NULL;

CREATE INDEX turns_user_service_date_idx
    ON turns (user_id, service_date);

CREATE TABLE turn_swap_requests (
    id bigserial PRIMARY KEY,
    requester_turn_id bigint NOT NULL REFERENCES turns(id),
    target_turn_id bigint NOT NULL REFERENCES turns(id),
    status text NOT NULL CHECK (status IN ('pending', 'accepted', 'rejected', 'cancelled')),
    created_at timestamptz NOT NULL DEFAULT now(),
    resolved_at timestamptz,
    CHECK (requester_turn_id <> target_turn_id)
);

CREATE UNIQUE INDEX turn_swap_one_pending_per_requester_uq
    ON turn_swap_requests (requester_turn_id)
    WHERE status = 'pending';

CREATE INDEX turn_swap_target_pending_idx
    ON turn_swap_requests (target_turn_id)
    WHERE status = 'pending';

CREATE TABLE notifications (
    id bigserial PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id),
    turn_id bigint REFERENCES turns(id),
    kind text NOT NULL,
    message text NOT NULL,
    read_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX notifications_user_unread_idx
    ON notifications (user_id, created_at DESC)
    WHERE read_at IS NULL;

CREATE TABLE turn_events (
    id bigserial PRIMARY KEY,
    turn_id bigint REFERENCES turns(id),
    machine_id bigint NOT NULL REFERENCES machines(id),
    actor_user_id bigint REFERENCES users(id),
    event_type text NOT NULL CHECK (event_type IN (
        'turn_created',
        'turn_ready',
        'turn_started',
        'turn_released',
        'turn_taken_over',
        'turn_cancelled',
        'turn_expired',
        'queue_reordered',
        'swap_requested',
        'swap_accepted',
        'swap_rejected',
        'nudge_sent',
        'machine_toggled'
    )),
    payload jsonb NOT NULL DEFAULT '{}'::jsonb,
    occurred_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX turn_events_machine_occurred_idx
    ON turn_events (machine_id, occurred_at DESC);

-- Seed Módulo 1 and Módulo 2 with Lavarropas + Secarropas.
INSERT INTO modules (slug, name)
VALUES
    ('modulo-1', 'Módulo 1'),
    ('modulo-2', 'Módulo 2')
ON CONFLICT (slug) DO NOTHING;

INSERT INTO machines (module_id, kind, name, enabled, cycle_duration_minutes)
SELECT m.id, v.kind, v.name, true, 45
FROM modules m
CROSS JOIN (
    VALUES
        ('washer', 'Lavarropas'),
        ('dryer', 'Secarropas')
) AS v(kind, name)
WHERE m.slug IN ('modulo-1', 'modulo-2')
ON CONFLICT (module_id, kind) DO NOTHING;

-- +goose Down
DROP TABLE IF EXISTS turn_events;
DROP TABLE IF EXISTS notifications;
DROP TABLE IF EXISTS turn_swap_requests;
DROP TABLE IF EXISTS turns;
DROP TABLE IF EXISTS sessions;
DROP TABLE IF EXISTS users;
DROP TABLE IF EXISTS machines;
DROP TABLE IF EXISTS modules;
