# Self-update

Status: Partial · Step 1 · Risk: Red · Code: cmd/acasa-updater, internal/release, internal/updates, internal/selfupdate, internal/lists, web/src/features/selfupdate

Replaces acasa with a newer version, and brings back the old one with its data when the new one doesn't work.

Working today, with a website for tests: acasa looks for a new version, an admin starts the update on the page "Updates" or with `sudo acasa update`, and it goes back by itself. `sudo acasa update <archive>` takes a file. **There is no release yet,** so a normal build says that it doesn't look for updates.

## Rules

- **A separate program, `acasa-updater`, runs the update.** `acasa-hostd` can't supervise its own replacement: if the new one doesn't start, nothing would be left to roll back.
- The updater is tiny and free of dependencies. It lives outside the release folder, and is itself replaced only after a release has proved healthy.
- **`acasa.db` and the state of `acasa-hostd` are one set.** They are copied together and restored together, so the two programs never disagree about an update.
- **The audit log is never restored.** The rollback is recorded in it as a new entry. An older version must accept entries that a newer one wrote.
- **While an update is open in the journal, `acasa-hostd` refuses every change of an admin,** because a rollback would undo it. A damaged journal refuses them too, except for `sudo acasa admin reset` and the setup after it, once the updater doesn't run: see the [design note](../design/2026-12-24-admin-proof.md#the-way-back-in).
- After a restore, `acasa-hostd` compares its state with the real system before it acts.
- Copy the database with `VACUUM INTO`, never as a raw file under WAL.
- Apps keep running during the update.
- **A restore uses the same journal, but other steps:** the version stays, and the data is only moved. See the [note](../design/2027-01-02-restore-in-the-updater.md).
- **The systemd units belong to the release.** `/etc/systemd/system` has copies of them, so replacing them and `daemon-reload` are steps of their own in the journal, forwards and back.
- **`installation.json` names the version that the data belongs to.** The update writes the new version there before the new programs start, and a rollback writes the old one back. Otherwise a later installation could refuse the right version or accept a wrong one.
- **A new updater must run before it replaces the old one,** and without an open update acasa starts without its help.
- **Only what acasa can't run without may stop it from starting.** A result that can't be written may not.
- `acasa install` and `acasa uninstall` refuse while an update is open.
- **`acasa-hostd` decides alone which archive may run.** It reads the list from the folder of `acasa-lists.service` itself, takes version, size and checksum from it, and never opens a file of `acasad`. See [releases.md](releases.md).
- **One proof counts for one version, for one hour.** It is gone when `acasa-hostd` restarts, when the admin who gave it is removed, and when a newer list withdraws the version or has another archive for it.
- The question for new versions says nothing about the server: no ID, and no version.
- What is new in a version is plain text. acasa never shows it as HTML.
- `acasad` can write in its own folder, so a program with root rights never follows a link there.

## How it works

The parts, the journal and every step with its reason are in the [design note](../design/2026-12-24-self-update.md). In short:

1. The old version checks the new release and unpacks it into `/var/lib/acasa/releases/<version>`.
2. `acasa-updater` stops `acasad` and `acasa-hostd`, so nothing is written after the copy.
3. It copies `acasa.db` with `VACUUM INTO` to a new file name, and the state of `acasa-hostd` with it.
4. It switches the `current` symlink, the units and `installation.json`, and starts the new programs.
5. It checks whether they work and still know the admins, while nobody else can reach them. If not, it stops them, brings the whole set back, and starts the old version.

The journal says after every power cut whether to go back or to clean up.

**From a new version to its start:**

1. Once a day at a random time, and on "Look now", `internal/selfupdate` asks `acasa-hostd` for the lists with `GetLists`. `acasa-hostd` writes the file `look-for-lists`, and `acasa-lists.path` starts `acasa-lists.service`. This is `acasa fetch-lists`, a program without rights and with a folder of its own. It loads the list of versions and the list of apps, at most once a minute. `acasa-hostd` reads only plain files there, with a limit on their size, and gives them to `acasad` to show. An admin who switched off the daily look isn't overruled: then only "Look now", the store and an installation ask.
2. The admin gives the password. `acasad` sends only the version to `acasa-hostd` with `MakePlan`, and the proof with `ConfirmPlan`.
3. A [job](activity.md) downloads the archive and passes it on with `SendRelease`. After a break it goes on where it stopped. The page can stop it with `CancelUpdate`.
4. When the checksum is right, `acasa-hostd` writes the file `start-update`. `acasa-get-update.path` sees the change and starts `acasa-get-update.service`, which runs `acasa update --downloaded`. So `acasa-hostd` needs no right to start units, and a start of the server never starts an update.
5. The job waits for the new entry in the audit log, also after `acasad` was replaced. The page shows this entry until an admin has seen it.

**The progress** comes with `job` events, and only they count while the job runs. An answer or an `updates` event also holds the job, but the server can have put it together before the last news of the job. The page then keeps the job that it heard of (`web/src/server.ts` and `features/live/live.ts`), or the progress would go back, and stay there when the connection stands still.

**An open page** hears `updating` shortly before the server goes away. When the connection then breaks, it says so, asks `/api/v1/health` every second, and loads again. After 10 minutes it says that somebody has to look at the server.

In the terminal, `sudo acasa update` checks the same list, remembers the same number, and downloads the archive itself (`internal/installer/newest.go`). It stops after an hour, because no other command can change the installation meanwhile. The same command then goes on where it was.

The gateway is part of `acasad`, so apps are unreachable during an update, for about 10 to 15 seconds. The new version is closed to visitors until it has proved itself, so nobody loses a change when it goes back.

## When it fails

| Failure | What happens |
| --- | --- |
| The new version doesn't start, hangs, or fails after its database migration | The old version comes back with its data |
| Power cut during the update | At boot, `acasa-updater` reads the journal before the other programs start, and undoes the update, or cleans up if the new version already works |
| That repair can never succeed | acasa stays off, see [what to do by hand](../design/2026-12-24-self-update.md#back) |
| GitHub hasn't answered for a week | `acasa-hostd` approves no update and installs no app, because somebody may be hiding a newer list. What is installed goes on. The page and `sudo acasa doctor` say why |
| `acasa-lists.service` can't start | The old list doesn't count as a new one, and `sudo acasa doctor` names the service |
| GitHub refuses because it is asked too often | Each look waits longer, up to an hour |
| The list has a mistake, or isn't one | Nothing changes. The page says so, and it is in the audit log |
| The list is older than one that the server knows | Nothing changes. GitHub's cache is some minutes behind |
| The archive isn't the one in the list | `acasa-hostd` deletes it, and it is in the audit log |
| The download takes longer than an hour, or `acasa-hostd` restarts | The page asks for the password again, and the download goes on where it was |
| The archive can't be unpacked, there is too little space by then, or another command holds the lock | Nothing changes, and the page says why. The archive is deleted |
| Looking hasn't worked for a week | A line on the home page of the admins |

## Why this way

Migrations only go forward, so going back means restoring a copy. An earlier plan copied only `acasa.db`. It was rejected: after a rollback, `acasa-hostd` could hold credentials or plans that `acasad` no longer knows.

A package manager such as `apt` could replace the files, but it can't restore the data that belongs to them, and works differently on every distribution.

## Tests

- `internal/updates/updates_test.go` runs the updater on a folder with a pretended systemd, and stops it after every single change that it makes to a file, forwards and back, then again after every change of the repair.
- `test/vm/update_test.go` runs on every supported system: good updates, new versions that exit, hang, damage the database, lose the admins, delete everything, fill the disk or bring a broken updater, power cuts at many moments, a start on a full disk, and an updater that is killed again and again. After each of them, the owner signs in.
- `internal/hostd/update_test.go`: no change of an admin while an update is open, and one entry in the audit log for each update.

- `internal/selfupdate`: a real `acasa-hostd` and a website of the test, with wrong lists, another archive, a damaged part, a download that is cut off, and a restart of `acasad` in the middle.
- `internal/hostd/release_test.go`: everything that `acasa-hostd` refuses, and when an approval ends.
- `test/vm/find_updates_test.go`: an update through the API, another archive, two versions that go back, a power cut during the download, and `sudo acasa update`.
- `web/e2e/updates.spec.ts`: the page, the question for the password, and how an open page comes back. The test does the part of `acasa-updater`.

Step 1 is done when a deliberately broken update with a schema migration rolls back cleanly by itself, even when the new `acasa-hostd` can't start.

## Not yet

- Updates at night, see the [design](../design/2026-12-25-finding-updates.md).
- The first release. It needs the owner, see [releases.md](releases.md).
- An update that starts in the terminal isn't announced to open pages. They show a broken connection, and go on when it is back.
- `acasa-hostd` doesn't compare its state with the real system yet, because it has no actions for disks and apps.
