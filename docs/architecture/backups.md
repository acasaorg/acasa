# Backups

Status: Partial · Step 4 · Risk: Red · Code: internal/backup, internal/platform/restic.go, cmd/acasa/backup.go, cmd/acasa/restore.go, internal/installer/restore.go, tools/restic

Encrypted copies of apps, files and acasa itself, and a way back to a working server from nothing but the recovery key.

**Working today:** `sudo acasa backup setup`, `run`, `status` and `key`, a backup every night that is read back, a check of the whole folder every week, an alert when that doesn't work, and `sudo acasa restore` with a way back for 30 days. A backup has acasa's own data and the apps with their data. A restore brings both back. **People's files aren't in a backup yet.** The reasons are in the design notes for [acasa's own data](../design/2026-12-25-backup-and-restore.md) and for [the apps](../design/2027-01-02-backup-with-apps.md).

## Rules

- A backup that was never read back doesn't count as one.
- acasa's own database is always included. **The admin credentials of `acasa-hostd` and the recovery key never are.**
- **An empty folder is an error, except in `Create`.** The disk is probably not connected.
- **restic never runs with root rights,** and only `internal/platform` starts it. Never `restic restore`: a prepared backup decides there where a file goes.
- The recovery key is never an argument, an environment variable, or in a log or an error.
- No program with root rights opens `acasa.db` as a database, neither the live one nor one from a backup. `--undo` reads the bytes of the one from before, after it has made sure that it is a normal file, and gives them to `acasad`.
- **No code deletes a backup.** Only what a stopped restic left is removed: files that are half written and older than a day.
- A new file in `hostd/state` has to say whether it belongs in a backup. A test fails until it does.
- The recovery key is shown at setup, and the user must confirm that it was saved.
- Restoring to a brand-new server is a main feature with its own test, not an afterthought.
- A restore needs step-up verification. See [root-boundary.md](root-boundary.md).
- Deleting backups is never possible through [MCP](mcp.md).

## How it works

One set is `acasa.db`, `audit.jsonl` (only to read, never put back), `catalogue-seen.json` (which versions of apps are blocked), `app-<id>.tar` for each app, and `set.json` with their sizes and SHA-256. For each app, `set.json` also has the version, its port on `127.0.0.1`, and whether it ran, was stopped, or was uninstalled with its data kept.

**Make** a backup:

1. Look at the folder, the key, and whether the ID is the one from before.
2. Hold the lock of `install`, `update` and `uninstall`, refuse when an update is open, and gather the set in `/var/lib/acasa/backup/work`. `acasad --send-copy` runs as its own user and writes the copy to its output. Then `acasa-hostd` stops one app after the other for some seconds and [packs it](apps.md) with `PackApp`. The lock is free again after that.
3. `restic backup`, then flush the disk and ask Linux to forget the files.
4. **Test:** read each file back and compare it with `set.json`. The files of apps are only read, not written to the disk. `acasad --prepare-copy` brings the database up to date, checks it, and compares its tables with the migrations, because a trigger from somebody else would run with acasa's own changes.
5. Only now `Make` returns without an error, and `work` is deleted.

**Test** and **Fetch** do step 4 with any backup. Fetch also leaves the prepared database in a new file. In it, all sessions have ended, running jobs are interrupted, admins have no links to [remote access providers](network-identity.md), and [MCP](mcp.md) is off and has no tokens, or one that was revoked would work again. The door of each app is closed until `acasa-hostd` says that the app runs. [Remote access](remote-access.md) is off, because no backup has the identity of the server in its network.

**What a restore would refuse isn't a backup.** The command reads the names in each tar file as a restore does, and an app that fails counts as missing today, and not after the fire.

**An app that can't be packed doesn't stop the backup.** It is missing in the set, with a code for the reason, and the alert names the command that says which app it is. An app that is being changed gets ten minutes. An app whose installation never finished isn't in a backup.

**CheckAll** reads the whole folder with `restic check --read-data`.

**restic's unit** has root's number but no capabilities, no network and 512 MB. Its "/" is an empty folder: it sees only itself, the backup folder, the set and a few empty folders that systemd makes. It can change the backup folder only while it makes a backup. In tests without root rights it runs directly.

**The folder** and everything above it must belong to root, without links, and nobody else may write there. Inside, only files and folders are accepted. A disk with exFAT that is connected for one user is refused.

`make restic` builds restic from its source, at the version in `tools/restic/go.mod`. It is in every release as `bin/acasa-restic`.

**`acasa backup setup --folder <folder>`** shows the recovery key, and makes nothing before two of its groups were typed in. A folder that has backups already needs its own key. It warns when the folder is on the same disk as acasa. It makes only the last part of the path: if more is missing, the disk probably is. The folder, its ID and the key are in `backup/place.json`, and the ones from before in `backup/place-<id>.json`, all only for root.

**Every night** at 3, or after the next start, `acasa-backup.timer` runs `acasa backup run`. Once a week, this also runs CheckAll and tests one older backup. Which backups passed is in `backup/history-<id>.json`.

**How it went** is in `hostd/backup-status.json`, without the folder or anything secret. `acasa-hostd` passes it on with `GetBackupStatus`, because `acasad` may not look into the backups. The page shows it, and [an alert](notifications.md) comes when a backup fails, and a critical one when none was good for two days. A server that was off has two hours to catch up.

**`acasa restore`** takes a backup from the folder that is set up, or with `--folder` from any other, with its key:

1. It lists the backups, and reads the chosen one as Test does, into `updater/incoming`. Nothing has changed yet.
2. It says which accounts come back and disappear, which apps come back, stay as they are, or are missing in the backup, who can be admin afterwards, and whether backups go to another folder from then on. Then it asks, and waits ten minutes at most, because nothing else may change acasa meanwhile, not even the nightly backup.
3. It unpacks one app after the other into `apps/.acasa-restore-<id>`, and gives it to `acasa-hostd` with `ExpectApp`. When one can't come back, it says why and asks once more.
4. It opens the journal of the updater, so from now on `acasa-hostd` changes no admin. `acasa-updater` [puts the data in place](../design/2027-01-02-restore-in-the-updater.md), or brings everything back. The updater finishes also when the terminal is gone. So the command shows the setup code before that.
5. `acasa-hostd` [brings the apps back](apps.md) by itself, as soon as acasa works with the restored data. The command only watches. If the restore didn't work, `acasa-hostd` deletes what was unpacked.

**Unpacking** trusts nothing, because whoever has the recovery key can write a backup. The command reads the names in the file first: nothing outside, nothing twice, no device, no setuid, and each folder before what is in it, so nothing can go through a link. Then `tar` runs in a unit of its own, without network or devices, and can write to one new folder. What `acasa-hostd` accepts of it is in [apps.md](apps.md).

**An app that is on this server already stays as it is.** A restore never replaces its data.

**While an app is still coming back, new backups are without it.** It counts as missing, so the alert comes, and a restore of such a backup names it. Another restore has to wait until `acasa-hostd` has seen how the last one ended, which takes seconds. The updater keeps that in `restore-result.json`, which no later update replaces.

| The admins of this server | Afterwards |
| --- | --- |
| One of them is an admin in the backup, too | They stay, with today's passwords |
| There is none yet, or none is in the backup | The server waits for its owner. The command prints a setup code and the names of the restored admins. Whoever enters the code with one of these names gets that account. If the code is lost, `sudo acasa admin reset` makes a new one |

**`acasa restore --undo`** does the same with the data from before, in `backup/before-restore`. The apps that came with the restore stay, because somebody may have worked in them. An admin can delete them in the store. If the restore took the admins away, they come back, unless their credentials were damaged then. It can be undone, too. After 30 days, the nightly backup deletes that data. A server without nightly backups keeps it.

A server that was restored from another folder makes its own backups there from then on.

## When it fails

| Failure | What happens |
| --- | --- |
| Power cut, or restic is stopped | restic writes the entry last, so half a backup isn't in the list. The next run removes its old lock |
| The backup disk is full | 128 MB always stay free, also while restic writes. The backup fails, and the older ones stay |
| The server has no space to pack an app | The backup is made without this app, and the alert comes |
| `acasa-hostd` doesn't answer | The backup has no apps, and the alert comes |
| The folder is damaged, or a prepared one | `ErrDamaged`. Nothing changes on the server |
| The key is wrong | `ErrWrongKey`. When restic's own files for the key have changed, it is `ErrDamaged` |
| A newer acasa made it | `ErrNewer`. Its database or format decides, not the name of the version |
| The disk isn't connected | The backup fails, nothing is written into the empty folder, and the alert comes |
| The command is killed, or the power goes | The report stays as it was. After two days without a good backup, the alert comes |
| acasa doesn't work with the restored data, or the power goes | The data from before is back, with its admins or its setup code |
| There is no Docker, no internet or no list of apps after a restore | The app waits, and the store says so. `acasa-hostd` goes on trying, also after a restart |
| The files of an app aren't those in the list, or somebody prepared its files | The command names it and asks whether to go on without it. A version that was blocked before the backup comes back with its data, but doesn't start |
| The disk fills up while unpacking | Nothing has changed, and what was unpacked is deleted |
| The recovery key is lost with the server | Nobody can read the backup |
| Somebody puts an older state of the folder back | acasa can't notice |

## Limits

- **A restore doesn't get rid of somebody who controls `acasad`.** The database is prepared with its rights and in its folder while the live one runs, so that program could change the result. The admin credentials in `acasa-hostd` stay safe. After a break-in, install acasa on a new system and restore there.
- A file with more than about 50,000 holes, such as some disk images, can't be read back with Go's `archive/tar`. Its app counts as missing.
- An app whose image was deleted from its registry waits for ever after a restore. Its data is in `apps/<id>`, but acasa can't start it.
- After a power cut, restic waits up to 30 minutes when another program has the process number of its old lock by chance.
- After a restore, an admin from the backup who isn't one now can't sign in, and can't get an admin password yet.
- The list also has backups that failed their test. Only the test says which one is good.

## Tests

- `internal/backup` uses the real restic: each file in the folder changed, shortened and missing, prepared sets, pipes and links, a wrong and a damaged key, a missing disk, and a stop at 12 moments, and a disk that loses what was just written.
- `internal/backup/apps_test.go` and `internal/hostd/apps_pack_test.go`: an app that is busy, missing or doesn't start again, a power cut while it is stopped, and sets with prepared apps.
- `internal/backup/unpack_test.go` and `internal/hostd/apps_restore_test.go`: names and folders that somebody prepared, a restore that went back, Docker and the internet away, and a port that is taken.
- `internal/backup/dbcopy`: copies while acasad writes, databases of every older version, newer, damaged and prepared ones.
- `test/vm` `TestBackup`: the limits of restic as root, the key in the list of processes and the log, power cuts, both disks full, a disk that is gone, and acasa running on a database from a backup.
- `internal/updates/restore_test.go`: a stop after every change to the disk, and another one during the repair.
- `test/vm` `TestRestore`: a server that is lost completely comes back with the disk and the key, the wrong backup is undone, an `acasad` that fails on the restored data, and power cuts.

Step 4 is done when a wiped VM returns to its previous state from a restic backup, using only the recovery key.

## Not yet

- **The list of Linux users,** `hostd/state/linux-users.json`. Nothing writes it yet. Before something does, it has to be in the backup, or restored files belong to nobody.
- People's files. Every month, restore one random app into a temporary folder and check it.
- SFTP, S3 and another acasa server. Rules for old backups.
