# Backups

Status: Planned · Step 4 · Risk: Red · Code: internal/backup

Encrypted copies of apps, files and acasa itself, and a way back to a working server from nothing but the recovery key.

## Rules

- A backup that was never restored does not count as working.
- acasa's own database and settings are always included.
- The recovery key is shown at setup, and the user must confirm that it was saved.
- Restoring to a brand-new server is a main feature with its own test, not an afterthought.
- A restore needs step-up verification. See [root-boundary.md](root-boundary.md).
- Deleting backups is never possible through [MCP](mcp.md).

## How it works

- **Tool and places:** restic, encrypted, to a local disk, SFTP, S3 or another acasa server. The binary is bundled and driven through its JSON output.
- **Per app:** run the dump hook, snapshot or stop, back up, start again. The hook comes from the app's `hooks.yaml`, for example to dump a database.
- **acasa's own database** is copied with `VACUUM INTO`. See [database.md](database.md).
- **Every month,** restore one random app into a temporary folder and check it.

## When it fails

- **The monthly test restore fails:** the user gets an alert, because this backup can't be trusted.
- **The server is lost:** install acasa on a new one and restore with the recovery key.
- **The recovery key is lost too:** the backup can't be read. That is why setup insists on saving it.

## Why this way

restic is mature and its format is stable. Confidence is high. Change it if restore tests fail. No alternative was recorded.

## Tests

Step 4 is done when a wiped VM returns to its previous state from a restic backup, using only the recovery key.

## Not yet

**Open question for step 4:** what happens to the admin credentials in `acasa-hostd`. A restore that brings back credentials could be used to get around the [proof](root-boundary.md). So either `acasa-hostd` reads and checks the backup itself, or the owner claims the new server again.

The [proposed design](../design/2026-12-25-backup-and-restore.md) for acasa's own data chooses the second way.

Everything.
