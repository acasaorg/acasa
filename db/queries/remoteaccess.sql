-- name: GetRemoteAccessConfig :one
SELECT
    provider,
    headscale_role,
    headplane_enabled,
    control_url,
    base_domain,
    hostname,
    use_services,
    advertise_tags_json,
    enabled,
    updated_at
FROM remote_access_config
WHERE id = 1;

-- name: UpsertRemoteAccessConfig :exec
INSERT INTO remote_access_config (
    id,
    provider,
    headscale_role,
    headplane_enabled,
    control_url,
    base_domain,
    hostname,
    use_services,
    advertise_tags_json,
    enabled,
    updated_at
) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
    provider = excluded.provider,
    headscale_role = excluded.headscale_role,
    headplane_enabled = excluded.headplane_enabled,
    control_url = excluded.control_url,
    base_domain = excluded.base_domain,
    hostname = excluded.hostname,
    use_services = excluded.use_services,
    advertise_tags_json = excluded.advertise_tags_json,
    enabled = excluded.enabled,
    updated_at = excluded.updated_at;
