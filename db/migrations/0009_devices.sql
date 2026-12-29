-- Paired companion mobile devices and short-lived single-use QR pairing sessions.
-- docs/architecture/device-pairing.md and docs/design/2026-12-24-device-pairing.md

CREATE TABLE devices (
    id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    token_hash BLOB NOT NULL UNIQUE CHECK (length(token_hash) = 32),
    created_at INTEGER NOT NULL,
    last_used_at INTEGER NOT NULL
) STRICT;

CREATE INDEX devices_account ON devices (account_id);

CREATE TABLE pairing_sessions (
    id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    code_hash BLOB NOT NULL UNIQUE CHECK (length(code_hash) = 32),
    expires_at INTEGER NOT NULL,
    claimed_device_id TEXT REFERENCES devices (id) ON DELETE CASCADE
) STRICT;

CREATE INDEX pairing_sessions_account ON pairing_sessions (account_id);
