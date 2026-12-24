# Activity & Health

Status: Partial · Step 1 · Risk: Yellow · Code: internal/activity, internal/jobs, internal/live, internal/api, web

One calm timeline that shows what the server did and how it is doing.

## Rules

- One feed, not several logs.
- It shows `acasa-hostd`'s append-only audit log read-only. Nothing in the interface can change or delete an entry.
- Live data arrives through server-sent events. No polling.
- **An event carries the whole new state, never a difference.** A slow browser then gets only the newest one, and nobody waits for it.
- **A job never stays at 40% forever.** After a restart it runs again from the beginning, or is marked as interrupted. Each kind of job says which.
- Only one job at a time works on the same thing, such as one app.
- The input of a job never holds secrets, because it is saved.

## How it works

**Jobs.** Long work, such as an update or a backup, is a job in `acasa.db`: its kind, what it works on, and how it ended. Its progress is only in memory until it ends, because saving it would write to the disk several times a second. Jobs are kept for a year. A member sees their own jobs, an admin sees all.

**Live events.** `GET /api/v1/events` stays open. Its first event is `ready`, and then the app asks for everything on screen. After that, each change arrives, at most five times a second. When the connection breaks, or more than 500 changes wait for a slow reader, the app gets `ready` again and asks again. So a missed event can't leave something wrong on the screen. The stream ends at most 15 seconds after the person is signed out.

**The timeline** (`internal/activity`, `GET /api/v1/activity`) combines `acasa-hostd`'s append-only audit log (admins only, read-only) with jobs into one reverse-chronological feed. Members see only their own jobs. When `acasa-hostd` is unreachable, jobs still appear and `audit_unavailable` tells admins. Future system events (app updates, snapshots, test restores of backups, scrubs and device pairings) join on the same feed.

A rollback of acasa itself is a new entry in the audit log, because that log is never restored. So an older version must accept entries that a newer one wrote. See [root-boundary.md](root-boundary.md) and [self-update.md](self-update.md).

## When it fails

- **`acasad` stops in the middle of a job:** see the rules. After a power cut, the last known progress is missing, but not the job.
- **The end of a job can't be saved,** for example on a full disk: open tabs still show it, but after a restart the job counts as interrupted or runs again.
- **`acasad` missed something while it was stopped:** the audit log belongs to `acasa-hostd`, so its entries are still there.

## Why this way

People want one place that answers "what happened?". Separate logs for updates, backups and disks were rejected, because the user would have to know where to look.

## Tests

- `internal/activity`: combining audit entries and jobs, role isolation (members never see audit entries), graceful degradation when `acasa-hostd` is unreachable, unknown actions from newer versions, and damaged audit lines.
- `internal/api/activity_test.go`: admin and member access on `GET /api/v1/activity` and limit bounds.
- `internal/jobs`: stopping in the middle, the state after a power cut, a new version that no longer knows a kind of job, a job that crashes, and two jobs for the same app.
- `internal/live`: somebody who doesn't read, and who sees what.
- `internal/api/jobs_test.go`: two tabs show the same progress, a tab that connects again, and signing out.

## Not yet

The timeline screen in `web/`, and the first kind of job. Both come with the features that need them.
