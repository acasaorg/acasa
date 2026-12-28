# Self-update

Status: agreed · 24 December 2026 · [Issue 24](https://github.com/acasaorg/acasa/issues/24)

## Problem

How does acasa replace all of its own programs, and come back by itself with its data when the new ones don't work, also after a power cut at the worst moment? It builds on the paths and the order of the [installation](2026-12-24-installation.md).

## The parts

| Part | What it does |
| --- | --- |
| `sudo acasa update <archive>` | Runs in the **old** version. Looks first, unpacks the new release, starts the updater, and shows how it ended |
| `/var/lib/acasa/updater/acasa-updater` | Replaces, checks and brings back. A copy outside of every release, so it is always the program of the old version |
| `acasa-update.service` | Runs `acasa-updater run`. Closing the terminal doesn't stop it. If the updater crashes, systemd starts it again, and it goes back |
| `acasa-recover.service` | Runs `acasa-updater recover` once at every start of the server, before the other programs. Usually there is nothing to do |
| `…/updater/journal.json` | Exists only while an update is open. Always replaced as a whole and flushed |
| `…/updater/result.json` | How the last update ended |

**Two services, because one can't do both.** At a start of the server, acasa must wait until the updater is done. During an update, the updater starts acasa and watches it. One service with both jobs would wait for itself.

`acasad.service` and `acasa-hostd.service` need `acasa-recover.service` to succeed. If the files can't be repaired, acasa doesn't start with half of them. Without a journal there is nothing to repair, so the unit doesn't even call the updater, and acasa also starts when that program is damaged. `acasa-recover.service` counts as active until the server stops (`RemainAfterExit=yes`), so a restart of one program never repairs files under the feet of the other. A lock on a file in `/run` is the second protection: while an update runs, `recover` does nothing. It never waits for the lock, because the update waits for `acasad`, which waits for `recover`.

The updater uses only Go's standard library, `golang.org/x/sys` and three small packages of acasa. It has no SQLite and no gRPC. So little can go wrong in it, and it rarely changes.

## The journal

It holds a random ID, the old and the new version, and one of these steps:

| Step | What is true on the disk | After a crash or power cut |
| --- | --- | --- |
| `asked` | Nothing has happened yet | Delete the new release |
| `copy` | The old version, untouched. The copy may be incomplete | Delete the copy, also a half-made one in `core`, and the new release |
| `switch` | The copy is complete. Everything else can be old, new or mixed | Go back |
| `undo` | Going back has begun. A copy that is missing is in its place already | Go on with it |
| `undone` | The old version is back, and may have saved something since | Only clean up |
| `keep` | The new version works, and the old copy is no longer needed | Finish cleaning up |

**An interrupted update always goes back,** unless the new version has already proved itself. Finishing it instead would need a second way through all steps, and nobody is there to see it.

A damaged journal, one without two versions, an unknown step, or a copy that is missing in `switch` changes nothing and stops with an error. In `keep`, the new updater can find the journal of the old one after a power cut, so later versions must still be able to read this format.

## Forward

1. **Look, and change nothing that is in use:** root, a finished installation, no open update, no other command of acasa at the same time, and enough free space: 500 MB for the new release, and twice `acasa.db`. Before it counts the space, delete what a power cut before step 3 can leave: every release that isn't the installed one, also half unpacked, and a half-written journal.
2. **Unpack** into `releases/<version>.partial`, up to 500 MB on the disk, compare the checksum at the end of the archive, and check that it is a whole release for this processor and newer than the installed one. Refuse if a unit of either release has the name of somebody else's, see [which files are acasa's own](2026-12-24-installation.md#which-files-are-acasas-own). Flush.
3. **Open the journal** with `asked`. From now on, `acasa-hostd` refuses every change of an admin. Only then rename the new release to `releases/<version>`, so that after a power cut the journal always names it. Start `acasa-update.service`.
4. Check that `core`, `hostd` and `updater` are on the same disk and Btrfs subvolume, so that the copies can be moved back. Ask the old version whether it has admins. **Try the new updater**, see [below](#does-it-work). Then **write `copy`.**
5. **Stop** every unit of the old release: `acasad.socket`, `acasad`, `acasa-hostd`, and whatever comes later.
6. **Copy** `acasa.db` and the folder `hostd/state` into `updater`. Write a reserve of 4 MB beside them and in `/etc/systemd/system`. Flush.
7. **Close the port** to everybody else and let systemd read it, then **write `switch`.** In this order, acasa can never run openly with `switch` in the journal, also when somebody starts it by hand.
8. **Switch** `installation.json`, the link `current`, and the units. Units that only the old release has are disabled and removed, and new ones are enabled. Then systemd reads them.
9. **Start** `acasa-hostd`, `acasad` and the port.
10. **Check** that the new version works. If not, go back.
11. **Write `keep`.** From now on there is no way back. Delete the copies and the reserve, and write the result.
12. **Open the port** to everybody, with one more restart.
13. **Clean up:** delete every other release, replace the updater and its two units by those of the new release, and delete the journal last.

**A release can have programs and units that the old version doesn't know.** So the old version doesn't compare with a list. In an archive it accepts `version`, `bin/acasa…`, and `units/acasa….service`, `.socket`, `.timer`, `.path`, `.slice` or `.target`, also templates with `@`. Everything else that a later version needs goes into `share/`, with names of letters, digits and `_ @ + . -` that don't begin with a dot or a dash. It accepts at most 10,000 files, only normal ones, and refuses the whole archive if there is anything else. The files that every release needs must be there. `acasa-filed` isn't one of them: it has no unit and no use yet, and this list can't be changed any more on a server that has it. If it were there, a later version without that program could never be installed.

**The old version also decides what it starts.** Later that can't be corrected any more on servers that have it, so these rules must fit future releases:

- It refuses a release with a unit that doesn't start with the line `# Managed by acasa.`. Without the line, no later version could replace or remove the unit.
- It copies every unit, but enables and starts only those with an `[Install]` section that aren't templates.
- `acasad.service`, `acasad.socket` and `acasa-hostd.service` must keep running. Any other unit may have nothing to do and end, but must not fail or crash again and again.
- A job that a timer starts has no `[Install]` section.
- Before it switches, it also stops everything that was made from a template, but never a slice, because that would kill all programs inside. Installing again and uninstalling do the same. Whoever starts those, such as `acasa-hostd`, does it again after its own start.
- Every unit that starts with the server needs `Requires=` and `After=acasa-recover.service`, or it would start beside the repair after a power cut. A test checks this.
- It also needs `StartLimitIntervalSec=0`. By default, systemd refuses the sixth start in ten seconds. A few updates that go back quickly reach that, and then the old version stays off. A test checks this, too.
- Another public port, for example for HTTPS, belongs into `acasad.socket`. `zzz-acasa-private.conf` closes only that one, so visitors would reach any other during the trial.
- `/api/v1/health` with the version, and `/api/v1/setup` with the `state` of the admins (`ready`, `waiting` or `damaged`), always answer over plain HTTP on `127.0.0.1`.
- `acasa-updater version` prints `acasa-updater` and the version. The two units of the updater call `/var/lib/acasa/updater/acasa-updater`, one with `recover` and one with `run`.
- New Linux users and folders come from the new programs or units. The updater creates none.

## Does it work?

- systemd says that both programs are ready. A migration has 2 minutes, which the units allow with `TimeoutStartSec`.
- `acasad` answers with the new version, and gets an answer from `acasa-hostd`.
- `acasa-hostd` says the same about the admins as the old one did before the update: there are some, it waits for the first, or their file is damaged. A new version may only repair a damaged one. If the old version doesn't answer, there must be admins if their file is there.
- After that, neither of them stops or restarts for 5 seconds, and no other unit fails.

**The new updater is tried before anything stops.** After the update it is the program that must bring a later version back, and a mistake in it would show only at the next power cut. It must say its version. Then systemd starts it once with each of its two new units, under another name and from the new release. `recover` finds that an update is running and does nothing, and instead of `run` it only says its version again. If anything fails, nothing has happened to the old version, which goes on running.

**Nobody can visit until then.** The drop-in file `zzz-acasa-private.conf` in `/run` points `acasad.socket` to a free port on `127.0.0.1`. systemd reads drop-ins by name, no matter in which folder they are, so its name must come after `port.conf` of the installer and after those of an administrator. So nobody can save something that is lost when it goes back. And if the updater dies for good, acasa can't be reached until somebody restarts the server, instead of running for weeks on data that will be replaced. A power cut removes everything in `/run`.

**The new version doesn't know that it is on trial.** Once acasa has background jobs that reach outside, such as notifications or backups, they must wait until `keep`. Otherwise they happen twice after going back.

This makes an update some seconds longer. acasa and its apps can't be reached for about 10 to 15 seconds.

## Back

1. **Check that the old release is whole.** If it isn't, change nothing and stop with an error. Then **stop** every unit of both releases, before anything else, because the new version could be what fills the disk.
2. **Check that both copies are there,** delete the reserve, flush, and **write `undo`** and the reason.
3. **Bring the data back.** While the copy of `acasa.db` exists: delete `acasa.db-wal`, flush, delete `-shm` and `acasa.db`, and move the copy there. While the copy of `state` exists: delete `hostd/state`, and move the copy there. Flush.
4. **Switch back** the units, the link and `installation.json`. Open the port again, and let systemd read everything.
5. Write the result, then **`undone`.** In this order, the audit log misses an update that went back only when there is no space for the result. An update can also end before anything stops. Then `acasa-hostd` finds the result when somebody opens the audit log, or when the next update asks it about the admins.
6. **Start** the old version. `acasa-hostd` finds the result, and adds it to the audit log if the ID isn't there yet.
7. **Delete** the new release, and the journal last.

- **Nothing is deleted without its copy.** After step 3 the files belong to the old version, which may save something. A second run must not delete that.
- The `-wal` file goes first. Left beside the old database, SQLite would write the changes of the new version into it.
- Moving needs no free space, but the journal, the units and the result do. That is what the reserve is for. It holds random bytes, because some filesystems keep zeros without using any space.
- `metrics.db` isn't copied. An older version sets a newer one aside and starts again, see [database.md](../architecture/database.md).
- **The result is only a message.** On a full disk it can't be written, and the old version starts all the same. The journal of the updater says so. Whatever isn't needed any more is deleted first, to make space.
- `hostd/setup.json` isn't copied, because it holds only the hash of a code that `sudo acasa install` makes again. If a new version damages it on a server without an owner, that command helps.
- If the old version doesn't start either, the journal is closed all the same: its files are exactly as before. The command and `acasa doctor` say so. The updater then ends with an error, starts again, finds no journal, and stops.

**After a crash of the updater,** `run` starts again and follows the table of steps. It ends like a normal update: the old version runs again, or in `keep` the new one, and the port is open.

**After a power cut,** `recover` does the same work on the files, and stops nothing. The programs start by themselves afterwards, because they wait for it. systemd has decided before what to start, so it doesn't know about a unit that only comes back now. That is why `recover` asks it at the end to start all of them, without waiting for the answer.

**If `recover` can never succeed,** for example because a copy is missing, acasa stays off, and `install`, `update` and `uninstall` refuse. This needs a person:

1. `journalctl -u acasa-recover` says what is wrong. Make a copy of `/var/lib/acasa` before anything else.
2. Look at `step` in `updater/journal.json` and at the table above. In `switch` and `undo`, `updater/acasa.db` and `updater/state` are the old data, if they are there. Never delete them.
3. If the reason can be removed, such as a disk that isn't there or is read-only, do that and restart the server.
4. Otherwise put the data and the version that belong together in place by hand. Only then delete `journal.json`, and run `sudo acasa install` with that version. It repairs the programs and the units.
5. If `sudo acasa admin reset` ran in the meantime and you put `updater/state` back, the old admins are back too. Run the reset again.

## `acasad` can write in its own folder

So a root program must not trust anything in `core`, neither when `acasad` is taken over nor when it has a bug:

- **The copy of `acasa.db` is made by the old `acasad` itself,** running as the user `acasa`, without other groups or new rights, and inside the limits of the updater's unit: `acasad --copy-database`. It uses `VACUUM INTO`. That is why the updater needs no SQLite.
- **Then the copy moves to `updater`,** where only root can reach it. It must be a normal file with one name. The new version can't damage or delete it.
- In `core`, the updater only deletes and moves names. It never follows a link or reads a file there. Whatever is in the place of `acasa.db` is deleted.
- **A folder there gets another name first,** `.acasa-old-…`. It can be so deep or so full that deleting it fails or takes hours, and nothing may wait for that. If it stays, the journal says so.
- Half a copy in `core` is deleted while `acasad` is stopped, and nothing waits for it.
- The copy has 10 minutes. After that, the old version starts again.

## Who may start it

**Nothing is signed yet, and acasa checks no signature.** So only root on the server can start an update, with a file that they downloaded or built themselves. That is as much trust as in the first installation. The checksum in the archive finds a damaged file, not a forged one.

**Updates that acasa downloads by itself need the signature of the offline key.** They come with the first release, together with [releases.md](../architecture/releases.md). The check belongs before step 2, in the old version. The updater doesn't need to know about it. A button in the web interface comes with it, and needs proof from an admin.

## How it can fail

| Failure | What happens |
| --- | --- |
| The new `acasad` or `acasa-hostd` exits, hangs, or answers wrongly | Back after a few seconds. If both hang, each has 2 minutes, so after at most about 4 |
| It fails after its migration | The same. The database comes back from the copy |
| The new version has lost the admins | The same. They come back from the copy |
| The new updater doesn't start, or its units don't | The update ends before anything stops |
| `acasa.db` can't be copied, for example because it is damaged | The old version starts again, unchanged |
| Power cut, at any moment | See the table of steps |
| Power cut before the journal is open | The old version runs. A part of the new release can stay on the disk until the next `acasa update`, which deletes it first |
| Somebody visits during the update | The browser can't connect. An open page says so and tries again |
| The disk is full | The update doesn't start. If it fills up later, it goes back. A start of the server on a full disk with an open update doesn't keep the whole version off. `acasad` itself can't open its database without any space, with or without an update. It tries again every 2 seconds, and runs as soon as there is some |
| The updater itself crashes | systemd starts it again after a second, up to 5 times, and it goes back. After that, acasa can't be reached until a restart of the server |
| `recover` fails | acasa doesn't start, and its port stays closed. `acasa doctor` and the journal of the unit say why |
| The port is still in use for a moment, as right after a start of the server with systemd before 254 | It tries again for 10 seconds |
| Another program takes the port in these seconds | The new version works, but can't be reached. The command says so |
| Two commands at once | The second is refused. A lock in `/run` covers the time before the journal exists |
| The command is killed after `asked`, before the updater runs | Changes of admins are refused until the next `acasa update`, which cleans up and starts anew, or until a restart of the server |
| `acasa install` or `uninstall` meanwhile | Refused |
| Somebody puts their own unit with a name of acasa's there meanwhile | Before the switch, the update stops and the old version stays. After it, the file is left alone, and the journal of the updater says so |

## What was rejected

- **Keeping the port open,** so that visitors wait instead of seeing an error. With the port open and `acasad` stopped, systemd starts `acasad` again for the first visitor, in the middle of the copy. Ordinary restarts keep the port open.
- **Letting people in while the new version is watched.** The update would be shorter, but what they save in that time could be lost.
- **Leaving the copy in `core`:** a mistake in the new version could delete it, and then nothing brings the data back.
- **Finishing an interrupted update** after a power cut: see above.
- **Copying the whole folder `core`:** a copy of a SQLite file that is in use can be damaged, and `metrics.db` can be much larger than everything else.
- **Two complete installations next to each other,** both running: only one can use the database and the port.
- **Keeping the old release after success:** without its data it is of no use, and with its data it would lose what happened since.

## What it changes elsewhere

- The installer places the updater and its two units before anything starts, and the uninstaller removes them.
- `internal/platform` may also run `acasad` of a release as the user `acasa`.
- An archive has a file `version`.

## How do we know it works?

Tests of the updater on a folder with a pretended systemd: it is stopped after every single change that it makes to a file, forwards and back, then again after every change of the repair. They don't cover the links that `systemctl enable` makes, or a disk that loses what wasn't flushed. Afterwards everything is the old version with the old data, or the new with the new, and never a mix. What the old version saved after going back is still there.

In a VM on every supported system, with an owner who can still sign in afterwards:

- a good update, and a second one after it, to a release with one more program and unit
- a new `acasa-hostd` that exits at once, one that never gets ready, and one that stops after 3 seconds
- a new `acasad` that changes the tables and then fails, and one that deletes everything in `core`
- a new `acasad` that answers with a wrong version
- power cuts at many moments of a good and of a broken update
- an updater that is killed again and again: nobody can reach the new version, and a restart of the server brings the old one back
- a new version that says that its admins are damaged, or that has forgotten them
- a new updater that only exits, and one whose unit can't start
- a restart with a damaged updater and no open update
- a power cut after the units of a version were removed that only the old one has
- a disk that is full at the moment of going back, and a start of the server on a full disk with an open update
- a server with another port than 80
- somebody else's unit with the name of a new one, and an administrator's own drop-in: both are as before
- an older version, an incomplete archive, an archive with a link in it, and a user who isn't root: nothing has changed
- `acasa-hostd` refuses a new admin password while the update is open, and the audit log shows an update that went back exactly once
