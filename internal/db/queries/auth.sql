-- name: CreateSession :one
INSERT INTO sessions (token_hash, user_id, expires_at)
VALUES ($1, $2, $3)
RETURNING token_hash, user_id, expires_at, created_at;

-- name: GetSessionWithUser :one
SELECT
    s.token_hash,
    s.user_id,
    s.expires_at,
    s.created_at AS session_created_at,
    u.id,
    u.module_id,
    u.name,
    u.email,
    u.room,
    u.phone,
    u.password_hash,
    u.role,
    u.active,
    u.created_at,
    u.updated_at
FROM sessions s
JOIN users u ON u.id = s.user_id
WHERE s.token_hash = $1;

-- name: DeleteSession :execrows
DELETE FROM sessions
WHERE token_hash = $1;

-- name: DeleteSessionsByUserID :execrows
DELETE FROM sessions
WHERE user_id = $1;

-- name: DeleteExpiredSessions :execrows
DELETE FROM sessions
WHERE expires_at <= $1;
