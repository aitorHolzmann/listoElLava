-- name: CreateNotification :one
INSERT INTO notifications (
    user_id,
    turn_id,
    kind,
    message,
    created_at
)
VALUES ($1, $2, $3, $4, $5)
RETURNING id, user_id, turn_id, kind, message, read_at, created_at;

-- name: ListNotificationsByUser :many
SELECT id, user_id, turn_id, kind, message, read_at, created_at
FROM notifications
WHERE user_id = $1
ORDER BY created_at DESC, id DESC
LIMIT $2;

-- name: CountUnreadNotifications :one
SELECT count(*)::bigint
FROM notifications
WHERE user_id = $1
  AND read_at IS NULL;

-- name: MarkNotificationRead :execrows
UPDATE notifications
SET read_at = COALESCE(read_at, $3)
WHERE id = $1
  AND user_id = $2;
