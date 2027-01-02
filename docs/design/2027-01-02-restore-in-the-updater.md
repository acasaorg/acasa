# A restore in the updater

Status: built and reviewed · 2 January 2027 · Red · Part of [Roadmap Task 5](../../ROADMAP.md)

The [design of the restore](2026-12-25-backup-and-restore.md#restoring) gives the last step to `acasa-updater`: acasa stays at its version and gets other data. This note says how.

## What was missing

The updater knew only updates. It called a journal with the same version on both sides damaged, and **deleted the release that it came from,** which here is the one that runs. So a restore has its own steps in `internal/updates/restore.go`, with the same journal, lock, units and repair at the start of the server. Everything that refuses to work during an update refuses during a restore, too.

The journal gets the field `restore`. With it, both versions must be the same, and without it they must differ. An older updater calls such a journal damaged, and touches nothing.

## Only moves, no copies

The command puts the new data into `updater/incoming`: `acasa.db`, and, when the server has to wait for its owner or gets back its earlier admins, `state` and `setup.json` of `acasa-hostd`.

| Step | What is true on the disk |
| --- | --- |
| `asked` | Nothing has changed |
| `copy` | acasa is stopped. Some of the old files are in `updater/aside`, the others in their place. **Nothing new is anywhere else than in `incoming`** |
| `switch` | Everything old is in `aside`. What is in its place is new, or nothing |
| `undo` | Going back. What is missing in `aside` is in its place already |
| `undone` | The old data is back, and may have changed since |
| `keep` | The new data works. The old one goes from `aside` to `backup/before-restore`, and the journal stays until it is there |

- **Every move is one rename on one disk,** so a file is always whole and in one of two places. The updater checks first that the folders are on one disk.
- **Chosen instead of second names (hard links),** which the first design wanted. A link needs the same steps back, and while both names exist, SQLite could write through one into the other. Like links, moves need no space, and a damaged old database comes back as it was.
- **The old `-wal` and `-journal` go with the old database,** because they hold changes that aren't in it yet. Going back first deletes what the new database has next to it. Then the old database comes, and then its files, so that a second run never deletes them.
- **`setup.json` moves together with `state`.** `acasa-hostd` deletes the setup code as soon as it finds an admin. Without this, a failed restore of admins would leave a server that nobody can claim.
- **When saving the step `switch` fails, going back begins there, not at `copy`.** The step can be on the disk although its flush failed.
- The journal says from `switch` on whether there was a database, a state and a setup code. When one that was there is missing in `aside`, the updater changes nothing.
- **The data from an earlier restore is replaced only after the new one works.** What a power cut leaves of it is deleted at the next end, because it has password hashes.
- `metrics.db`, the key of the gateway, the certificates for phones and the audit log stay in their place.

The trial is the one of an update: closed to visitors, and `acasad` must answer and say about the admins what the journal expects. That is the same as before, or `waiting` when the command took the admins away.

## When it fails

| Failure | What happens |
| --- | --- |
| acasa doesn't work with the restored data | The data from before is back, and the audit log and the command say why |
| Power cut | `acasa-recover.service` goes back before acasa starts, or finishes when the new data already works |
| The disk is full | Going back only renames, and has the reserve for the journal |
| `aside` has lost something | Nothing changes, and acasa stays off, as for a lost copy in an update |
| The data from before can't get to `before-restore` | acasa runs with the restored data. The journal stays open, and the next start tries again |

## Tests

`internal/updates/restore_test.go` stops after every change to the disk, forwards and back, and again after every change of the repair, also when a flush fails: with and without a database, files next to it and admins, with data that works and data that doesn't. `TestRestore` in `test/vm` does it with the command and a real power cut.
