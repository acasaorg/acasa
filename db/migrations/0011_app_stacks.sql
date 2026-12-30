-- Installed app stacks: curated, override, and custom multi-file Compose + .env
-- plus previous snapshot state for one-click rollback and unified server backups.
-- docs/design/2026-12-30-app-catalogue-compose-and-updater.md

CREATE TABLE app_stacks (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    source TEXT NOT NULL CHECK (source IN ('catalogue', 'custom')),
    mode TEXT NOT NULL CHECK (mode IN ('curated', 'override', 'custom')),
    version TEXT NOT NULL,
    auto_update TEXT NOT NULL DEFAULT 'safe' CHECK (auto_update IN ('safe', 'security', 'manual')),
    env_text TEXT NOT NULL DEFAULT '',
    compose_files_json TEXT NOT NULL DEFAULT '[]',
    github_repo TEXT NOT NULL DEFAULT '',
    previous_version TEXT NOT NULL DEFAULT '',
    previous_env_text TEXT NOT NULL DEFAULT '',
    previous_compose_json TEXT NOT NULL DEFAULT '[]',
    installed_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
) STRICT;
