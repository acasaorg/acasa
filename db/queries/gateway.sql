-- name: ListApps :many
SELECT * FROM apps WHERE target <> '' ORDER BY id;

-- name: ListAppsOf :many
SELECT apps.* FROM apps JOIN app_access ON app_access.app_id = apps.id
WHERE app_access.account_id = ? AND apps.target <> '' ORDER BY apps.id;

-- name: GetApp :one
SELECT * FROM apps WHERE id = ?;

-- name: ListPorts :many
SELECT port FROM apps;

-- name: SaveApp :exec
INSERT INTO apps (id, port, target) VALUES (?, ?, ?)
ON CONFLICT (id) DO UPDATE SET port = excluded.port, target = excluded.target;

-- name: SetDoor :execrows
UPDATE apps SET open = ? WHERE id = ? AND target <> '';

-- name: ForgetTarget :execrows
UPDATE apps SET target = '', open = 0 WHERE id = ? AND target <> '';

-- name: MayOpen :one
SELECT EXISTS (SELECT 1 FROM app_access WHERE app_id = ? AND account_id = ?);

-- name: ListPeople :many
SELECT account_id FROM app_access WHERE app_id = ? ORDER BY account_id;

-- name: GiveApp :execrows
INSERT INTO app_access (app_id, account_id)
SELECT apps.id, accounts.id FROM apps, accounts
WHERE apps.id = sqlc.arg(app_id) AND apps.target <> '' AND accounts.id = sqlc.arg(account_id)
ON CONFLICT DO UPDATE SET account_id = excluded.account_id;

-- name: TakeApp :exec
DELETE FROM app_access WHERE app_id = ? AND account_id = ?;

-- name: TakeAppFromAll :exec
DELETE FROM app_access WHERE app_id = ?;
