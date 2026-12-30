-- Server-wide settings and per-account UI/Home layout preferences.
-- docs/design/2026-12-30-liquid-glass-ui-and-home.md

CREATE TABLE server_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    server_name TEXT NOT NULL DEFAULT '' CHECK (length(server_name) <= 128),
    default_theme TEXT NOT NULL DEFAULT 'system' CHECK (default_theme IN ('system', 'light', 'dark')),
    default_backdrop TEXT NOT NULL DEFAULT 'mist' CHECK (default_backdrop IN ('mist', 'rose', 'slate', 'graphite')),
    updated_at INTEGER NOT NULL
) STRICT;

CREATE TABLE account_preferences (
    account_id TEXT PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
    theme TEXT NOT NULL DEFAULT 'system' CHECK (theme IN ('system', 'light', 'dark')),
    backdrop TEXT NOT NULL DEFAULT '' CHECK (backdrop IN ('', 'mist', 'rose', 'slate', 'graphite')),
    home_layout TEXT NOT NULL DEFAULT '' CHECK (length(home_layout) <= 4096),
    onboarding_completed INTEGER NOT NULL DEFAULT 0 CHECK (onboarding_completed IN (0, 1)),
    updated_at INTEGER NOT NULL
) STRICT;
