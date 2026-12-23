# App update and rollback

Status: done · 24 December 2026 · [Spike 2](https://github.com/acasaorg/acasa/issues/6)

## Problem

Can a broken app update be undone, with code and data together, on Btrfs and on ext4?

## What was tried

Immich 3.4.3 with ten real photos and an album, updated to 4.0.1, on throwaway GitHub machines. This update also moves the database from Postgres 14 to 19. A small gateway stood in front, with a door that can be closed. Then the new version was broken on purpose: its photos deleted and a database file overwritten. The code is on the branch `spike/files`, which is never merged.

## Results

**It works on both.** After the rollback, every photo has the same checksum, the album is there, and names, owners, rights and content of all files are the same as before the update.

| | Btrfs snapshot | ext4 with restic |
| --- | --- | --- |
| Rollback point for 1.3 GB, app stopped | 0.04 s | 2.6 s, after a first copy while the app still ran |
| First copy, app still running | Not needed | 32 s |
| Going back | 0.03 s | 8.6 s |
| Extra space for the rollback point | Almost none at first, grows with every change | 1.2 GB. A full copy, as photos and videos don't compress |

Stopping took 2 to 4 seconds, and starting the new version 13 to 22 seconds. Downloading took 40 to 48 seconds, and the old version was still reachable afterwards. These are the numbers of two runs, [one with 1 GB more data](https://github.com/acasaorg/acasa/actions/runs/51464029303) and [one without](https://github.com/acasaorg/acasa/actions/runs/51462845868).

- **A rollback of only the code is impossible.** The old version didn't start on the data of the new one. So the data has to go back too.
- An upload through the gateway during the check got `503`, and the health check could reach the app directly.
- The read-only snapshot refused a write, and was unchanged after the rollback.

## Decision

- Keep the order from [app-updates.md](../architecture/app-updates.md).
- **On ext4 and other filesystems, copy twice:** once while the old version still runs, and again after it has stopped. Only the second is the rollback point. The first makes the interruption short, because restic then copies only what changed.
- **Check for free space first.** Without Btrfs, an update needs as much free space as the app's data, once for the copy and once more for a rollback, because the broken data is kept for 7 days.
- **Say so before an update on ext4,** when the app holds a lot of data.

## Still open

- The numbers come from a fast machine with few files. Measure again on a real small server with many photos.
- When the photos are in a shared folder instead of the app's own, a rollback of the database doesn't touch them. The database may then know fewer photos than the folder holds. Try it with Immich in step 3.
- Power cuts at every step, and the journal. They belong to step 3.
