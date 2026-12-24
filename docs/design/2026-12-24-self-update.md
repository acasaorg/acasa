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
| `acasa-recover.service` | Runs `acasa-updater recover` at every start of the server while an update is open, before the other programs |
| `…/updater/journal.json` | Exists only while an update is open. Always replaced as a whole and flushed |
| `…/updater/result.json` | How the last update ended |

**Two services, because one can't do both.** At a start of the server, acasa must wait until the updater is done. During an update, the updater starts acasa and watches it. One service with both jobs would wait for itself.

`acasad.service` and `acasa-hostd.service` need `acasa-recover.service` to succeed. If the files can't be repaired, acasa doesn't start with half of them. A lock on a file in `/run` tells `recover` that an update is running right now, and then it does nothing.

The updater uses only Go's standard library, `internal/brand`, `internal/platform` and a small package with the paths. It has no SQLite and no gRPC. So little can go wrong in it, and it rarely changes.

## The journal

It holds a random ID, the old and the new version, and one of these steps:

| Step | What is true on the disk | After a crash or power cut |
| --- | --- | --- |
| `copy` | The old version, untouched. The copy may be incomplete | Delete the copy and the new release |
| `switch` | The copy is complete. Everything else can be old, new or mixed | Go back |
| `undo` | Going back has begun | Go on with it |
| `keep` | The new version works, and the old copy is no longer needed | Finish cleaning up |

**An interrupted update always goes back,** unless the new version has already proved itself. Finishing it instead would need a second way through all steps, and nobody is there to see it.

## Forward

1. **Look, and change nothing:** root, a finished installation, no open update, a complete release for this processor, a newer version than the installed one, and enough free space. The space is for the new release, twice `acasa.db`, and 500 MB.
2. **Unpack** into `releases/<version>.partial`: only the files that acasa knows, as normal files, up to 500 MB. Flush, and rename to `releases/<version>`.
3. **Open the journal** with `copy`. From now on, `acasa-hostd` refuses every change of an admin.
4. **Stop** `acasad.socket`, `acasad` and `acasa-hostd`.
5. **Copy** `acasa.db` and the folder `hostd/state`, and flush both.
6. **Write `switch`** into the journal.
7. **Switch:** `installation.json`, the link `current`, and the units, also those that only one of the two versions has. Then let systemd read them.
8. **Start** `acasa-hostd`, `acasad` and the port.
9. **Check** that the new version works. If not, go back.
10. **Write `keep`.** From now on there is no way back.
11. **Clean up:** write the result, delete the copies and every other release, replace the updater and its two units by those of the new release, and delete the journal last.

## Does it work?

- systemd says within 2 minutes that both programs are ready. That includes the time for migrations.
- `acasad` answers with the new version, and gets an answer from `acasa-hostd`.
- After that, neither of them stops or restarts for 10 seconds.

People can use acasa during these 10 seconds. If it then goes back, their changes of the last seconds are lost, such as a new name or a sign-in. Changes of admins are refused until the end, so none of them is lost.

## Back

1. **Write `undo`** and the reason into the journal.
2. **Stop** everything.
3. **Bring the data back:** delete `acasa.db-wal`, then `acasa.db-shm`, then move the copy over `acasa.db`. Delete `hostd/state` and move its copy there. Flush the folders.
4. **Switch back** the units, the link and `installation.json`, and let systemd read them.
5. **Write the result, then start** the old version. `acasa-hostd` finds the result, and adds it to the audit log if the ID isn't there yet.
6. **Delete** the new release, and the journal last.

- **Moving needs no free space,** so going back works on a full disk. It can also run again: in `undo`, a missing copy means that it is already in its place.
- The `-wal` file goes first. Left beside the old database, SQLite would write the changes of the new version into it.
- `metrics.db` isn't copied. An older version sets a newer one aside and starts again, see [database.md](../architecture/database.md).
- If the old version doesn't start either, the journal is closed all the same: its files are exactly as before. The command and `acasa doctor` say so.

`recover` does the same work on the files, but starts nothing. The programs start by themselves afterwards, because they wait for it.

## `acasad` can write in its own folder

So a root program must not trust anything in `core`:

- **The copy of `acasa.db` is made by the old `acasad` itself,** running as the user `acasa` and without any more rights: `acasad --copy-database`. It uses `VACUUM INTO` and checks the copy. That is why the updater needs no SQLite.
- The copy stays in `core`, beside the original. Whoever could change the copy could also change the original.
- The updater only deletes and moves names in `core`. It opens the folder once, and never follows a link or opens a file there.

## Who may start it

Only root on the server for now, with a file that they downloaded or built themselves. That is as much trust as in the first installation.

**Updates that acasa downloads by itself need the signature of the offline key.** They come with the first release, together with [releases.md](../architecture/releases.md). The check belongs before step 2, in the old version. The updater doesn't need to know about it. A button in the web interface comes with it, and needs proof from an admin.

## How it can fail

| Failure | What happens |
| --- | --- |
| The new `acasad` or `acasa-hostd` exits, hangs, or answers wrongly | Back after at most 2 minutes |
| It fails after its migration | The same. The database comes back from the copy |
| `acasa.db` can't be copied, for example because it is damaged | The old version starts again, unchanged |
| Power cut, at any moment | See the table of steps |
| Somebody visits during the update | The browser can't connect for some seconds. An open page says so and tries again |
| The disk is full | The update doesn't start. If it fills up later, it goes back |
| The updater itself crashes | systemd starts it again after a second, up to 5 times, and it goes back. After that, a restart of the server does it |
| Two updates at once | The second is refused, because the journal exists |
| `acasa install` or `uninstall` meanwhile | Refused |

## What was rejected

- **Keeping the port open,** so that visitors wait instead of seeing an error. With the port open and `acasad` stopped, systemd starts `acasad` again for the first visitor, in the middle of the copy. This can be improved later. Ordinary restarts keep the port open.
- **Finishing an interrupted update** after a power cut: see above.
- **Copying the whole folder `core`:** a copy of a SQLite file that is in use can be damaged, and `metrics.db` can be much larger than everything else.
- **Two complete installations next to each other,** both running: only one can use the database and the port.
- **Keeping the old release after success:** without its data it is of no use, and with its data it would lose what happened since.

## How do we know it works?

Tests of `acasa-updater` on a folder with a pretended systemd: it is stopped after every single change to the disk, forwards and back, and started again with `recover`. Afterwards everything is the old version with the old data, or the new with the new, and never a mix.

In a VM on every supported system, with an owner who can still sign in afterwards:

- a good update, and a second one after it
- a new `acasa-hostd` that exits at once, one that never gets ready, and one that stops after 5 seconds
- a new `acasad` that changes the tables and then fails
- a new `acasad` that answers with a wrong version
- power cuts at many moments of a good and of a broken update
- a full disk, an older version, an incomplete archive, an archive with a link in it, and a user who isn't root: nothing has changed
- `acasa-hostd` refuses a new admin password while the update is open, and the audit log shows an update that went back exactly once
