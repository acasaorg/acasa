-- Persisted settings and hashed Bearer tokens for the off-by-default /mcp server.
-- docs/architecture/mcp.md and docs/design/2026-12-29-mcp-server-wiring.md

CREATE TABLE mcp_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    enabled INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
    updated_at INTEGER NOT NULL
) STRICT;

CREATE TABLE mcp_tokens (
    id TEXT PRIMARY KEY,
    label TEXT NOT NULL,
    scope TEXT NOT NULL CHECK (scope IN ('read', 'operate', 'admin')),
    token_hash BLOB NOT NULL UNIQUE CHECK (length(token_hash) = 32),
    created_at INTEGER NOT NULL
) STRICT;
