# Self-update

Status: Partial · Step 1 · Risk: Red · Code: cmd/acasa-updater, internal/release, internal/updates

Replaces acasa with a newer version, and brings back the old one with its data when the new one doesn't work.

**Nothing is signed yet.** Only root on the server can start an update, with a file they trust.

Working today: `sudo acasa update <archive>` replaces acasa with a newer version from a file, and goes back by itself. acasa doesn't look for new versions yet: how it will, and how an admin starts an update in the web interface, is in a [proposed design](../design/2026-12-25-finding-updates.md).

## Rules

- **A separate program, `acasa-updater`, runs the update.** `acasa-hostd` can't supervise its own replacement: if the new one doesn't start, nothing would be left to roll back.
- The updater is tiny and free of dependencies. It lives outside the release folder, and is itself replaced only after a release has proved healthy.
- **`acasa.db` and the state of `acasa-hostd` are one set.** They are copied together and restored together, so the two programs never disagree about an update.
- **The audit log is never restored.** The rollback is recorded in it as a new entry. An older version must accept entries that a newer one wrote.
- **While an update is open in the journal, `acasa-hostd` refuses every change of an admin,** because a rollback would undo it.
- After a restore, `acasa-hostd` compares its state with the real system before it acts.
- Copy the database with `VACUUM INTO`, never as a raw file under WAL.
- Apps keep running during the update.
- **The systemd units belong to the release.** `/etc/systemd/system` has copies of them, so replacing them and `daemon-reload` are steps of their own in the journal, forwards and back.
- **`installation.json` names the version that the data belongs to.** The update writes the new version there before the new programs start, and a rollback writes the old one back. Otherwise a later installation could refuse the right version or accept a wrong one.
- **A new updater must run before it replaces the old one,** and without an open update acasa starts without its help.
- **Only what acasa can't run without may stop it from starting.** A result that can't be written may not.
- `acasa install` and `acasa uninstall` refuse while an update is open.
- `acasad` can write in its own folder, so a program with root rights never follows a link there.

## How it works

The parts, the journal and every step with its reason are in the [design note](../design/2026-12-24-self-update.md). In short:

1. The old version checks the new release and unpacks it into `/var/lib/acasa/releases/<version>`.
2. `acasa-updater` stops `acasad` and `acasa-hostd`, so nothing is written after the copy.
3. It copies `acasa.db` with `VACUUM INTO` to a new file name, and the state of `acasa-hostd` with it.
4. It switches the `current` symlink, the units and `installation.json`, and starts the new programs.
5. It checks whether they work and still know the admins, while nobody else can reach them. If not, it stops them, brings the whole set back, and starts the old version.

The journal says after every power cut whether to go back or to clean up.

The gateway is part of `acasad`, so apps are unreachable during an update, for about 10 to 15 seconds. The new version is closed to visitors until it has proved itself, so nobody loses a change when it goes back.

## When it fails

| Failure | What happens |
| --- | --- |
| The new version doesn't start, hangs, or fails after its database migration | The old version comes back with its data |
| Power cut during the update | At boot, `acasa-updater` reads the journal before the other programs start, and undoes the update, or cleans up if the new version already works |
| That repair can never succeed | acasa stays off, see [what to do by hand](../design/2026-12-24-self-update.md#back) |
| The signature of a downloaded release doesn't match | Nothing changes. Not built yet |

## Why this way

Migrations only go forward, so going back means restoring a copy. An earlier plan copied only `acasa.db`. It was rejected: after a rollback, `acasa-hostd` could hold credentials or plans that `acasad` no longer knows.

A package manager such as `apt` could replace the files, but it can't restore the data that belongs to them, and works differently on every distribution.

## Tests

- `internal/updates/updates_test.go` runs the updater on a folder with a pretended systemd, and stops it after every single change that it makes to a file, forwards and back, then again after every change of the repair.
- `test/vm/update_test.go` runs on every supported system: good updates, new versions that exit, hang, damage the database, lose the admins, delete everything, fill the disk or bring a broken updater, power cuts at many moments, a start on a full disk, and an updater that is killed again and again. After each of them, the owner signs in.
- `internal/hostd/update_test.go`: no change of an admin while an update is open, and one entry in the audit log for each update.

Step 1 is done when a deliberately broken update with a schema migration rolls back cleanly by itself, even when the new `acasa-hostd` can't start.

## Not yet

- Finding, downloading and verifying a new version, the page "Updates" with proof from an admin, and updates at night. The [design](../design/2026-12-25-finding-updates.md) says in which order. The real signing keys and the first release need the owner, see [releases.md](releases.md).
- `acasa doctor` doesn't read the journal or the result of an update yet. `journalctl -u acasa-update -u acasa-recover` shows both.
- `acasa-hostd` doesn't compare its state with the real system yet, because it has no actions for disks and apps.
