-- name: GetServerSettings :one
SELECT server_name, default_theme, default_backdrop, updated_at
FROM server_settings
WHERE id = 1;

-- name: UpsertServerSettings :exec
INSERT INTO server_settings (id, server_name, default_theme, default_backdrop, updated_at)
VALUES (1, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
    server_name = excluded.server_name,
    default_theme = excluded.default_theme,
    default_backdrop = excluded.default_backdrop,
    updated_at = excluded.updated_at;

-- name: GetAccountPreferences :one
SELECT account_id, theme, backdrop, home_layout, onboarding_completed, updated_at
FROM account_preferences
WHERE account_id = ?;

-- name: UpsertAccountPreferences :exec
INSERT INTO account_preferences (account_id, theme, backdrop, home_layout, onboarding_completed, updated_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (account_id) DO UPDATE SET
    theme = excluded.theme,
    backdrop = excluded.backdrop,
    home_layout = excluded.home_layout,
    onboarding_completed = excluded.onboarding_completed,
    updated_at = excluded.updated_at;
