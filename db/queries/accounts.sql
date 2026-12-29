-- name: CreateAccount :exec
INSERT INTO accounts (id, name, name_key, role, must_change_password, created_at)
VALUES (?, ?, ?, ?, ?, ?);

-- name: GetAccount :one
SELECT * FROM accounts WHERE id = ?;

-- name: GetAccountByName :one
SELECT * FROM accounts WHERE name_key = ?;

-- name: ListAccounts :many
SELECT * FROM accounts ORDER BY name_key;

-- name: RenameAccount :execrows
UPDATE accounts SET name = ?, name_key = ? WHERE id = ?;

-- name: SetMustChangePassword :exec
UPDATE accounts SET must_change_password = ? WHERE id = ?;

-- name: DeleteAccount :execrows
DELETE FROM accounts WHERE id = ?;

-- name: GetPassword :one
SELECT secret, created_at FROM identities WHERE provider = 'password' AND subject = ?;

-- name: SetPasswordHash :exec
INSERT INTO identities (provider, subject, account_id, secret, created_at)
VALUES ('password', sqlc.arg(account_id), sqlc.arg(account_id), sqlc.arg(secret), sqlc.arg(created_at))
ON CONFLICT (provider, subject) DO UPDATE SET secret = excluded.secret, created_at = excluded.created_at;

-- name: DeletePasswordHash :exec
DELETE FROM identities WHERE provider = 'password' AND subject = ?;

-- name: CreateSession :exec
INSERT INTO sessions (id, token_hash, account_id, client, created_at, last_used_at, provider, subject)
VALUES (?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetSessionByToken :one
SELECT sqlc.embed(sessions), sqlc.embed(accounts)
FROM sessions JOIN accounts ON accounts.id = sessions.account_id
WHERE token_hash = ? AND last_used_at > sqlc.arg(used_after) AND sessions.created_at > sqlc.arg(created_after);

-- name: ListSessions :many
SELECT * FROM sessions WHERE account_id = ? AND last_used_at > sqlc.arg(used_after) AND created_at > sqlc.arg(created_after)
ORDER BY last_used_at DESC, id;

-- name: TouchSession :exec
UPDATE sessions SET last_used_at = ? WHERE id = ?;

-- name: DeleteSession :execrows
DELETE FROM sessions WHERE id = ? AND account_id = ?;

-- name: DeleteSessionByToken :exec
DELETE FROM sessions WHERE token_hash = ?;

-- name: DeleteSessionsExcept :exec
DELETE FROM sessions WHERE account_id = ? AND id <> sqlc.arg(keep);

-- name: DeleteAccountDevices :exec
DELETE FROM devices WHERE account_id = ?;

-- name: DeleteAccountPairingSessions :exec
DELETE FROM pairing_sessions WHERE account_id = ?;

-- name: DeleteOldSessions :exec
DELETE FROM sessions WHERE last_used_at <= sqlc.arg(used_before) OR created_at <= sqlc.arg(created_before);

-- name: ListNetworkProviders :many
SELECT * FROM network_providers ORDER BY provider;

-- name: GetNetworkProvider :one
SELECT * FROM network_providers WHERE provider = ?;

-- name: SetNetworkProvider :exec
INSERT INTO network_providers (provider, enabled, new_people, realm) VALUES (?, ?, ?, ?)
ON CONFLICT (provider) DO UPDATE SET enabled = excluded.enabled, new_people = excluded.new_people, realm = excluded.realm;

-- name: DeleteProviderSessions :exec
DELETE FROM sessions WHERE provider = ?;

-- name: CountCollidingIdentities :one
SELECT count(*) FROM identities AS old JOIN identities AS new
    ON new.provider = old.provider AND new.subject = CAST(sqlc.arg(new_realm) || substr(old.subject, length(sqlc.arg(old_realm)) + 1) AS TEXT)
WHERE old.provider = sqlc.arg(provider) AND substr(old.subject, 1, length(sqlc.arg(old_realm)) + 1) = sqlc.arg(old_realm) || ' ';

-- name: MoveIdentities :exec
UPDATE identities SET subject = CAST(sqlc.arg(new_realm) || substr(subject, length(sqlc.arg(old_realm)) + 1) AS TEXT)
WHERE provider = sqlc.arg(provider) AND substr(subject, 1, length(sqlc.arg(old_realm)) + 1) = sqlc.arg(old_realm) || ' ';

-- name: MoveRefused :exec
INSERT INTO network_visitors (provider, subject, refused, kind, must_match, shown_name, shown_email, created_at)
SELECT old.provider, CAST(sqlc.arg(new_realm) || substr(old.subject, length(sqlc.arg(old_realm)) + 1) AS TEXT),
    1, old.kind, old.must_match, old.shown_name, old.shown_email, old.created_at
FROM network_visitors AS old
WHERE old.provider = sqlc.arg(provider) AND old.refused = 1
    AND substr(old.subject, 1, length(sqlc.arg(old_realm)) + 1) = sqlc.arg(old_realm) || ' '
ON CONFLICT (provider, subject) DO UPDATE SET refused = 1;

-- name: DeleteVisitorsOf :exec
DELETE FROM network_visitors
WHERE provider = sqlc.arg(provider) AND substr(subject, 1, length(sqlc.arg(realm)) + 1) = sqlc.arg(realm) || ' ';

-- name: DeleteWaiting :exec
DELETE FROM network_visitors WHERE provider = ? AND refused = 0;

-- name: GetNetworkIdentity :one
SELECT sqlc.embed(identities), sqlc.embed(accounts)
FROM identities JOIN accounts ON accounts.id = identities.account_id
WHERE identities.provider = ? AND identities.subject = ? AND identities.provider <> 'password';

-- name: ListNetworkIdentities :many
SELECT * FROM identities WHERE account_id = ? AND provider <> 'password' ORDER BY provider, created_at, subject;

-- name: LinkIdentity :exec
INSERT INTO identities (provider, subject, account_id, secret, kind, must_match, shown_name, shown_email, created_at)
VALUES (?, ?, ?, '', ?, ?, ?, ?, ?)
ON CONFLICT (provider, subject) DO UPDATE SET account_id = excluded.account_id, kind = excluded.kind, must_match = excluded.must_match,
    shown_name = excluded.shown_name, shown_email = excluded.shown_email, created_at = excluded.created_at;

-- name: UnlinkIdentity :execrows
DELETE FROM identities WHERE provider = ? AND subject = ? AND account_id = ? AND provider <> 'password';

-- name: UnlinkAll :exec
DELETE FROM identities WHERE account_id = ? AND provider <> 'password';

-- name: CountUsableIdentities :one
SELECT count(*) FROM identities JOIN network_providers ON network_providers.provider = identities.provider
WHERE identities.account_id = ? AND network_providers.enabled = 1
    AND substr(identities.subject, 1, length(network_providers.realm) + 1) = network_providers.realm || ' '
    AND NOT EXISTS (
        SELECT 1 FROM network_visitors AS refused_one
        WHERE refused_one.provider = identities.provider AND refused_one.subject = identities.subject AND refused_one.refused = 1
    );

-- name: DeleteSessionsBeyond :exec
DELETE FROM sessions WHERE sessions.provider = sqlc.arg(provider) AND sessions.subject = sqlc.arg(subject) AND sessions.id NOT IN (
    SELECT newest.id FROM sessions AS newest
    WHERE newest.provider = sqlc.arg(provider) AND newest.subject = sqlc.arg(subject)
    ORDER BY newest.last_used_at DESC, newest.created_at DESC LIMIT sqlc.arg(keep)
);

-- name: DeleteIdentitySessions :exec
DELETE FROM sessions WHERE provider = ? AND subject = ?;

-- name: GetVisitor :one
SELECT * FROM network_visitors WHERE provider = ? AND subject = ?;

-- name: ListVisitors :many
SELECT sqlc.embed(network_visitors), COALESCE(identities.account_id, '') AS linked_to
FROM network_visitors LEFT JOIN identities
    ON identities.provider = network_visitors.provider AND identities.subject = network_visitors.subject
ORDER BY network_visitors.refused, network_visitors.created_at, network_visitors.provider, network_visitors.subject;

-- name: GetVisitorAndLink :one
SELECT sqlc.embed(network_visitors), COALESCE(identities.account_id, '') AS linked_to
FROM network_visitors LEFT JOIN identities
    ON identities.provider = network_visitors.provider AND identities.subject = network_visitors.subject
WHERE network_visitors.provider = ? AND network_visitors.subject = ?;

-- name: CountWaiting :one
SELECT count(*) FROM network_visitors WHERE refused = 0;

-- name: SaveVisitor :exec
INSERT INTO network_visitors (provider, subject, refused, kind, must_match, shown_name, shown_email, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (provider, subject) DO UPDATE SET refused = excluded.refused, must_match = excluded.must_match,
    shown_name = excluded.shown_name, shown_email = excluded.shown_email;

-- name: DeleteVisitor :execrows
DELETE FROM network_visitors WHERE provider = ? AND subject = ?;
