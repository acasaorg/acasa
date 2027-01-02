-- name: CreateJob :exec
INSERT INTO jobs (id, kind, subject, input, state, account_id, created_at)
VALUES (?, ?, ?, ?, 'running', ?, ?);

-- name: IsSubjectBusy :one
SELECT EXISTS (SELECT 1 FROM jobs WHERE subject = ? AND state = 'running');

-- name: RestartJob :one
UPDATE jobs SET restarts = restarts + 1 WHERE id = ? RETURNING restarts;

-- name: ForgetRestarts :exec
UPDATE jobs SET restarts = 0 WHERE id = ?;

-- name: FinishJob :exec
UPDATE jobs SET state = ?, error_code = ?, step = ?, done = ?, total = ?, finished_at = ? WHERE id = ?;

-- name: ListRunningJobs :many
SELECT * FROM jobs WHERE state = 'running' ORDER BY created_at, id;

-- name: ListJobs :many
SELECT * FROM jobs ORDER BY created_at DESC, id LIMIT ?;

-- name: ListJobsBefore :many
SELECT * FROM jobs
WHERE created_at <= sqlc.arg(created_at) AND (created_at < sqlc.arg(created_at) OR id > sqlc.arg(id))
ORDER BY created_at DESC, id LIMIT sqlc.arg(max);

-- name: ListJobsOf :many
SELECT * FROM jobs WHERE account_id = ? ORDER BY created_at DESC, id LIMIT ?;

-- name: ListNewestJobs :many
SELECT * FROM jobs AS j
WHERE j.subject GLOB sqlc.arg(subjects) AND NOT EXISTS (
  SELECT 1 FROM jobs AS n
  WHERE n.subject = j.subject AND (n.created_at > j.created_at OR (n.created_at = j.created_at AND n.id > j.id))
);

-- name: DeleteOldJobs :exec
DELETE FROM jobs WHERE state <> 'running' AND created_at < ?;
