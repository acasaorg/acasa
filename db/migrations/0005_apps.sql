-- The apps that the gateway knows. docs/architecture/apps.md
CREATE TABLE apps (
    id TEXT PRIMARY KEY, -- its name in the catalogue
    -- Where people open it. It stays with this app also after the app is removed,
    -- because browsers keep what an app stored under its port.
    port INTEGER NOT NULL UNIQUE,
    target TEXT NOT NULL, -- where the app listens on this server. Empty after it was removed
    open INTEGER NOT NULL DEFAULT 0 CHECK (open IN (0, 1)) -- its door. Closed also after a restart in the middle of an update
) STRICT;

-- Which members may open which app. Admins may open all of them.
CREATE TABLE app_access (
    app_id TEXT NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    PRIMARY KEY (app_id, account_id)
) STRICT;

CREATE INDEX app_access_account ON app_access (account_id);
