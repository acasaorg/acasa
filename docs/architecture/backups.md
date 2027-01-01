# Backups

Status: Partial · Step 4 · Risk: Red · Code: internal/backup, internal/platform/restic.go, tools/restic

Encrypted copies of apps, files and acasa itself, and a way back to a working server from nothing but the recovery key.

**Working today, for acasa's own data only, and only as a Go package:** make a backup in a local folder, test it, check the whole folder, and read a backup into a new file. No command or timer starts it, and restic isn't in a release yet. `GET /api/v1/backups/status`, the home page and `/settings/backups` always say that backups aren't set up. That comes together with a restore into the running server. The [agreed design](../design/2026-12-25-backup-and-restore.md) has the whole plan and the reasons.

## Rules

- A backup that was never read back doesn't count as one.
- acasa's own database is always included. **The admin credentials of `acasa-hostd` and the recovery key never are.**
- **An empty folder is an error, except in `Create`.** The disk is probably not connected.
- **restic never runs with root rights,** and only `internal/platform` starts it. Never `restic restore`: a prepared backup decides there where a file goes.
- The recovery key is never an argument, an environment variable, or in a log or an error.
- No program with root rights opens `acasa.db`, neither the live one nor one from a backup.
- **No code deletes a backup.** Only what a stopped restic left is removed: files that are half written and older than a day.
- A new file in `hostd/state` has to say whether it belongs in a backup. A test fails until it does.
- The recovery key is shown at setup, and the user must confirm that it was saved.
- Restoring to a brand-new server is a main feature with its own test, not an afterthought.
- A restore needs step-up verification. See [root-boundary.md](root-boundary.md).
- Deleting backups is never possible through [MCP](mcp.md).

## How it works

One set is `acasa.db`, `audit.jsonl` (only to read, never put back) and `set.json` with their sizes and SHA-256.

**Make** a backup:

1. Look at the folder, the key, and whether the ID is the one from before.
2. Hold the lock of `install`, `update` and `uninstall`, refuse when an update is open, and gather the set in `/var/lib/acasa/backup/work`. `acasad --send-copy` runs as its own user and writes the copy to its output. The lock is free again after that.
3. `restic backup`, then flush the disk and ask Linux to forget the files.
4. **Test:** read each file back and compare it with `set.json`. `acasad --prepare-copy` brings the database up to date, checks it, and compares its tables with the migrations, because a trigger from somebody else would run with acasa's own changes.
5. Only now `Make` returns without an error, and `work` is deleted.

**Test** and **Fetch** do step 4 with any backup. Fetch also leaves the prepared database in a new file. In it, all sessions have ended, running jobs are interrupted, and admins have no links to [remote access providers](network-identity.md).

**CheckAll** reads the whole folder with `restic check --read-data`.

**restic's unit** has root's number but no capabilities, no network and 512 MB. Its "/" is an empty folder: it sees only itself, the backup folder, the set and a few empty folders that systemd makes. It can change the backup folder only while it makes a backup. In tests without root rights it runs directly.

**The folder** and everything above it must belong to root, without links, and nobody else may write there. Inside, only files and folders are accepted. A disk with exFAT that is connected for one user is refused.

`make restic` builds restic from its source, at the version in `tools/restic/go.mod`.

## When it fails

| Failure | What happens |
| --- | --- |
| Power cut, or restic is stopped | restic writes the entry last, so half a backup isn't in the list. The next run removes its old lock |
| A disk is full | 128 MB always stay free. The backup fails, and the older ones stay |
| The folder is damaged, or a prepared one | `ErrDamaged`. Nothing changes on the server |
| The key is wrong | `ErrWrongKey`. When restic's own files for the key have changed, it is `ErrDamaged` |
| A newer acasa made it | `ErrNewer`. Its database or format decides, not the name of the version |
| The recovery key is lost with the server | Nobody can read the backup |
| Somebody puts an older state of the folder back | acasa can't notice |

## Limits

- After a power cut, restic waits up to 30 minutes when another program has the process number of its old lock by chance.
- The list also has backups that failed their test. Only the test says which one is good.

## Tests

- `internal/backup` uses the real restic: each file in the folder changed, shortened and missing, prepared sets, pipes and links, a wrong and a damaged key, a missing disk, and a stop at 12 moments, and a disk that loses what was just written.
- `internal/backup/dbcopy`: copies while acasad writes, databases of every older version, newer, damaged and prepared ones.
- `test/vm` `TestBackup`: the limits of restic as root, the key in the list of processes and the log, power cuts, both disks full, a disk that is gone, and acasa running on a database from a backup.

Step 4 is done when a wiped VM returns to its previous state from a restic backup, using only the recovery key.

## Not yet

- **The list of Linux users,** `hostd/state/linux-users.json`. Nothing writes it yet. Before something does, it has to be in the backup, or restored files belong to nobody.
- Commands, the timer, keeping the recovery key, and the weekly check.
- **A restore into the running server,** with a way back for 30 days.
- Apps and people's files: run the dump hook, snapshot or stop, back up, start again. Every month, restore one random app into a temporary folder and check it.
- SFTP, S3 and another acasa server. Alerts. Rules for old backups.
