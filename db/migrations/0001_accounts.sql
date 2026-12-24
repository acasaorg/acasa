-- Times are milliseconds since 1970, in UTC.

CREATE TABLE accounts (
    id TEXT PRIMARY KEY, -- 26 random characters, never used again
    name TEXT NOT NULL,
    name_key TEXT NOT NULL UNIQUE, -- the name in small letters
    role TEXT NOT NULL CHECK (role IN ('admin', 'member')),
    must_change_password INTEGER NOT NULL DEFAULT 0 CHECK (must_change_password IN (0, 1)),
    created_at INTEGER NOT NULL
) STRICT;

-- One row for each way in which somebody can sign in.
CREATE TABLE identities (
    provider TEXT NOT NULL, -- 'password', and later passkeys and remote access
    subject TEXT NOT NULL, -- who that is for the provider. For a password, the account ID
    account_id TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    secret TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (provider, subject)
) STRICT;

CREATE INDEX identities_account ON identities (account_id);

CREATE TABLE sessions (
    id TEXT PRIMARY KEY, -- safe to show, unlike the token
    token_hash BLOB NOT NULL UNIQUE,
    account_id TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    client TEXT NOT NULL, -- which browser or app
    created_at INTEGER NOT NULL,
    last_used_at INTEGER NOT NULL
) STRICT;

CREATE INDEX sessions_account ON sessions (account_id);
