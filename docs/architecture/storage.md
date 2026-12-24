# Storage

Status: Partial · Step 2 · Risk: Red · Code: internal/storage

Lists disks, formats and mounts them, builds Btrfs pools and watches their health, for the admin of the server. This part can destroy data, so every change is a plan that a person confirms.

Working today: `internal/storage` parses `lsblk --json`, `smartctl --json`, Btrfs (`filesystem show` and `device stats`), read-only `mdadm` (`/proc/mdstat`) and ZFS (`zpool list`), enforces `Plan` -> identity re-verification -> journaled `Apply` / `Resume`, refuses RAID 5/6 and protected/mounted disks, and renders UUID-bound systemd `.mount` units.

## Rules

- **Every change is a plan first:** `Plan`, then the user's confirmation, then `Apply(planID)`.
- `Apply` re-reads the disks and refuses if anything changed: serial, WWN, size, partition table, mounts or holders.
- Each step is written and `fsync`ed to a journal before it runs.
- Only `internal/storage` calls disk tools: `lsblk --json`, `btrfs-progs`, `smartctl --json`, `wipefs`, `sfdisk`, udev events and systemd mount units. Call them with argument lists, using `--` before positional device and path arguments, never through a shell.
- Btrfs RAID 5/6 is refused, because its developers advise against production use.
- Existing mdadm and ZFS pools are shown read-only.
- Pools stay labelled "Preview" until the hardware test below has passed.
- Say clearly in the interface that a mirror is not a backup.
- A storage change without a VM test for interruption is not finished.

## How it works

1. `Plan` returns the exact steps, the disks by model, serial and size, what will be lost, and a single-use challenge tied to `plan_id` that expires after 2 minutes.
2. The user confirms by typing the disk's name and completing step-up verification (passkey, or admin password).
3. `Apply` takes `plan_id` and the proof. `acasa-hostd` verifies the proof itself, re-reads the disks, and refuses if anything changed.
4. Each step goes into the journal before it runs, so a power cut leads to a clear "resume or undo" screen.

**Pool types in v1:** single, RAID 1, RAID 1 with three copies (`raid1c3`), RAID 10.

**Always on:** monthly scrub, SMART checks, and alerts for disk errors, a missing disk or a full pool.

## When it fails

| Failure | What happens |
| --- | --- |
| A disk changed between plan and apply | `Apply` refuses, and nothing is written |
| Power cut during a change | The journal leads to a "resume or undo" screen |
| Disk errors, a missing disk or a full pool | An alert |

## Why this way

Btrfs is in every target kernel, and its read-only snapshots make instant app rollback possible. ZFS pool creation was the alternative. It is deferred until after 1.0.

Confidence in Btrfs pools is medium. Change the decision if the fault tests lose data.

## Tests

Storage scenarios that must pass in VMs:

- Disk removed while writing, and during a pool change
- Power cut at every journal step
- Disk replaced by another of the same size between plan and apply
- Device names swapped after reboot
- Full pool, read errors and slow disks, using device-mapper fault targets
- Mirror running with one disk, then repaired

**Real hardware, before "Preview" is removed:** a mini PC with at least three disks, one on USB. Pull cables, cut power and run for 30 days. VMs cannot imitate bad cables, USB adapters or faulty drive firmware.

## Not yet

- Wiring `internal/storage` into `acasa-hostd` gRPC endpoints with passkey/password step-up proof and an `os/exec` command runner inside VMs.
- Partitioning (`sfdisk`), enabling `.mount` units, pool replace/repair, udev watching, SMART/full-pool alert scheduling, monthly scrub timer, VM interruption and device-mapper fault tests, and the web storage screens (only `PlanCreatePool` is implemented so far).
