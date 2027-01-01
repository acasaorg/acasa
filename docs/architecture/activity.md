# Activity & Health

Status: Partial · Step 1 · Risk: Yellow · Code: internal/activity, internal/jobs, internal/live, internal/api, web/src/features/activity, web/src/features/live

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

**Live events.** `GET /api/v1/events` stays open. Its first event is `ready`, and then the app asks for everything on screen. The newest numbers of the server follow at once, without waiting for the next measurement. After that, each change arrives, at most five times a second. When the connection breaks, or more than 500 changes wait for a slow reader, the app gets `ready` again and asks again. So a missed event can't leave something wrong on the screen. `updating` says that acasa is about to be replaced, and everybody hears it. The stream ends at most 15 seconds after the person is signed out.

**The timeline** combines the audit log with system events: app updates, snapshots, test restores of backups, scrubs and device pairings. The page "Activity" and `GET /api/v1/activity` show it to admins. `internal/activity` reads both sources whenever somebody asks, and keeps no copy.

- **An entry of the timeline is one thing that happened.** The audit log has two entries for a change, its start and its end. Here they have one ID, and the newest counts.
- **A page begins where the one before ended,** in each source by itself. So nothing is missing or shown twice when entries arrive meanwhile, or when the clock of the server jumps. The numbers in the audit log decide what is new, not the time.
- `acasad` hears about new changes through `WatchAuditEntries` and passes them on as `activity` events. After a break it sends one without an entry. Open pages then forget what they heard live, because the end of a change may be missing there, and ask again.
- **Long logs:** `acasa-hostd` remembers where each entry is in the file, so a page never reads all of it. It cuts long texts, so that a page always fits into one answer.
- **Text in an entry is never trusted.** The page leaves out characters that nobody sees or that turn the text around, and cuts what is too long. An action or result that it doesn't know appears by its technical name, below a general text.
- **A member doesn't see the timeline.** Their own jobs are in `GET /api/v1/jobs`. A page for them comes with the first job that a member can start.
- An [alert](notifications.md) asks a person to do something, and can be read and deleted. It isn't in the timeline.
- The page isn't in the navigation, which is full on a phone of 320 px. The home page links to it, and the search finds it.

A rollback of acasa itself is a new entry in the audit log, because that log is never restored. So an older version must accept entries that a newer one wrote. See [root-boundary.md](root-boundary.md) and [self-update.md](self-update.md).

## When it fails

- **`acasad` stops in the middle of a job:** see the rules. After a power cut, the last known progress is missing, but not the job.
- **The end of a job can't be saved,** for example on a full disk: open tabs still show it, but after a restart the job counts as interrupted or runs again.
- **`acasa-hostd` doesn't answer:** the page shows the jobs, and says that the changes are missing. An older page fails instead, because nobody would notice a gap in the middle.
- **Lines of the audit log are damaged:** the page says how many, and shows the rest. Numbers only grow, so `acasa-hostd` keeps the longest row of lines whose numbers do. The others count as damaged too.
- **Somebody tries many wrong passwords:** `acasa-hostd` records at most 100 refusals in 24 hours. The page says below the last one that others may be missing.
- **The end of an update can't be written,** for example on a full disk: `acasa-hostd` tries again with each page, without reading the whole log each time.
- **`acasad` missed something while it was stopped:** the audit log belongs to `acasa-hostd`, so its entries are still there.

## Why this way

People want one place that answers "what happened?". Separate logs for updates, backups and disks were rejected, because the user would have to know where to look.

## Tests

- `internal/jobs`: stopping in the middle, the state after a power cut, a new version that no longer knows a kind of job, a job that crashes, and two jobs for the same app.
- `internal/live`: somebody who doesn't read, and who sees what.
- `internal/activity`: both sources in order for every size of page, a clock that jumps, 1300 entries, a missing `acasa-hostd`, and a new connection.
- `internal/hostd`: 100,000 entries, a log that somebody else changes, wrong numbers, half a line, and a full disk.
- `web/src/features/live/live.test.ts` and `timeline.test.ts`: a change whose end nobody heard, and a clock that goes back.
- `internal/api/activity_test.go`: who may see it, also live.
- `web/e2e/activity.spec.ts`: the page on a laptop and at 320 px, hostile texts, and entries of a newer version.
- `TestActivity` in a virtual machine: a power cut, a change while a page is open, `acasa-hostd` stopped, and a very long log.
- `internal/api/jobs_test.go`: two tabs show the same progress, a tab that connects again, and signing out.

## Not yet

How the server is doing, beyond the numbers on the home page: `acasa doctor` knows it, and no page shows it. A filter and a search in the timeline.
