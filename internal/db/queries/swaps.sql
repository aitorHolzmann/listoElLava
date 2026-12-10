-- name: CreateSwapRequest :one
INSERT INTO turn_swap_requests (
    requester_turn_id,
    target_turn_id,
    status,
    created_at
)
VALUES ($1, $2, 'pending', $3)
RETURNING id, requester_turn_id, target_turn_id, status, created_at, resolved_at;

-- name: GetSwapRequestByID :one
SELECT id, requester_turn_id, target_turn_id, status, created_at, resolved_at
FROM turn_swap_requests
WHERE id = $1;

-- name: ResolveSwapRequest :execrows
UPDATE turn_swap_requests
SET status = $2,
    resolved_at = $3
WHERE id = $1
  AND status = 'pending';

-- name: CancelCompetingSwaps :execrows
UPDATE turn_swap_requests
SET status = 'cancelled',
    resolved_at = sqlc.arg(resolved_at)
WHERE status = 'pending'
  AND id <> sqlc.arg(exclude_swap_id)
  AND (
      requester_turn_id = sqlc.arg(turn_a_id)
      OR target_turn_id = sqlc.arg(turn_a_id)
      OR requester_turn_id = sqlc.arg(turn_b_id)
      OR target_turn_id = sqlc.arg(turn_b_id)
  );

-- name: DemoteReadyTurnToWaiting :execrows
UPDATE turns
SET status = 'waiting',
    ready_at = NULL
WHERE id = $1
  AND status = 'ready';

-- name: UpdateTurnPositionAndStatus :execrows
UPDATE turns
SET queue_position = $2,
    status = $3,
    ready_at = $4
WHERE id = $1
  AND status IN ('waiting', 'ready');

-- name: ListPendingSwapsForUser :many
SELECT s.id,
       s.requester_turn_id,
       s.target_turn_id,
       s.status,
       s.created_at,
       rt.user_id AS requester_user_id,
       ru.name AS requester_name,
       ru.room AS requester_room,
       rt.queue_position AS requester_queue_position,
       tt.user_id AS target_user_id,
       tu.name AS target_name,
       tu.room AS target_room,
       tt.queue_position AS target_queue_position,
       m.id AS machine_id,
       m.name AS machine_name,
       mod.id AS module_id,
       mod.slug AS module_slug,
       mod.name AS module_name
FROM turn_swap_requests s
JOIN turns rt ON rt.id = s.requester_turn_id
JOIN users ru ON ru.id = rt.user_id
JOIN turns tt ON tt.id = s.target_turn_id
JOIN users tu ON tu.id = tt.user_id
JOIN machines m ON m.id = rt.machine_id
JOIN modules mod ON mod.id = m.module_id
WHERE s.status = 'pending'
  AND (rt.user_id = $1 OR tt.user_id = $1)
ORDER BY s.created_at DESC, s.id DESC;
