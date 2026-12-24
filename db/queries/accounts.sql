-- name: CreateAccount :exec
INSERT INTO accounts (id, name, name_key, role, must_change_password, created_at)
VALUES (?, ?, ?, ?, ?, ?);

-- name: GetAccount :one
SELECT * FROM accounts WHERE id = ?;

-- name: GetAccountByName :one
SELECT * FROM accounts WHERE name_key = ?;

-- name: ListAccounts :many
SELECT * FROM accounts ORDER BY name_key;

-- name: RenameAccount :execrows
UPDATE accounts SET name = ?, name_key = ? WHERE id = ?;

-- name: SetMustChangePassword :exec
UPDATE accounts SET must_change_password = ? WHERE id = ?;

-- name: DeleteAccount :execrows
DELETE FROM accounts WHERE id = ?;

-- name: GetPassword :one
SELECT secret, created_at FROM identities WHERE provider = 'password' AND subject = ?;

-- name: SetPasswordHash :exec
INSERT INTO identities (provider, subject, account_id, secret, created_at)
VALUES ('password', sqlc.arg(account_id), sqlc.arg(account_id), sqlc.arg(secret), sqlc.arg(created_at))
ON CONFLICT (provider, subject) DO UPDATE SET secret = excluded.secret, created_at = excluded.created_at;

-- name: DeletePasswordHash :exec
DELETE FROM identities WHERE provider = 'password' AND subject = ?;

-- name: CreateSession :exec
INSERT INTO sessions (id, token_hash, account_id, client, created_at, last_used_at)
VALUES (?, ?, ?, ?, ?, ?);

-- name: GetSessionByToken :one
SELECT sqlc.embed(sessions), sqlc.embed(accounts)
FROM sessions JOIN accounts ON accounts.id = sessions.account_id
WHERE token_hash = ? AND last_used_at > sqlc.arg(used_after) AND sessions.created_at > sqlc.arg(created_after);

-- name: ListSessions :many
SELECT * FROM sessions WHERE account_id = ? AND last_used_at > sqlc.arg(used_after) AND created_at > sqlc.arg(created_after)
ORDER BY last_used_at DESC, id;

-- name: TouchSession :exec
UPDATE sessions SET last_used_at = ? WHERE id = ?;

-- name: DeleteSession :execrows
DELETE FROM sessions WHERE id = ? AND account_id = ?;

-- name: DeleteSessionsExcept :exec
DELETE FROM sessions WHERE account_id = ? AND id <> sqlc.arg(keep);

-- name: DeleteOldSessions :exec
DELETE FROM sessions WHERE last_used_at <= sqlc.arg(used_before) OR created_at <= sqlc.arg(created_before);
