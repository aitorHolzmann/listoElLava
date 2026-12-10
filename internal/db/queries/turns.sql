-- name: CreateTurn :one
INSERT INTO turns (
    machine_id,
    user_id,
    linked_turn_id,
    service_date,
    queue_position,
    status,
    cycle_duration_minutes,
    bypass_weekly_limit,
    created_by_user_id,
    requested_at
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
RETURNING id, machine_id, user_id, linked_turn_id, service_date, queue_position, status, cycle_duration_minutes, bypass_weekly_limit, created_by_user_id, closed_by_user_id, close_reason, requested_at, ready_at, started_at, finished_at, cancelled_at;

-- name: GetTurnByID :one
SELECT id, machine_id, user_id, linked_turn_id, service_date, queue_position, status, cycle_duration_minutes, bypass_weekly_limit, created_by_user_id, closed_by_user_id, close_reason, requested_at, ready_at, started_at, finished_at, cancelled_at
FROM turns
WHERE id = $1;

-- name: GetTurnByLinkedTurnID :one
SELECT id, machine_id, user_id, linked_turn_id, service_date, queue_position, status, cycle_duration_minutes, bypass_weekly_limit, created_by_user_id, closed_by_user_id, close_reason, requested_at, ready_at, started_at, finished_at, cancelled_at
FROM turns
WHERE linked_turn_id = $1;

-- name: ListActiveTurnsByMachine :many
SELECT id, machine_id, user_id, linked_turn_id, service_date, queue_position, status, cycle_duration_minutes, bypass_weekly_limit, created_by_user_id, closed_by_user_id, close_reason, requested_at, ready_at, started_at, finished_at, cancelled_at
FROM turns
WHERE machine_id = $1
  AND status IN ('waiting', 'ready', 'running')
ORDER BY queue_position ASC, id ASC;

-- name: ListActiveTurnsByModule :many
SELECT t.id, t.machine_id, t.user_id, t.linked_turn_id, t.service_date, t.queue_position, t.status, t.cycle_duration_minutes, t.bypass_weekly_limit, t.created_by_user_id, t.closed_by_user_id, t.close_reason, t.requested_at, t.ready_at, t.started_at, t.finished_at, t.cancelled_at
FROM turns t
JOIN machines m ON m.id = t.machine_id
WHERE m.module_id = $1
  AND t.status IN ('waiting', 'ready', 'running')
ORDER BY t.machine_id ASC, t.queue_position ASC, t.id ASC;

-- name: ListActiveTurnsWithUsersByModule :many
SELECT t.id, t.machine_id, t.user_id, t.linked_turn_id, t.service_date, t.queue_position, t.status, t.cycle_duration_minutes, t.bypass_weekly_limit, t.created_by_user_id, t.closed_by_user_id, t.close_reason, t.requested_at, t.ready_at, t.started_at, t.finished_at, t.cancelled_at,
       m.kind AS machine_kind,
       u.name AS user_name,
       u.room AS user_room
FROM turns t
JOIN machines m ON m.id = t.machine_id
JOIN users u ON u.id = t.user_id
WHERE m.module_id = $1
  AND t.status IN ('waiting', 'ready', 'running')
ORDER BY t.machine_id ASC, t.queue_position ASC, t.id ASC;

-- name: ListExpiredCandidateTurns :many
SELECT id, machine_id, user_id, linked_turn_id, service_date, queue_position, status, cycle_duration_minutes, bypass_weekly_limit, created_by_user_id, closed_by_user_id, close_reason, requested_at, ready_at, started_at, finished_at, cancelled_at
FROM turns
WHERE status IN ('waiting', 'ready', 'running')
  AND service_date < $1
ORDER BY machine_id ASC, queue_position ASC, id ASC;

-- name: CountWeeklyWasherTurns :one
SELECT count(*)::bigint
FROM turns t
JOIN machines m ON m.id = t.machine_id
WHERE t.user_id = sqlc.arg(user_id)
  AND m.kind = 'washer'
  AND t.service_date BETWEEN sqlc.arg(start_date) AND sqlc.arg(end_date)
  AND t.bypass_weekly_limit = false
  AND t.status IN ('waiting', 'ready', 'running', 'completed');

-- name: HasActiveTurnOnMachine :one
SELECT EXISTS (
    SELECT 1
    FROM turns
    WHERE machine_id = $1
      AND user_id = $2
      AND status IN ('waiting', 'ready', 'running')
      AND bypass_weekly_limit = false
);

-- name: MaxActiveQueuePosition :one
SELECT COALESCE(MAX(queue_position), 0)::int
FROM turns
WHERE machine_id = $1
  AND status IN ('waiting', 'ready', 'running');

-- name: PromoteTurnToReady :execrows
UPDATE turns
SET status = 'ready',
    ready_at = $2
WHERE id = $1
  AND status = 'waiting';

-- name: StartTurn :execrows
UPDATE turns
SET status = 'running',
    ready_at = COALESCE(ready_at, $2),
    started_at = $2
WHERE id = $1
  AND status IN ('waiting', 'ready');

-- name: CompleteTurn :execrows
UPDATE turns
SET status = 'completed',
    finished_at = $2,
    closed_by_user_id = $3,
    close_reason = $4
WHERE id = $1
  AND status = 'running';

-- name: CancelTurn :execrows
UPDATE turns
SET status = 'cancelled',
    cancelled_at = $2,
    closed_by_user_id = $3,
    close_reason = $4
WHERE id = $1
  AND status IN ('waiting', 'ready', 'running');

-- name: ExpireTurn :execrows
UPDATE turns
SET status = 'expired',
    finished_at = $2,
    close_reason = 'daily_reset'
WHERE id = $1
  AND status IN ('waiting', 'ready', 'running');

-- name: CancelPendingSwapsForTurn :execrows
UPDATE turn_swap_requests
SET status = 'cancelled',
    resolved_at = sqlc.arg(resolved_at)
WHERE status = 'pending'
  AND (requester_turn_id = sqlc.arg(turn_id) OR target_turn_id = sqlc.arg(turn_id));
