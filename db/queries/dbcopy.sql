-- name: EndSessions :exec
DELETE FROM sessions;

-- name: EndDevices :exec
DELETE FROM devices;

-- name: EndPairingSessions :exec
DELETE FROM pairing_sessions;

-- name: InterruptJobs :exec
UPDATE jobs SET state = 'interrupted', finished_at = ? WHERE state = 'running';

-- name: ListAccounts :many
SELECT id, name, role FROM accounts ORDER BY name_key;

-- name: UnlinkAdmins :exec
DELETE FROM identities WHERE provider <> 'password' AND account_id IN (SELECT id FROM accounts WHERE role = 'admin');

-- name: EndMCPTokens :exec
DELETE FROM mcp_tokens;

-- name: TurnMCPOff :exec
UPDATE mcp_settings SET enabled = 0;

-- name: TurnRemoteAccessOff :exec
UPDATE remote_access_config SET enabled = 0;

-- name: CloseDoors :exec
UPDATE apps SET open = 0;
