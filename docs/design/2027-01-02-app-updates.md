# An app updates, and comes back when that fails

Status: agreed · 2 January 2027 · Red · [Roadmap Task 4](../../ROADMAP.md)

## Goal

When the signed list has a newer version of an installed app, an admin presses "Update". The app is away for a short time and is there again with the new version. If the new version doesn't work, the old one is back by itself, with all data that was saved until the update began. A power cut at any moment ends in one of these two.

## Out of scope

- Updating without a press. The button proves the way first.
- Going back by hand, days later. That is the next change, with the password of an admin, because it loses data. The copy for it is kept already.
- Apps with ports outside the gateway: AdGuard Home, Syncthing and Headscale. Nobody can hold their door closed, so `acasa-hostd` refuses and the page offers nothing.
- The slow rollout. Like installing, updating offers only versions that are released to everybody.
- A stopped app. It has to run first, so that somebody can see whether it works.
- Pools, snapshots of Btrfs, and apps with a lot of data (Task 8). See decision 3.

## Options and decision

### 1. Who does it

- **Chosen: `acasa-hostd` runs the steps, and `acasad` only closes and opens the door.** `internal/updates/appupdate` already has the order, the journal and the way back. So an update ends also when `acasad` stops in the middle.
- **`acasad` runs the steps with small requests:** then root's program would need requests such as "put that copy back", which a taken-over `acasad` could use to bring back old data at any time.

`appupdate` was written before there was a program for it, and does much that `acasa-hostd` doesn't need: the gateway, the first copy while the app runs, the kinds of storage, its own rollout, downloading, and going back by hand. A much smaller package with the same order, journal and recovery replaces it.

### 2. The steps, and the two requests

The job `update-app` in `internal/appstore`, with the subject `app:<id>`:

1. `PrepareAppUpdate` with the signed bytes, like `InstallApp`. `acasa-hostd` checks them, that the version is newer and not blocked, that the app runs, that nothing but the gateway leads to the old or the new version, that the folder can be copied, and the free space. It pulls the images and keeps the checked files of the new version beside the old ones. The app runs all the time, and its own folders aren't touched.
2. `Close`, for at most 30 seconds. After that, the gateway cuts off who is still inside, as before every stop. Only if that fails does the update end with `app_in_use`, and the door opens again.
3. `UpdateApp` with the app and the version. `acasa-hostd` writes each step into its journal before it does it: take the containers down, copy, start the new version, health check. Then it keeps the new version or goes back. From the first line of the journal on, this doesn't depend on the request any more and has time limits of its own.
4. `settle`, as after every job.

**The journal is the truth, not the folder.** While it is open, `GetApp` and `ListApps` say `UPDATING`, also in the moment when the folder of the app has another name. Every other request for this app gets `BUSY`, an update of acasa itself is refused, and `settle` does nothing but counts the app as not ready. So the door stays closed until the end, and opens then also when the job is gone.

**The last result stays in the journal:** an ID, both versions, whether it worked, and why not. `GetApp` returns it. The job remembers which result it found at its beginning. When it runs again after a restart, a newer result is the end of its own update, and it never tries a second time by itself.

After its start, `acasa-hostd` ends an open journal in the background, as soon as Docker answers, and tries again with growing pauses.

### 3. The copy to go back to

- **Chosen: a plain copy of the whole folder of the app, made after its containers are gone.** `/var/lib/acasa/apps/<id>` holds the data and, in `.acasa`, the version, the secrets and the checked files. So code and data always go back together. `cp --archive --reflink=auto` makes it, called by `internal/platform`. On Btrfs and XFS it takes moments and no space at first. On ext4 it is a real copy.
- **restic, as `app-updates.md` said until now:** it needs a repository, a key and memory for each app, and writes everything twice. It saves time only for an app with much data, by a first copy while the app runs. No app in the list has that yet.
- **Snapshots of Btrfs:** instant, but only when the folder is a subvolume on Btrfs. Most servers have ext4 on the system disk, and there are no pools yet.

`cp` never follows links with `--archive`, and the app has stopped, so nothing changes under it. Owners, rights, times, extended attributes, hard links and holes stay. `acasa-hostd` may not make files with the setuid or setgid bit, devices, or file capabilities, and it doesn't get that right for this. If the folder has one, `PrepareAppUpdate` refuses with `APP_DATA_NOT_COPYABLE`, before anything changes.

The copy is called `.acasa-back-<id>-<update>`, with `.part` at the end until it is complete and on the disk. Going back:

1. Take the containers down. If the folder is gone already, they are too.
2. Make a fresh copy of the copy, with `.part`, and flush it. If it doesn't fit, delete the folder of the new version first. Nobody could save anything there.
3. Move the folder of the new version aside as `.acasa-failed-<id>-<update>`.
4. Give the fresh copy the name of the app, and start the old version.

So the copy is never written to, and every step can run twice. `down` and not `stop`, because Docker could otherwise start a container again after a power cut, on data that isn't its own.

**The version that ran before may always start again inside an open journal,** also when the list has blocked it since. A blocked version is the best reason for an update, and without this rule a failed one would leave nothing.

On ext4 an update needs free space for twice the data, plus 256 MB. There is at most one copy and one failed folder for each app: a new update deletes those of the last one, once its own copy is complete. After 7 days both go by themselves, with the images that nothing else needs. Images that a copy names count as needed. "Delete with its data" deletes the copies and the journal before anything else. Uninstalling keeps them.

### 4. When nothing works

If the old version doesn't start either, or the disk is broken, `acasa-hostd` keeps trying for ten minutes. Then the state is `update_stuck`. Nothing is deleted. The page says so and offers "Start", which tries again, and "Delete with its data". An update of acasa itself is possible then, because it may be what helps.

## Thinnest version, in this order

1. `internal/updates/appupdate`: the steps, the journal and the way back, with a power cut at every step in its tests.
2. `internal/platform` and `internal/hostd`: the copy, the two requests, the journal in every answer, and the end of an open one.
3. Deleting after 7 days, and with the app.
4. `internal/appstore`, `internal/api`: the job, the offer and the state.
5. The page of the app: "Update to 2.5.13" with what is new; "Updating…"; then "Updated to 2.5.13", or "The update didn't work. Version 2.5.12 is back with all its data." and why. The store marks an app with an update. An alert tells all admins when one went back.
6. The test website offers an older version, a newer one and a newer one that doesn't work, and the pretended Docker of `--fake` fails its check for that one.

## How it fails

| What | What happens | Can data be lost |
| --- | --- | --- |
| No internet, a wrong signature, no space, a file that can't be copied | Ends before the door closes. The app never stopped | No |
| Somebody is inside for longer than 30 seconds | They are cut off | What they were just sending, as with every stop |
| The containers don't go down | The old version starts again, and the door opens | No |
| The disk is full during the copy | The half copy goes, then the old version starts | No |
| The new version doesn't start, or doesn't pass its check | The old one comes back | Nothing from before the update |
| Power cut before the new version starts | The old version starts on its own data | No |
| Power cut after that, before the journal says that the check passed | The old one comes back from the copy | Nothing from before the update |
| Power cut after that | The new version stays | No |
| Power cut, or a full disk, while going back | Going back goes on | No |
| The old version doesn't start either | `update_stuck`, see decision 4 | No |
| `acasad` stops in the middle | `acasa-hostd` ends the update. The job finds the result and opens the door | No |
| Two admins press at once | One job | No |
| Docker doesn't start after a power cut | The journal waits. The app says `updating`, and the door stays closed | No |
| acasa itself goes back to a version that doesn't know app updates | Can't happen with an open journal, because neither starts while the other is open | No |
| A taken-over `acasad` leaves the door open during the check | What people save then is lost if the update goes back. It could also just drop what they send | Only what is saved in that minute |

## Done when

In a virtual machine with Docker, on Debian 13 and Ubuntu 26.04, and with `--fake` in `make e2e`:

1. Uptime Kuma runs with an older version, and its data holds a file of ours. After "Update", the new version answers on the same port, the file is there, and members still have the app.
2. A version whose health check fails: the old one is back by itself, with a file that was written right before the update, and without one that was written during the check. The page says so, and there is an alert.
3. During the update, the port answers `app_closed`, also after `acasad` restarts. That restart neither ends the update nor starts a second one.
4. The machine loses power in every step, also while going back. Afterwards either the new or the old version runs, with the data from before, and the door opens.
5. A full disk during the copy changes nothing.
6. A folder with a link to `/etc/shadow`, a hard link, a hole, a pipe and files of other users comes back the same after a failed update, and nothing of `/etc` is in it. One with a setuid file is refused before the app stops.
7. After 7 days (with a changed clock), both folders and the old image are gone. After "Delete with its data", at once.

## What the checks found

Two agents of two models read the first version. Both agreed with the three choices. They found what is corrected above: a power cut while going back would have left the app stopped for good, members would have lost it in the moment when its folder has another name, an `acasad` that restarts would have thrown away a good version and then tried again, a blocked old version couldn't have come back, half copies would have stayed, and a stuck update had no way out. They also found that `acasa-hostd` can't copy setuid files, and that AdGuard Home isn't the only app with other ports.

A third agent read the finished code. It found no way to lose the data from before an update, but a new version that fills the disk would have left no space even for the journal, and the door stayed closed when an app was just restarting at the end of its update. Both are corrected, and have tests.

## For the owner

`app-updates.md` named Btrfs snapshots and restic. Until there are pools and apps with much data, one plain copy replaces both. That is easy to change later, because only the step that makes the copy knows how it is made.
