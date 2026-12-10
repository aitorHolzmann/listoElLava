-- name: InsertTurnEvent :one
INSERT INTO turn_events (
    turn_id,
    machine_id,
    actor_user_id,
    event_type,
    payload,
    occurred_at
)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id, turn_id, machine_id, actor_user_id, event_type, payload, occurred_at;

-- name: ListTurnEventsByTurn :many
SELECT id, turn_id, machine_id, actor_user_id, event_type, payload, occurred_at
FROM turn_events
WHERE turn_id = $1
ORDER BY id ASC;

-- name: GetLatestTurnEventByTurnAndType :one
SELECT id, turn_id, machine_id, actor_user_id, event_type, payload, occurred_at
FROM turn_events
WHERE turn_id = $1
  AND event_type = $2
ORDER BY occurred_at DESC, id DESC
LIMIT 1;
