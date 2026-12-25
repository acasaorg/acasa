-- Alerts inbox and notification channels. docs/architecture/notifications.md
-- Times are milliseconds since 1970, in UTC.

CREATE TABLE notification_channels (
    id TEXT PRIMARY KEY, -- 26 random characters, never used again
    kind TEXT NOT NULL CHECK (kind IN ('email', 'ntfy', 'webhook')),
    name TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    min_severity TEXT NOT NULL DEFAULT 'info' CHECK (min_severity IN ('info', 'warning', 'critical')),
    config TEXT NOT NULL, -- JSON with non-secret settings only
    secret TEXT NOT NULL DEFAULT '', -- SMTP password, ntfy token, or webhook HMAC secret
    last_error_code TEXT NOT NULL DEFAULT '',
    last_sent_at INTEGER,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
) STRICT;

CREATE TABLE alerts (
    id TEXT PRIMARY KEY, -- 26 random characters
    account_id TEXT REFERENCES accounts (id) ON DELETE CASCADE, -- NULL means system/admin-only
    severity TEXT NOT NULL CHECK (severity IN ('info', 'warning', 'critical')),
    code TEXT NOT NULL, -- stable code translated by clients
    params TEXT NOT NULL DEFAULT '{}', -- JSON object of string values, never secrets
    read_at INTEGER,
    created_at INTEGER NOT NULL
) STRICT;

CREATE INDEX alerts_created ON alerts (created_at);
CREATE INDEX alerts_account_created ON alerts (account_id, created_at);

-- Records whether each enabled channel succeeded for an alert. A failed delivery
-- never removes the alert from the inbox.
CREATE TABLE alert_deliveries (
    alert_id TEXT NOT NULL REFERENCES alerts (id) ON DELETE CASCADE,
    channel_id TEXT NOT NULL REFERENCES notification_channels (id) ON DELETE CASCADE,
    state TEXT NOT NULL CHECK (state IN ('sent', 'failed')),
    error_code TEXT NOT NULL DEFAULT '',
    attempted_at INTEGER NOT NULL,
    PRIMARY KEY (alert_id, channel_id)
) STRICT;

CREATE INDEX alert_deliveries_channel ON alert_deliveries (channel_id);
