-- Persisted remote access provider selection and non-secret settings.
-- Auth keys and pre-auth keys are NEVER stored in SQLite; they are passed once
-- in memory during Connect and discarded.
CREATE TABLE remote_access_config (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    provider TEXT NOT NULL DEFAULT '',
    headscale_role TEXT NOT NULL DEFAULT 'client',
    headplane_enabled INTEGER NOT NULL DEFAULT 1,
    control_url TEXT NOT NULL DEFAULT '',
    base_domain TEXT NOT NULL DEFAULT 'acasa.internal',
    hostname TEXT NOT NULL DEFAULT 'acasa',
    use_services INTEGER NOT NULL DEFAULT 0,
    advertise_tags_json TEXT NOT NULL DEFAULT '[]',
    enabled INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL DEFAULT 0
) STRICT;
