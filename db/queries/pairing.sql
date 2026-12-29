-- name: PurgeExpiredPairingSessions :exec
DELETE FROM pairing_sessions WHERE expires_at < ?;

-- name: CountPendingPairingSessions :one
SELECT COUNT(*) FROM pairing_sessions WHERE claimed_device_id IS NULL AND expires_at >= ?;

-- name: CountPendingPairingSessionsForAccount :one
SELECT COUNT(*) FROM pairing_sessions WHERE account_id = ? AND claimed_device_id IS NULL AND expires_at >= ?;

-- name: CreatePairingSession :exec
INSERT INTO pairing_sessions (id, account_id, code_hash, expires_at)
VALUES (?, ?, ?, ?);

-- name: GetPairingSessionByCodeHash :one
SELECT * FROM pairing_sessions WHERE code_hash = ? AND claimed_device_id IS NULL;

-- name: GetPairingSessionForAccount :one
SELECT * FROM pairing_sessions WHERE id = ? AND account_id = ?;

-- name: ClaimPairingSession :execrows
UPDATE pairing_sessions
SET claimed_device_id = ?, code_hash = ?
WHERE id = ? AND claimed_device_id IS NULL;

-- name: DeletePairingSession :exec
DELETE FROM pairing_sessions WHERE id = ?;

-- name: CountDevices :one
SELECT COUNT(*) FROM devices;

-- name: CountDevicesForAccount :one
SELECT COUNT(*) FROM devices WHERE account_id = ?;

-- name: CreateDevice :exec
INSERT INTO devices (id, account_id, name, token_hash, created_at, last_used_at)
VALUES (?, ?, ?, ?, ?, ?);

-- name: GetDevice :one
SELECT * FROM devices WHERE id = ?;

-- name: GetDeviceByTokenHash :one
SELECT * FROM devices WHERE token_hash = ?;

-- name: TouchDevice :exec
UPDATE devices SET last_used_at = ? WHERE id = ? AND last_used_at < ?;

-- name: ListDevicesForAccount :many
SELECT * FROM devices WHERE account_id = ? ORDER BY created_at DESC, id ASC;

-- name: DeleteDeviceForAccount :execrows
DELETE FROM devices WHERE id = ? AND account_id = ?;

-- name: DeleteAllDevicesForAccount :exec
DELETE FROM devices WHERE account_id = ?;

-- name: DeleteAllPairingSessionsForAccount :exec
DELETE FROM pairing_sessions WHERE account_id = ?;
