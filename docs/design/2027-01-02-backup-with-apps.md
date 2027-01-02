# Apps in the backup, and back on an empty machine

Status: agreed · 2 January 2027 · Red · [Roadmap Task 5](../../ROADMAP.md)

Adds the apps to the [design for acasa's own data](2026-12-25-backup-and-restore.md), which still holds: its commands, the recovery key, restic without rights, the test after each backup, and admin credentials that stay out.

## Goal

A server burns down. On a new machine, the owner installs acasa, connects the backup disk and types `sudo acasa restore`. With nothing but the recovery key, the accounts are back, and so is each app, with its version, its data, its port and the people who may use it.

## Out of scope

- Buttons for it. The terminal comes first, and the page shows only how the last backup went.
- **Replacing an app that is here already,** and one app out of a backup into a running server. Both lose data that somebody may still want, so they need a way back of their own. `acasa restore` leaves such an app as it is, and says so.
- Places on the network, and rules for deleting old backups.
- People's files (Task 9), and apps with a lot of data or a database in a second container (Task 8).

## Options and decision

### 1. What a backup holds for an app

- **Chosen: one tar file for each app, in the set that exists.** `app-uptime-kuma.tar` has the folder of the app. So it comes back in the version that it had, with its secrets and the signed files, also when the list has a newer one by then. restic cuts a tar file into pieces by its content, so a second backup stores only what changed.
- **The folder itself, as restic's files:** restic has no rights here, so it can't read files of other users. And `restic restore` decides where files go, which the agreed design refuses.

`set.json` gets a new format and the field `apps`. For each app it has what isn't in its folder: the version, the port on `127.0.0.1`, and whether it ran, was stopped, or was uninstalled with its data kept. It also names each app that is **missing** because packing failed. `catalogue-seen.json` is in the set, too, so that a new server knows which versions were blocked. It only ever adds to what the server knows.

Gathering holds the lock of install and update from the copy of the database until the last app is packed, so they fit together. An app that is busy, for whatever reason, gets ten minutes. After that it counts as missing. An install that never finished isn't packed.

### 2. A quiet app

Files of a running database don't fit together, so the app has to stop.

- **Chosen: `acasa-hostd` does it in one request.** `PackApp`, only for root like `ResetAdmins`, stops the containers, writes the tar file into `hostd/packed`, and starts the same containers again. Uptime Kuma is away for a few seconds, at night. The command takes the file from there. When the command is killed, `acasa-hostd` still finishes.
- **A request that only holds the app, while the command packs:** when `acasa-hostd` restarts in between, the app runs again while it is being read, and nobody notices that the file is torn.
- **Stop it until restic has ended:** saves space, but a slow USB disk then decides how long the app is away.

Before it stops an app, `acasa-hostd` writes `hostd/app-holds/<id>`. After a power cut, its next start deletes the half file, and starts the app as soon as Docker answers. The file goes only when the app runs. **The start is `compose start` of the containers that were there,** without a new check: a version that was blocked since yesterday ran until the backup, so it runs after it.

Before it stops anything, it checks the folder as before an update: setuid files, devices and file capabilities can't come back, so an app with them counts as missing, and its owner hears it now and not after the fire. A folder with the setgid bit is refused for the same reason.

### 3. Unpacking

The command unpacks with `tar` of the system, started by `internal/platform` in a unit of its own like restic: no network, no devices, no setuid, and only one new, empty folder to write to. Whoever has the recovery key can prepare a backup, so nothing in it is trusted:

- The command reads the list of names with `archive/tar` first. No `..`, nothing absolute, no name twice, and only folders, files, symbolic links, pipes, and second names for files that are inside. Sizes may not add up to more than `set.json` says.
- `acasa-hostd` then takes over only what it knows: the data folders that the signed manifest names, none of them a link, folders that a version before has left, and from `.acasa` only `app.json` and the signed files. These must be real files. **Everything else in `.acasa` is deleted,** above all `resolved.yaml`, which no signature covers and Compose would believe. It makes a new one from the signed Compose file.
- The ID, the version and the shape of the secrets are checked like input from outside, and the signature like at every start.

### 4. Restoring

`acasad` forgets who may use an app when `acasa-hostd` doesn't know the app. So the apps must be known **before** the restored database is used:

1. The command says which apps come, with their versions and the date, which are missing, and which are here already. It asks.
2. It unpacks each app into `apps/.acasa-restore-<id>` and checks it. The sweep leaves these folders alone while the record of the next step is there.
3. `ExpectApp`, only for root, makes `acasa-hostd` write `hostd/app-restores/<id>.json`. From now on, `ListApps` says `RESTORING`. `acasad` keeps the members of such an app, and its door stays closed. Every other request for it is refused with `APP_RESTORING`.
4. acasa's own data is restored, as agreed.
5. `acasa-hostd` sees by itself how that ended: the record has the ID of the restore, and the updater writes down the result of the last one, in a file that no update replaces. It looks as soon as the command has let go of its lock. If the restore worked, it gives the folder its name and registers the app with its old port on `127.0.0.1`, or another one when that is taken. It loads the images by the digests that are signed, and starts the app if it ran. Then the record goes. If the restore didn't happen or went back, it deletes the folder and the record.

There is no request for step 5. The first version of this note had one, `AdoptApp`. But the power can go between 4 and 5, and then nobody would send it.

`PackApp` and `ExpectApp` also work on a server that still waits for its owner. That is the usual case here, and root asks.

**Without Docker or the internet,** the record stays after step 4. The store says "Waiting for its files", and `acasa-hostd` tries again with growing pauses and after each start. An admin can give up with "Delete with its data".

**An app that is missing in the backup** isn't forgotten silently: the command names it, and its members are gone with it.

A new `acasa restore` is refused as long as `acasa-hostd` hasn't seen how the last one ended, which takes seconds. Later, apps that still wait for Docker are treated like apps that are here already. An app with a record counts as missing in the nightly backup. The first version of this note stopped the whole backup, but an app that waits for days must not leave everything else without one.

`--undo` brings back acasa's own data. **The apps that came with the restore stay,** and an admin can delete them in the store. The first version of this note moved them aside and deleted them after 30 days. But by then, somebody may have worked in them, and undoing something else must not delete that.

### 5. What stays out, and what ends

- `gateway-seal.key` and `pairing-certs` stay out of a backup. After a restore everybody signs in again anyway, and then apps give out new cookies. A phone is paired with one server's certificate, and whoever finds an old backup disk must not be able to play that server. So phones are paired again.
- `--prepare-copy` already ends sessions and pairings. It now also **closes the door of every app, deletes the tokens for [MCP](../architecture/mcp.md), and turns MCP off.** Otherwise a token that an admin has revoked would work again, and a door could lead to whatever has that port now.

## How an admin hears about it

`acasa backup run` may not open the database, and `acasad` may not look into the backup. So the command writes `hostd/backup-status.json` without any secret: the last good backup, the last try, a code for what went wrong, and the apps that are missing. `acasa-hostd` offers it as `GetBackupStatus`. `acasad` shows it on the page and raises an alert when a backup failed or when none was good for two days. **This comes with the timer,** because a backup that fails silently is worse than none.

## Space

| When | Free space that is needed |
| --- | --- |
| Backup | All apps together, because the tar files wait for restic. The test reads them back without writing them |
| Restore | The largest tar file and all unpacked apps |

The command looks before it stops anything, and 128 MB always stay free. If it isn't enough, acasa's own data is backed up without the apps, and the alert comes.

## When it fails

| Failure | What happens |
| --- | --- |
| One app can't be packed | The others and acasa's own data are in the backup. The command ends with an error that names the app, and the alert comes |
| Power cut while an app is stopped | `acasa-hostd` starts it after the next start. The backup doesn't count |
| The app doesn't start again | `acasa-hostd` goes on trying, and the alert comes. Its data is unchanged |
| The disk fills up while unpacking | Nothing has changed. The command names the space that is missing |
| Power cut during a restore | Before step 4 nothing has changed. After it, `acasa-hostd` finishes the apps by itself |
| The list has blocked the version since the backup | The app runs as it would have without the fire, and the store offers the newer version. A version that was blocked before the backup doesn't start |
| `acasad` was taken over | It can't ask for any of this, and never sees the key or the folder |

## Order of work

1. `setup`, `run`, `status`, `key`, the timer and the alert, for acasa's own data. restic gets into the release.
2. A journal for a restore in the updater. Today it calls one with the same version on both sides damaged, deletes the release it came from, and wants an admin after the change. It is the riskiest part, so it is reviewed alone.
3. `restore` and `--undo` for acasa's own data. **1 to 3 are released together,** as agreed.
4. `PackApp`, and the apps in the set.
5. `ExpectApp`, and the apps in `restore`.

## Done when

In a virtual machine with Docker, on Debian 13 and Ubuntu 26.04:

1. Uptime Kuma runs with a file of ours, a member may use it, and a backup is made on a second disk. A **new** machine gets only this disk and the key: the app runs in the same version, on the same public port, with the file, and the member can open it after signing in. Links, holes and owners are the same. Also when `acasad` runs for a minute before the app is back, and when Docker is installed only later.
2. The power goes at ten moments of a backup and of a restore, and `acasa-hostd` is killed while it packs. Afterwards the app runs, the next run works, and no torn file counts as a backup.
3. A restore that is started twice, and `--undo`: everything from before is back.
4. A prepared backup with `../`, a device, a setuid file, a name twice, `.acasa` as a link, its own `resolved.yaml`, and files that the catalogue didn't sign. Nothing of it runs, and nothing stays.
5. A full server disk, a full backup disk and a missing disk: the app runs again, and the reason is clear.
6. A revoked MCP token doesn't work after a restore.

## What the checks found

Two agents of two models read the first version. Both agreed with one tar file for each app and with the order. Both found that members would have lost their apps before these were back, that a new server would have refused the apps because it has no owner yet, that the sweep would have deleted the unpacked folders, and that the port and the state weren't in the backup. One found that Compose would have believed an unsigned file, and that revoked MCP tokens would have come back. The other found what the updater can't do yet, that nobody would have heard of a failed backup, and that `acasa-hostd` can pack by itself.
