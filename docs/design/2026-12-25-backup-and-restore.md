# Backup and restore of acasa itself

Status: agreed · 25 December 2026 · Red · Built: everything but the screens, see [backups.md](../architecture/backups.md)

## Problem

How does acasa's own data come back after a mistake, a broken disk or a lost server, with nothing but the backup and the recovery key? And how does nobody use a restore to become an admin?

**In this version:** acasa's own data, one local folder such as a USB disk, a test restore after every backup, and a restore in the terminal. **Not yet:** screens, apps, people's files, remote places, and deleting old backups.

## In the terminal

| Command, always with `sudo` | What it does |
| --- | --- |
| `acasa backup setup --folder <folder>` | Shows the recovery key, asks for a part of it, makes the first backup and tests it |
| `acasa backup run` | Makes a backup now. A timer does it every night |
| `acasa backup status` | The last backup that passed its test, and what went wrong since |
| `acasa backup key` | Shows the recovery key again |
| `acasa restore [--folder <folder>]` | Lists the backups, says what will change, asks, and restores |
| `acasa restore --undo` | Brings back the data from before the last restore |

Root in the terminal counts as proof, as for `ResetAdmins`. A restore from the web interface will be a [plan](2026-12-24-admin-proof.md) with the password of a current admin.

## Which program does what

| Part | Rights |
| --- | --- |
| `acasa-backup.service`, started by `acasa-backup.timer` | Runs `acasa backup run` as root, without network and with few capabilities. It may start a program as the user `acasa`. systemd doesn't limit its folders, because the backups can be anywhere |
| `acasad --send-copy` | The user `acasa`. Copies its database with `VACUUM INTO` and writes the copy to its output. So no root program opens a file in `core` |
| `acasad --prepare-copy` | The same user. Gets the database from a backup, updates its tables, checks and cleans it, and sends it back with a list of its accounts |
| restic | Root's user number, but **no root rights** (no capabilities), no network, a memory limit, and only the backup folder. While restoring, it can write nowhere |
| `acasa-updater` | Puts restored data in its place, and brings the old data back if that fails |

- **`internal/platform` always starts restic in a unit of its own,** with `systemd-run`. Otherwise `sudo acasa restore` would run it with every right of root. The key goes through its input, never through an argument or the environment.
- **The backup belongs to root's number,** because that is 0 on every server. A Linux user for backups could have another number on the new server, and couldn't read its own disk.
- **acasa never uses `restic restore`.** A backup folder can be prepared to do harm. restic 0.20.0 fixed a mistake that let one write outside of the target. `restic dump` writes one named file to its output, and acasa stores it, up to the size it expects.
- Exit code 0 is the only success. 3 means that something couldn't be read, so that is a failure too.

### Where restic comes from

It is in every release as `bin/acasa-restic`. An older acasa accepts only names that begin with `acasa` in `bin/`, and nothing in `share/` may run.

**Built from its source, at an exact version, together with our programs.** It gets a Go module of its own in the repository, so `go.sum` holds the checksum of every part, Renovate proposes new versions, and the check for vulnerabilities sees it. A fix in Go's own library arrives with our next release. If the build doesn't work this way, the official file with its SHA-256 in the repository is the second choice. The one of the distribution isn't: its version differs everywhere.

The format of the backup folder is fixed to 2. A new restic never changes it by itself. restic's licence goes into `THIRD_PARTY_NOTICES.md`.

## One set

| In the set | Why |
| --- | --- |
| `acasa.db` | Accounts, members' passwords, settings |
| `audit.jsonl` | Only to read what happened on a lost server. It is never put back |
| `set.json` | Format, ID, time, acasa version, a random ID of the server, and size and SHA-256 of the other files |

| Not in the set | Why |
| --- | --- |
| `hostd/state/admin-credentials.json`, `setup.json` | See the next section |
| `installation.json` | It says which programs are on *this* server. Only its version goes into `set.json` |
| `metrics.db`, the port, the releases | Can be lost, or belong to one server |
| The recovery key | It would be locked inside what it opens |

**The folder `state` holds nothing but admin credentials today, so nothing in the set can disagree with something else.** A later file there, for example about apps, has to say whether it belongs in the set, or a test fails. Then `state` is read before and after the database is copied, and both again if it changed in between.

acasa keeps running during a backup. `VACUUM INTO` copies one moment. The command holds the lock that `install`, `update` and `uninstall` use until the files are gathered, and refuses while an update is open, so the version fits the data. restic then reads the gathered files, which nobody changes any more.

## Admin credentials stay out

**A restore never brings back who may prove something to `acasa-hostd`.** Otherwise an old backup would bring back a removed admin or a stolen password, and whoever has the recovery key could make a backup with an admin of their own.

| The server | After a restore |
| --- | --- |
| Has an admin who is also an admin in the backup | They stay, with today's password. `acasad` takes it over from `acasa-hostd`, as after every start |
| Is new and waits for its owner | It still waits. The command prints a new setup code and the names of the admins. The owner enters one of these names with a new password, and has their old account |
| Has other admins only, or damaged credentials | The same, and the command says so before it asks. Root may do that anyway with a reset |

So the owner needs the recovery key and the terminal of the new server, but no old password. **Known limit:** further admins can't sign in until acasa can give an existing account its admin password again. No such account can be made today.

**Rejected:**

- **Credentials in the set,** checked by `acasa-hostd`. More comfortable, because the old password works at once. But restic only proves that somebody with the key wrote the backup, not that this admin should still count.
- **Asking for the old admin password.** Whoever lost the server may have lost it too.

## The recovery key

- 28 random characters from the alphabet of the setup code, about 137 bits, such as `K7QF-2MXP-…`, in 7 groups. Nobody chooses it, so nobody can guess it.
- **It is the password of the restic folder itself,** exactly as printed. So the backup can be read with an ordinary restic, also without acasa. Every nightly backup and test also proves that this key still works. A second, hidden key for the server was rejected: then the one on paper would never be tried.
- `setup` shows it, clears the screen and asks for two of its groups. **Nothing is backed up before that.** A setup that stops in the middle starts with a new key, unless the folder was made already.
- The server keeps it in `/var/lib/acasa/backup/place.json`, only for root, together with the folder and its ID, so that the three always fit together. Another folder gets another key, and the one from before stays in `place-<id>.json`. `acasad` never gets it, and it is in no log.

| Lost or stolen | What it means |
| --- | --- |
| The key, but the server works | `sudo acasa backup key` shows it again |
| The key and the server | **Nobody can read the backup,** also not us. `setup` says so before it shows the key |
| Somebody has the key and the folder | They can read everything in it, for ever. A new key helps only with a new folder |
| Somebody has only the folder | They see when backups were made and how large they are. They can delete them |

## Making a backup

1. Look: settings, no open update, the folder and enough space. **When the folder is empty, stop.** The disk is probably not connected, and a new backup in its place would hide that. Only `setup` makes a new one, and it asks for the key of one that exists.
2. Gather the set in `/var/lib/acasa/backup/work`, and flush it.
3. `restic backup`.
4. **Test it.** Flush the folder and ask Linux to forget what it has in memory, so that the files come from the disk. Read every file of the new backup back, and compare its SHA-256 with the gathered one. Run `--prepare-copy` on that database: the same code as in a real restore.
5. Only now the backup counts. Write the result, and delete `work`.

Once a week, `restic check --read-data` reads the whole folder, and one older backup is tested against its own `set.json`. Without `--read-data`, `check` doesn't notice a changed byte. We tried it.

A folder on the same disk as acasa is allowed, but `setup` and `status` say that it doesn't help when the disk breaks. A folder inside `/var/lib/acasa` is refused.

**Nothing is deleted in this version.** The set is small, and code that can't delete backups can't delete the wrong ones. Rules for old ones come with apps and files.

## Restoring

**First, while acasa runs and nothing changes:**

1. Take the key, and list the backups with time, version and server.
2. Read the chosen set into `work`, compare it with its `set.json`, and prepare the database. All sessions end, as [decided](2026-12-24-accounts-and-sign-in.md). Jobs that were running count as interrupted, or they would run again.
3. Say what changes: which accounts come back or disappear, that members have their passwords from that day, and who can be admin. Ask.

**Then `acasa-updater` puts it in place,** as in an [update](2026-12-24-self-update.md) whose version stays the same. The updater learns nothing about restic, keys or SQLite. It gets a finished `acasa.db`, and a new `state` and setup code when the server has to wait for its owner.

| Step | About |
| --- | --- |
| Open the journal | From here on, `acasa-hostd` refuses changes of admins, and `acasa-recover.service` repairs after a power cut |
| Stop acasa. Keep `acasa.db`, its `-wal` and `state` in `updater` | **Moved, not copied,** see the [note about the updater](2027-01-02-restore-in-the-updater.md). So a restore also works when the old database is damaged, and needs no space for it. The journal says which of them existed |
| Switch, start, watch | The port is closed to visitors, as in an update |
| It works | Open the port. The old data moves to `backup/before-restore` |
| It doesn't | The old data goes back: first `acasa.db`, then its `-wal`, so that a second run never deletes a `-wal` that is in place already |

- **The data from before stays for 30 days,** or until the next restore, because only a person notices that it was the wrong backup. `--undo` restores it in the same way, so all sessions end, too. If the restore had removed this server's admins, it brings them back too: they never left the server, and root asks for it.
- `acasa-hostd` adds the restore to its audit log, also one that went back. **The log itself always stays that of this server.**
- A server that restored from a folder goes on making backups there, under its own ID.

**Rejected:** a journal and a recovery of its own for restores. Two programs would then decide at every start which data is right. The price is a change in the updater, the part that must fail least.

## Other versions of acasa

- **An older backup** gets its missing migrations in step 2, before acasa stops. If one fails, nothing has changed.
- **A newer backup** is refused, and the command names the version to install. The database, and the format in `set.json`, decide that, not the version's name. A restore never changes the programs.
- `set.json` only gets new fields. A change that an older acasa would misread gets a new format.

## How it can fail

| Failure | What happens |
| --- | --- |
| Power cut during a backup | restic writes the entry for a backup last, so half a backup isn't in the list. The next run removes the old lock and the half-written files |
| Power cut while a restore prepares | Nothing has changed. The next command deletes `work` |
| Power cut while data is switched | `acasa-recover.service` brings the old data back before acasa starts, or finishes when the new data already works |
| The backup disk is full | This backup fails, and the older ones stay |
| The server's disk is full | A backup or restore doesn't start. After the switch, going back needs only the updater's reserve |
| An update starts during a backup | It ends restic, as a power cut would. The next night goes on |
| The test finds a difference | The backup doesn't count. `status` says since when there is no good one |
| The key is wrong, or the folder is damaged | Two different messages. Nothing changes |
| `acasad` was taken over | It can put lies into `acasa.db`, and so into later backups. It can't reach the key, the folder or older backups |
| Somebody puts an older state of the folder back | restic can't notice. The date is in the list, and admins don't come from it |

## Where else it changes

- A release gets `acasa-restic`, `acasa-backup.service` and `acasa-backup.timer`. The updater's list of files that every release needs stays as it is, because older ones don't have them.
- Until there is a screen, only `status` and the system's log tell about a failed backup.

## What comes first

1. restic in the build, and starting it with limits.
2. `--send-copy` and `--prepare-copy`, the set and its comparison.
3. `setup`, `run`, `status`, `key` and the timer.
4. The restore in the updater, tested with a stop after every change to the disk.
5. `restore` and `--undo`, and the wiped server in a VM.

Backups without a restore aren't released: 3 to 5 arrive in one version.

## How do we know it works?

| Claim | Test |
| --- | --- |
| Only the recovery key is needed | **VM:** an owner and a member, a backup on a second disk, and then a fresh machine that gets only this disk and the key. Install, restore, claim with the printed code: the same account IDs, the member signs in with their password, no old session works, and the next backup passes |
| A restore makes nobody an admin | An older backup with a removed admin and an old password, and one made by hand with an admin of its own: `acasa-hostd` accepts none of them. No file of a set holds the credentials |
| The test restore really compares | Change one byte in each kind of file in the folder, leave a file out, exchange two sets: each time the backup doesn't count |
| The old data stays until it works | The updater's own tests, stopped after every change, forwards and back, then again during the repair. Also with a damaged, a missing and an unfinished old database |
| Power cuts and full disks | **VM:** the plug at many moments of both. A full backup disk, a full server disk, and one that fills up after the switch |
| Restored data that doesn't work | **VM:** a prepared `acasad` that fails on it. The old data is back, and the owner signs in |
| Other versions | A set from every released database version, one from a newer one, and one with a newer format |
| restic has no rights | **VM:** in its unit, it can't read `core`, `hostd` or a home folder, can't reach the network, and can't write to the folder while restoring |
| The key stays secret | Search the log, the list of processes and all of `core` for it after every command |
| The missing disk is noticed | **VM:** a backup with the disk taken out fails, and leaves nothing in the empty folder |

Commands, exit codes and the damaged byte were tried with restic 0.20.0 for this note. Building it from source, and its limits as root, were not.

## Open choices

Found while building the core. The strict way is built, and the owner can still decide otherwise.

| Question | Built |
| --- | --- |
| Do admins keep their links to remote access providers after a restore? | No. An old link would open an admin's account without the password that `acasa-hostd` knows. They link again. Members keep theirs |
| Which folder may hold backups? | Only one that belongs to root, as does everything above it. An exFAT disk that is connected for one user is refused, so `setup` has to explain that |
| What if the database has a table, a trigger or a view that no migration made? | It is refused, also when it makes the backup |
| Which free space stays? | 128 MB on each disk |
| When does a release get restic? | With the commands, not before |

**restic sees even less than planned:** its "/" is an empty folder, so there is no list of folders to hide.
