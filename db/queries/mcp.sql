-- name: GetSettings :one
SELECT enabled, updated_at FROM mcp_settings WHERE id = 1;

-- name: UpsertSettings :exec
INSERT INTO mcp_settings (id, enabled, updated_at)
VALUES (1, ?, ?)
ON CONFLICT (id) DO UPDATE SET
    enabled = excluded.enabled,
    updated_at = excluded.updated_at;

-- name: ListTokens :many
SELECT id, label, scope, token_hash, created_at
FROM mcp_tokens
ORDER BY id;

-- name: InsertToken :exec
INSERT INTO mcp_tokens (id, label, scope, token_hash, created_at)
VALUES (?, ?, ?, ?, ?);

-- name: DeleteToken :execrows
DELETE FROM mcp_tokens WHERE id = ?;
