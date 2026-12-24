-- Long work, such as an update of an app or a backup.
CREATE TABLE jobs (
    id TEXT PRIMARY KEY, -- 26 random characters
    kind TEXT NOT NULL, -- which code runs it
    subject TEXT NOT NULL, -- what it works on, such as an app. Only one job at a time runs for it
    input TEXT NOT NULL, -- JSON, never with secrets
    state TEXT NOT NULL CHECK (state IN ('running', 'done', 'failed', 'interrupted')),
    error_code TEXT NOT NULL DEFAULT '', -- only for 'failed'
    step TEXT NOT NULL DEFAULT '', -- what it did last
    done INTEGER NOT NULL DEFAULT 0,
    total INTEGER NOT NULL DEFAULT 0, -- 0 when nobody knows
    restarts INTEGER NOT NULL DEFAULT 0, -- how often it began again
    account_id TEXT REFERENCES accounts (id) ON DELETE SET NULL, -- who started it. NULL is acasa itself
    created_at INTEGER NOT NULL,
    finished_at INTEGER
) STRICT;

CREATE UNIQUE INDEX jobs_running ON jobs (subject) WHERE state = 'running';
CREATE INDEX jobs_created ON jobs (created_at);
