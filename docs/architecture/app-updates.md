# App updates

Status: Partial · Step 3 · Risk: Red · Code: internal/catalogue, internal/updates/appupdate, internal/apps

Updates an app and, when something goes wrong, brings back both its code and its data. For everyone who doesn't want to think about updates.

Working today: `internal/catalogue` checks the list of apps, refuses versions that are marked bad, and can decide which part of the servers gets a version first. `internal/updates/appupdate` has the order of an update, its journal and the way back. `internal/hostd/apps_update.go` does the steps, the job `update-app` of `internal/appstore` starts them, and the page of an app has the button. See [the design](../design/2027-01-02-app-updates.md).

How an update is tested and released before a server sees it is in `acasa-apps`: [testing](https://github.com/acasaorg/acasa-apps/blob/main/docs/testing-an-update.md) and [rollout](https://github.com/acasaorg/acasa-apps/blob/main/docs/rollout-and-signing.md).

## Rules

- The order is strict. The rollback point is taken only after the containers have stopped, and before the new version starts.
- During the check, only the health check can reach the app. Otherwise a photo uploaded during the check would be lost in a rollback.
- A rollback restores code and data together.
- The rollback point is never written to. A rollback works on a fresh copy of it.
- If no rollback point is possible, the app isn't updated, and the interface says why.
- The version that ran before may always come back, also when the list has marked it bad since.
- Media libraries outside the app's data folder are never part of a rollback.
- A manual rollback first says exactly which period of data will be lost.
- **What somebody agreed to lose counts only for that moment.** Until the app has stopped, a failure or a power cut leaves the running version in place, and somebody has to ask again. Going back by itself days later would lose what was saved since.
- A version that is marked bad is never installed.

## How it works

`acasad` closes and opens the door. `acasa-hostd` does everything else, and writes each step into a journal before it does it. So an update ends also when `acasad` stops.

1. **Prepare, while the app runs.** Compare the files with the list, check the free space, and pull the images.
2. **Close the door.** Who is still inside has 30 seconds.
3. **Take the containers down.** They end cleanly (`SIGTERM`), so databases write everything to the disk.
4. **Copy the whole folder of the app**, with its data, secrets and version. This copy is never written to.
5. **Start the new version and check it**, behind the closed door.
6. **Open, or go back.** If the check fails: take it down, make a fresh copy of the copy, move the folder of the new version aside, and start the old version. Then open the door. All admins get an alert.
7. **Keep the copy and the failed folder for 7 days.** There is at most one of each for an app.

| Data disk | Cost of the copy |
| --- | --- |
| Btrfs | Moments, and space only for what changes later. Blocks are shared |
| ext4, XFS and others | A real copy. An update needs free space for twice the data |

**Rollout.** Each server decides from a hash of its own random ID whether it belongs to the first 5%, the next 25% or the rest. No tracking is needed. A security fix skips the human tester and the slow rollout.

The button offers only versions that are released to everybody.

## When it fails

| Failure | What the user sees |
| --- | --- |
| Not enough free space, or a file that can't be copied | The update doesn't start, and the old version keeps running |
| The new version doesn't pass its check | The old version is back with its data, and a message says what happened |
| Power cut at any step | The journal says where to continue or what to undo. The app says "Updating" until then |
| The new version fills the disk | Its folder is deleted, and the old version is back from the complete copy |
| Docker is broken | Within half an hour, the app says that the update is stuck. `acasa-hostd` tries again after each start and every 6 hours |
| The old version doesn't start either | The app says that the update is stuck. Nothing is deleted, and "Start" tries again |
| The app has ports outside the gateway | It isn't offered an update, because nobody could keep people out during the check |

## Why this way

Stopping the app before the snapshot costs a short interruption. A snapshot of a running database was rejected, because it may hold half-written data.

A plain copy replaces Btrfs snapshots and restic, which were planned here first. It works on every disk, needs no key and no repository, and no app in the list has much data yet. Apps that do, such as Immich, need another way before they are offered.

## Tests

- [Spike 2](../design/2026-12-24-app-update-and-rollback.md) took Immich from 3.4.3 to 4.0.1, broke it and brought everything back, on Btrfs and on ext4. The old version didn't start on the new version's data, so code and data must go back together.
- Power cut at every step of an app update. See [testing.md](testing.md).
- Step 3 is done when a bad version of each app rolls back automatically with zero data lost.

## Not yet

- Updates without a press, and the slow rollout for them.
- Going back by hand within the 7 days. It will first say which period of data is lost, and ask for the password.
- Apps with much data, and with ports outside the gateway.
- **Known limits:** when the clock jumps ahead by days, the copies go too early. An app whose journal is damaged can't be changed or deleted until somebody removes that file as root. When `acasad` also stops before it has heard how an update ended, and the job is gone, the page says it, but no alert comes.
