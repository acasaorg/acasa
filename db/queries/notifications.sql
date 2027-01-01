-- name: CreateChannel :exec
INSERT INTO notification_channels (
    id, kind, name, enabled, min_severity, config, secret, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetChannel :one
SELECT * FROM notification_channels WHERE id = ?;

-- name: ListChannels :many
SELECT * FROM notification_channels ORDER BY created_at, rowid;

-- name: ListEnabledChannels :many
SELECT * FROM notification_channels WHERE enabled = 1 ORDER BY created_at, rowid;

-- name: UpdateChannel :execrows
UPDATE notification_channels
SET name = ?, enabled = ?, min_severity = ?, config = ?, secret = ?, updated_at = ?
WHERE id = ?;

-- name: RecordChannelResult :exec
UPDATE notification_channels
SET last_error_code = ?, last_sent_at = CASE WHEN ? != 0 THEN ? ELSE last_sent_at END
WHERE id = ?;

-- name: DeleteChannel :execrows
DELETE FROM notification_channels WHERE id = ?;

-- name: CreateAlert :exec
INSERT INTO alerts (id, account_id, severity, code, params, created_at)
VALUES (?, ?, ?, ?, ?, ?);

-- name: GetAlert :one
SELECT * FROM alerts WHERE id = ?;

-- name: ListServerAlerts :many
SELECT * FROM alerts WHERE account_id IS NULL ORDER BY created_at DESC, id DESC LIMIT ?;

-- name: ListAlertsForAdmin :many
SELECT * FROM alerts WHERE account_id IS NULL OR account_id = ? ORDER BY created_at DESC, id DESC LIMIT ?;

-- name: ListAlertsOf :many
SELECT * FROM alerts WHERE account_id = ? ORDER BY created_at DESC, id DESC LIMIT ?;

-- name: CountUnreadServerAlerts :one
SELECT COUNT(*) FROM alerts WHERE account_id IS NULL AND read_at IS NULL;

-- name: CountUnreadAlertsForAdmin :one
SELECT COUNT(*) FROM alerts WHERE (account_id IS NULL OR account_id = ?) AND read_at IS NULL;

-- name: CountUnreadAlertsOf :one
SELECT COUNT(*) FROM alerts WHERE account_id = ? AND read_at IS NULL;

-- name: MarkServerAlertRead :execrows
UPDATE alerts SET read_at = COALESCE(read_at, ?) WHERE id = ? AND account_id IS NULL;

-- name: MarkAlertReadForAdmin :execrows
UPDATE alerts SET read_at = COALESCE(read_at, ?) WHERE id = ? AND (account_id IS NULL OR account_id = ?);

-- name: MarkAlertReadOf :execrows
UPDATE alerts SET read_at = COALESCE(read_at, ?) WHERE id = ? AND account_id = ?;

-- name: MarkAllServerAlertsRead :exec
UPDATE alerts SET read_at = ? WHERE account_id IS NULL AND read_at IS NULL;

-- name: MarkAllAlertsReadForAdmin :exec
UPDATE alerts SET read_at = ? WHERE (account_id IS NULL OR account_id = ?) AND read_at IS NULL;

-- name: MarkAllAlertsReadOf :exec
UPDATE alerts SET read_at = ? WHERE account_id = ? AND read_at IS NULL;

-- name: DeleteServerAlert :execrows
DELETE FROM alerts WHERE id = ? AND account_id IS NULL;

-- name: DeleteAlertForAdmin :execrows
DELETE FROM alerts WHERE id = ? AND (account_id IS NULL OR account_id = ?);

-- name: DeleteAlertOf :execrows
DELETE FROM alerts WHERE id = ? AND account_id = ?;

-- The newest ones always stay, by the order in which they came: the clock may be wrong.
-- name: DeleteOldAlerts :exec
DELETE FROM alerts
WHERE alerts.created_at < sqlc.arg(before) AND alerts.rowid NOT IN (SELECT a.rowid FROM alerts AS a ORDER BY a.rowid DESC LIMIT sqlc.arg(always));

-- name: UpsertDelivery :exec
INSERT INTO alert_deliveries (alert_id, channel_id, state, error_code, attempted_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (alert_id, channel_id) DO UPDATE
SET state = excluded.state, error_code = excluded.error_code, attempted_at = excluded.attempted_at;

-- name: ListDeliveriesForAlert :many
SELECT sqlc.embed(d), w.next_at
FROM alert_deliveries AS d
LEFT JOIN waiting_deliveries AS w ON w.alert_id = d.alert_id AND w.channel_id = d.channel_id
WHERE d.alert_id = ?
ORDER BY d.channel_id;

-- name: CreateWaiting :exec
INSERT INTO waiting_deliveries (alert_id, channel_id, attempts, next_at) VALUES (?, ?, ?, ?);

-- name: UpdateWaiting :exec
UPDATE waiting_deliveries SET attempts = ?, next_at = ? WHERE alert_id = ? AND channel_id = ?;

-- name: DeleteWaiting :exec
DELETE FROM waiting_deliveries WHERE alert_id = ? AND channel_id = ?;

-- name: ListWaiting :many
SELECT sqlc.embed(a), w.channel_id, w.attempts, w.next_at
FROM waiting_deliveries AS w
JOIN alerts AS a ON a.id = w.alert_id
ORDER BY a.rowid;

-- name: ListMonitorStates :many
SELECT * FROM monitor_states;

-- name: SaveMonitorState :exec
INSERT INTO monitor_states (family, active, severity, told, returns, last_alert_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (family) DO UPDATE
SET active = excluded.active, severity = excluded.severity, told = excluded.told,
    returns = excluded.returns, last_alert_at = excluded.last_alert_at;
