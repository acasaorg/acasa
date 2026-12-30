-- name: ListAppStacks :many
SELECT
    id, name, source, mode, version, auto_update, env_text, compose_files_json,
    github_repo, previous_version, previous_env_text, previous_compose_json,
    installed_at, updated_at
FROM app_stacks
ORDER BY name ASC;

-- name: GetAppStack :one
SELECT
    id, name, source, mode, version, auto_update, env_text, compose_files_json,
    github_repo, previous_version, previous_env_text, previous_compose_json,
    installed_at, updated_at
FROM app_stacks
WHERE id = ?;

-- name: UpsertAppStack :exec
INSERT INTO app_stacks (
    id, name, source, mode, version, auto_update, env_text, compose_files_json,
    github_repo, previous_version, previous_env_text, previous_compose_json,
    installed_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
    name = excluded.name,
    source = excluded.source,
    mode = excluded.mode,
    version = excluded.version,
    auto_update = excluded.auto_update,
    env_text = excluded.env_text,
    compose_files_json = excluded.compose_files_json,
    github_repo = excluded.github_repo,
    previous_version = excluded.previous_version,
    previous_env_text = excluded.previous_env_text,
    previous_compose_json = excluded.previous_compose_json,
    updated_at = excluded.updated_at;

-- name: DeleteAppStack :execrows
DELETE FROM app_stacks WHERE id = ?;
