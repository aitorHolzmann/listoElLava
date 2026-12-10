-- name: ListModules :many
SELECT id, slug, name, created_at
FROM modules
ORDER BY id ASC;

-- name: GetModuleBySlug :one
SELECT id, slug, name, created_at
FROM modules
WHERE slug = $1;

-- name: GetModuleByID :one
SELECT id, slug, name, created_at
FROM modules
WHERE id = $1;

-- name: ListMachinesByModule :many
SELECT id, module_id, kind, name, enabled, cycle_duration_minutes
FROM machines
WHERE module_id = $1
ORDER BY CASE kind WHEN 'washer' THEN 0 ELSE 1 END, id ASC;

-- name: ListAllMachines :many
SELECT id, module_id, kind, name, enabled, cycle_duration_minutes
FROM machines
ORDER BY module_id ASC, CASE kind WHEN 'washer' THEN 0 ELSE 1 END, id ASC;

-- name: GetMachineByID :one
SELECT id, module_id, kind, name, enabled, cycle_duration_minutes
FROM machines
WHERE id = $1;

-- name: GetMachineByModuleAndKind :one
SELECT id, module_id, kind, name, enabled, cycle_duration_minutes
FROM machines
WHERE module_id = $1 AND kind = $2;

-- name: LockMachinesForUpdate :many
SELECT id
FROM machines
WHERE id = ANY(sqlc.arg(ids)::bigint[])
ORDER BY id ASC
FOR UPDATE;
