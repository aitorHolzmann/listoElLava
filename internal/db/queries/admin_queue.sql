-- name: DemoteReadyTurnsOnMachine :execrows
UPDATE turns
SET status = 'waiting',
    ready_at = NULL
WHERE machine_id = $1
  AND status = 'ready';

-- name: UpdateTurnQueuePosition :execrows
UPDATE turns
SET queue_position = $2
WHERE id = $1
  AND status IN ('waiting', 'ready');

-- name: UpdateMachineEnabled :one
UPDATE machines
SET enabled = $2
WHERE id = $1
RETURNING id, module_id, kind, name, enabled, cycle_duration_minutes;
