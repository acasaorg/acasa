# App updates

Status: Partial · Step 3 · Risk: Red · Code: internal/catalogue, internal/updates/appupdate, internal/apps

Updates an app and, when something goes wrong, brings back both its code and its data. For everyone who doesn't want to think about updates.

Working today: `internal/catalogue` verifies Ed25519-signed catalogues and implements deterministic server-ID rollout bucketing (`canary_5` 5%, `early_30` 30%, `full_100` 100%) with immediate security-fix bypass and signed bad-version blocklist refusal. `internal/updates/appupdate` implements fsynced crash-safe update journals and the strict six-step update and automatic rollback state machine (including 2x free-space guard and online warm copy for restic on non-Btrfs disks, closed-door health verification, 7-day immutable rollback retention and pruning, manual rollback lost-data planning, and crash recovery at every step). No program uses either of them yet. The store lets an admin choose a rule for updates and go back to the setup before, but this changes only what is saved, see [apps.md](apps.md).

How an update is tested and released before a server sees it is in `acasa-apps`: [testing](https://github.com/acasaorg/acasa-apps/blob/main/docs/testing-an-update.md) and [rollout](https://github.com/acasaorg/acasa-apps/blob/main/docs/rollout-and-signing.md).

## Rules

- The order is strict. The rollback point is taken only after the containers have stopped, and before the new version starts.
- During the check, only the health check can reach the app. Otherwise a photo uploaded during the check would be lost in a rollback.
- A rollback restores code and data together.
- The rollback point is never written to. A rollback works on a fresh copy of it.
- If no rollback point is possible, automatic updates for that app stay off, and the interface says why.
- Media libraries outside the app's data folder are never part of a rollback.
- A manual rollback first says exactly which period of data will be lost.
- **What somebody agreed to lose counts only for that moment.** Until the app has stopped, a failure or a power cut leaves the running version in place, and somebody has to ask again. Going back by itself days later would lose what was saved since.
- A version that is marked bad is never installed.

## How it works

1. **Preflight and pull, with zero downtime.** Check free space and pull all new image digests while the old app keeps running.
2. **Quiesce.** Run the optional pre-stop hook, then stop the containers cleanly (`SIGTERM`), so databases flush their WAL to disk.
3. **Immutable rollback point.** Take a read-only Btrfs snapshot (`btrfs subvolume snapshot -r`) or a local restic snapshot, and record it in the journal. With restic, step 1 already made a first copy while the old version was running, so this one only adds what changed.
4. **Start and verify behind a closed door.** Start the new version while the gateway shows "Updating, back in a moment".
5. **Open, or roll back.** If the check passes, the gateway lets people in. If not: stop the broken version, rename its data subvolume aside, clone a fresh writable subvolume *from* the untouched read-only snapshot (or restore with restic), start the old digest, and notify the user. Delete the failed copy after 7 days.
6. **Keep the rollback point for 7 days** for a manual rollback.

| Data disk | Rollback point | Cost |
| --- | --- | --- |
| Btrfs | Read-only snapshot of the app's subvolume (`-r`) | Instant |
| ext4, XFS or other | restic copy of the app's data to a local repository, twice: while the app runs, and after it has stopped. Only the second counts | Slower. Needs free space for the copy, and as much again for a rollback |

**Rollout.** Each server decides from a hash of its own random ID whether it belongs to the first 5%, the next 25% or the rest. No tracking is needed. A security fix skips the human tester and the slow rollout.

## When it fails

| Failure | What the user sees |
| --- | --- |
| Not enough free space | The update doesn't start, and the old version keeps running |
| The new version doesn't pass its check | The old version is back with its data, and a message says what happened |
| Power cut at any step | The journal says where to continue or what to undo |
| A problem shows up days later | A manual rollback, within 7 days, with the period of lost data named |
| The app has ports outside the gateway | Its data is marked as at risk during the check |

## Why this way

Stopping the app before the snapshot costs a short interruption. A snapshot of a running database was rejected, because it may hold half-written data.

## Tests

- [Spike 2](../design/2026-12-24-app-update-and-rollback.md) took Immich from 3.4.3 to 4.0.1, broke it and brought everything back, on Btrfs and on ext4. The old version didn't start on the new version's data, so code and data must go back together.
- Power cut at every step of an app update. See [testing.md](testing.md).
- Step 3 is done when a bad version of each app rolls back automatically with zero data lost.

## Not yet

- Wiring `internal/catalogue` and `internal/updates/appupdate` to Docker/Compose (`AppRuntime`), Btrfs/restic commands (`Snapshotter`), `acasa-hostd`, the app gateway maintenance screen, and the manual 7-day rollback UI.
- VM power-cut tests at every update and rollback step.
