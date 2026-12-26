-- name: CreateChannel :exec
INSERT INTO notification_channels (
    id, kind, name, enabled, min_severity, config, secret, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetChannel :one
SELECT * FROM notification_channels WHERE id = ?;

-- name: ListChannels :many
SELECT * FROM notification_channels ORDER BY created_at, id;

-- name: ListEnabledChannels :many
SELECT * FROM notification_channels WHERE enabled = 1 ORDER BY created_at, id;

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

-- name: ListAlerts :many
SELECT * FROM alerts ORDER BY created_at DESC, id DESC LIMIT ?;

-- name: ListAlertsOf :many
SELECT * FROM alerts WHERE account_id = ? ORDER BY created_at DESC, id DESC LIMIT ?;

-- name: ListSystemAlertHistory :many
SELECT code, severity, created_at
FROM alerts
WHERE account_id IS NULL
ORDER BY created_at DESC, id DESC
LIMIT ?;

-- name: CountUnreadAlerts :one
SELECT COUNT(*) FROM alerts WHERE read_at IS NULL;

-- name: CountUnreadAlertsOf :one
SELECT COUNT(*) FROM alerts WHERE account_id = ? AND read_at IS NULL;

-- name: MarkAlertRead :execrows
UPDATE alerts SET read_at = COALESCE(read_at, ?) WHERE id = ?;

-- name: MarkAlertReadOf :execrows
UPDATE alerts SET read_at = COALESCE(read_at, ?) WHERE id = ? AND account_id = ?;

-- name: MarkAllAlertsRead :exec
UPDATE alerts SET read_at = ? WHERE read_at IS NULL;

-- name: MarkAllAlertsReadOf :exec
UPDATE alerts SET read_at = ? WHERE account_id = ? AND read_at IS NULL;

-- name: DeleteAlert :execrows
DELETE FROM alerts WHERE id = ?;

-- name: DeleteAlertOf :execrows
DELETE FROM alerts WHERE id = ? AND account_id = ?;

-- name: DeleteOldAlerts :exec
DELETE FROM alerts WHERE created_at < ?;

-- name: UpsertDelivery :exec
INSERT INTO alert_deliveries (alert_id, channel_id, state, error_code, attempted_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (alert_id, channel_id) DO UPDATE
SET state = excluded.state, error_code = excluded.error_code, attempted_at = excluded.attempted_at;

-- name: ListDeliveriesForAlert :many
SELECT * FROM alert_deliveries WHERE alert_id = ? ORDER BY channel_id;
