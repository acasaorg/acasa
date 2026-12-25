# Activity & Health

Status: Partial · Step 1 · Risk: Yellow · Code: internal/jobs, internal/live, internal/api, web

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

The first kind of job is `update-acasa`, see [self-update.md](self-update.md). It runs again after a restart, because the restart is a part of it.

**Live events.** `GET /api/v1/events` stays open. Its first event is `ready`, and then the app asks for everything on screen. After that, each change arrives, at most five times a second. When the connection breaks, or more than 500 changes wait for a slow reader, the app gets `ready` again and asks again. So a missed event can't leave something wrong on the screen. `updating` says that acasa is about to be replaced, and everybody hears it. The stream ends at most 15 seconds after the person is signed out.

**The timeline** combines the audit log with system events: app updates, snapshots, test restores of backups, scrubs and device pairings.

A rollback of acasa itself is a new entry in the audit log, because that log is never restored. So an older version must accept entries that a newer one wrote. See [root-boundary.md](root-boundary.md) and [self-update.md](self-update.md).

## When it fails

- **`acasad` stops in the middle of a job:** see the rules. After a power cut, the last known progress is missing, but not the job.
- **The end of a job can't be saved,** for example on a full disk: open tabs still show it, but after a restart the job counts as interrupted or runs again.
- **`acasad` missed something while it was stopped:** the audit log belongs to `acasa-hostd`, so its entries are still there.

## Why this way

People want one place that answers "what happened?". Separate logs for updates, backups and disks were rejected, because the user would have to know where to look.

## Tests

- `internal/jobs`: stopping in the middle, the state after a power cut, a new version that no longer knows a kind of job, a job that crashes, and two jobs for the same app.
- `internal/live`: somebody who doesn't read, and who sees what.
- `internal/api/jobs_test.go`: two tabs show the same progress, a tab that connects again, and signing out.

## Not yet

The timeline itself.
