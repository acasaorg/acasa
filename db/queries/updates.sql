-- name: GetUpdates :one
SELECT * FROM updates;

-- name: SetLook :exec
UPDATE updates SET look = ?;

-- name: SaveLook :exec
UPDATE updates SET list = ?, looked_at = ?, worked_at = ?, problem = ?, asked_version = ?;

-- name: SetSeenResult :exec
UPDATE updates SET seen_result = max(seen_result, sqlc.arg(number));
