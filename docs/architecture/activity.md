# Activity & Health

Status: Planned · Step 1 · Risk: Green · Code: internal/jobs, web

One calm timeline that shows what the server did and how it is doing.

## Rules

- One feed, not several logs.
- It shows `acasa-hostd`'s append-only audit log read-only. Nothing in the interface can change or delete an entry.
- Live data arrives through server-sent events. No polling.

## How it works

The timeline combines the audit log with system events: app updates, snapshots, test restores of backups, scrubs and device pairings.

A rollback of acasa itself is a new entry in the audit log, because that log is never restored. So an older version must accept entries that a newer one wrote. See [root-boundary.md](root-boundary.md) and [self-update.md](self-update.md).

## When it fails

- **`acasad` missed something while it was stopped:** the audit log belongs to `acasa-hostd`, so its entries are still there.

## Why this way

People want one place that answers "what happened?". Separate logs for updates, backups and disks were rejected, because the user would have to know where to look.

## Tests

None yet. They are written with the feature.

## Not yet

Everything.
