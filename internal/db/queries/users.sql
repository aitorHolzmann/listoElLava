-- name: CreateUser :one
INSERT INTO users (
    module_id,
    name,
    email,
    room,
    phone,
    password_hash,
    role,
    active
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING id, module_id, name, email, room, phone, password_hash, role, active, created_at, updated_at;

-- name: GetUserByID :one
SELECT id, module_id, name, email, room, phone, password_hash, role, active, created_at, updated_at
FROM users
WHERE id = $1;

-- name: GetUserByEmailLower :one
SELECT id, module_id, name, email, room, phone, password_hash, role, active, created_at, updated_at
FROM users
WHERE lower(email) = lower($1);

-- name: ListUsers :many
SELECT id, module_id, name, email, room, phone, password_hash, role, active, created_at, updated_at
FROM users
ORDER BY active DESC, lower(name) ASC, id ASC;

-- name: CountAdmins :one
SELECT count(*)::bigint
FROM users
WHERE role = 'admin';

-- name: UpdateUserProfile :one
UPDATE users
SET name = $2,
    phone = $3,
    updated_at = now()
WHERE id = $1
RETURNING id, module_id, name, email, room, phone, password_hash, role, active, created_at, updated_at;

-- name: UpdateUserPassword :execrows
UPDATE users
SET password_hash = $2,
    updated_at = now()
WHERE id = $1;

-- name: UpdateUserAdmin :one
UPDATE users
SET name = $2,
    email = $3,
    module_id = $4,
    room = $5,
    phone = $6,
    role = $7,
    updated_at = now()
WHERE id = $1
RETURNING id, module_id, name, email, room, phone, password_hash, role, active, created_at, updated_at;

-- name: SetUserActive :one
UPDATE users
SET active = $2,
    updated_at = now()
WHERE id = $1
RETURNING id, module_id, name, email, room, phone, password_hash, role, active, created_at, updated_at;
