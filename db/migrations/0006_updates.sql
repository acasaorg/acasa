-- What acasad knows about new versions of acasa. There is always one row.
CREATE TABLE updates (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    server_id TEXT NOT NULL, -- decides when this server gets a new version. It never leaves the server
    look INTEGER NOT NULL DEFAULT 1 CHECK (look IN (0, 1)), -- whether to look once a day
    list BLOB, -- the last release.json that was right
    since INTEGER NOT NULL, -- when this server began to look
    looked_at INTEGER NOT NULL DEFAULT 0,
    worked_at INTEGER NOT NULL DEFAULT 0, -- when looking worked for the last time
    problem TEXT NOT NULL DEFAULT '', -- why it didn't work the last time
    asked_version TEXT NOT NULL DEFAULT '', -- found by somebody who didn't want to wait
    seen_result INTEGER NOT NULL DEFAULT 0 -- the number in the audit log of the last result that an admin has seen
) STRICT;

INSERT INTO updates (id, server_id, since) VALUES (1, hex(randomblob(16)), unixepoch() * 1000);
