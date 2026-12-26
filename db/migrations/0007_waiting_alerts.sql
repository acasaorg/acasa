-- What the alerts have to remember over a restart. docs/architecture/notifications.md

-- One message that a channel hasn't received yet. The row goes away once the
-- channel has it, or after the last try.
CREATE TABLE waiting_deliveries (
    alert_id TEXT NOT NULL REFERENCES alerts (id) ON DELETE CASCADE,
    channel_id TEXT NOT NULL REFERENCES notification_channels (id) ON DELETE CASCADE,
    attempts INTEGER NOT NULL DEFAULT 0, -- how often it was tried
    next_at INTEGER NOT NULL,
    PRIMARY KEY (alert_id, channel_id)
) STRICT;

CREATE INDEX waiting_deliveries_channel ON waiting_deliveries (channel_id);

-- What was last said about each kind of problem. It doesn't depend on the inbox,
-- because people delete alerts there.
CREATE TABLE monitor_states (
    family TEXT PRIMARY KEY, -- such as btrfs
    active INTEGER NOT NULL CHECK (active IN (0, 1)),
    severity TEXT NOT NULL, -- '' while everything is well
    told TEXT NOT NULL, -- JSON: each problem that was reported, with its number of disks
    returns INTEGER NOT NULL, -- how often it came back soon after its end
    last_alert_at INTEGER NOT NULL
) STRICT;
