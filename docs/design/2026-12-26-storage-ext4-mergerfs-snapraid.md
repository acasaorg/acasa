# Storage: Btrfs, ext4, mergerfs and SnapRAID

Date: 2026-12-26 · Status: goes ahead, in the order of the [decisions of 27 December](2026-12-27-decisions-for-the-next-steps.md) · Risk: Red · See [storage.md](../architecture/storage.md)

## Problem

[storage.md](../architecture/storage.md) currently plans single disks and Btrfs pools (single, RAID 1, `raid1c3`, RAID 10). Many home servers, however, accumulate mixed-size drives over time (for example 4 TB + 8 TB + 12 TB) for large media and personal file libraries where:

- Formatting every drive into a mirror wastes capacity or requires wiping existing data disks.
- Btrfs RAID 5/6 is permanently refused ([non-goals.md](../non-goals.md)).
- Users also want plain `ext4` for simple standalone data disks and as member disks for pooled file storage.

## Decision

Support four storage building blocks under the same `Plan -> Confirm -> Apply(planID)` journaled model in `internal/storage` and `acasa-hostd`, rolled out in three phases:

1. **Phase A — Single disks (`btrfs` and `ext4`) + SMART:** Format and mount standalone disks as either `btrfs` (recommended for apps and instant snapshot rollback) or `ext4` (simple standalone data disk or future `mergerfs` member). See [2026-12-25-disk-health-and-formatting.md](2026-12-25-disk-health-and-formatting.md).
2. **Phase B — Btrfs pools:** Multi-disk `btrfs` pools (`single`, `raid1`, `raid1c3`, `raid10`) with monthly scrub and missing-device/read-only alerts.
3. **Phase C — `mergerfs` + `SnapRAID` media/file pools:**
   - **`mergerfs`** joins two or more mounted `ext4` or `btrfs` data disks into one unified folder via a managed systemd mount unit (`# Managed by acasa.`). Existing files on member disks stay readable directly on each individual disk even if other drives fail.
   - **`SnapRAID`** adds scheduled snapshot-based parity and bitrot scrubbing over a `mergerfs` pool's member disks, using one or more dedicated parity disks.

## Rules and safety boundaries

1. **No databases or Docker on `mergerfs`:** `mergerfs` is FUSE-based and must never hold `/var/lib/acasa/core` (`acasa.db`, `metrics.db`) or Docker app volumes/databases. The UI labels `mergerfs` pools clearly as **Media & file storage**, while apps and `core` stay on native `btrfs` or `ext4`.
2. **Same-mount staging (`EXDEV`):** When a user stores files on a `mergerfs` pool, `acasa-filed` stages uploads and trash inside that same pool mount so atomic no-replace moves succeed without `EXDEV`.
3. **Parity disk sizing and isolation:** Every SnapRAID parity disk must be formatted as a dedicated `ext4` (or `xfs`/`btrfs` with `nodatacow`) disk at least as large as the largest data disk in the array, and must never be included in the `mergerfs` union mount.
4. **Scheduled sync and scrub, not real-time RAID:**
   - Managed systemd timers run `snapraid sync` (daily) and `snapraid scrub` (weekly, bounded percentage) as root through `acasa-hostd` / dedicated units.
   - `sync` aborts safely (instead of overwriting parity) if deleted or updated file counts exceed a conservative threshold, raising an admin alert through `internal/notifications` so the admin reviews before confirming a sync.
   - Any silent data error found by `scrub` or missing disk raises a `critical` alert.
   - The UI states plainly that **SnapRAID parity is not a backup** and only protects files present at the last successful sync.
5. **Typed execution only:** Only `internal/storage` calls `mkfs.ext4`, `mkfs.btrfs`, `mergerfs` (via systemd mount unit), and `snapraid` with explicit argument lists (`--` before paths/devices), never through a shell. All generated config (`/etc/acasa/snapraid.conf`) and systemd units carry `# Managed by acasa.` and are replaced atomically via journaled plans.
6. **Host package availability:** On Debian 13 and Ubuntu 26.04, `mergerfs` and `snapraid` options appear only when the binaries are present (reported by `internal/storage` / `acasa doctor`), without silently installing host packages without consent.

## Plan, confirm and recovery

- **Create / grow `mergerfs` pool:** `Plan` verifies every member disk is a managed `ext4`/`btrfs` data mount (not `system`, not `pool`, not parity), writes the systemd mount unit to the journal, mounts the pool, and enables it. Member disks are **not wiped** when joined.
- **Enable / modify SnapRAID:** `Plan` verifies parity disk identity (serial, WWN, size ≥ largest member data disk), writes `/etc/acasa/snapraid.conf`, formats the parity disk only after typed confirmation + admin step-up proof, runs the initial `sync` as a tracked job, and enables the `sync`/`scrub` timers.
- **Guided `fix` recovery:** After replacing a failed data disk, `Plan` verifies the new disk's identity, formats it, and runs `snapraid fix -d <name>` as a tracked job with progress.

## Tests required before shipping Phase C

- Unit tests in `internal/storage` for `snapraid.conf` rendering, parity-size enforcement, delete-threshold refusal, and `lsblk`/mount classification of `mergerfs` and parity disks.
- VM tests in `test/vm` on Debian 13 and Ubuntu 26.04 covering:
  - Power cut at every journal step of creating a `mergerfs` pool and formatting a parity disk.
  - Device name swap across reboot (mounts pinned by UUID/PARTUUID, never `/dev/sdX`).
  - Removing one data disk from a 3-disk `mergerfs` + SnapRAID pool, confirming surviving disks stay readable, replacing the disk, and restoring files via `snapraid fix`.
  - Delete-threshold abort raising an admin alert without corrupting parity.

## OS image base note

`acasa-os` (future read-only ISO) stays on **Debian** (not Alpine) because `acasa` relies on `systemd` (`acasa-filed@.socket`, `acasad.socket`, `ProtectSystem=strict`, `systemd-sysupdate`) and Debian's native packaging for `btrfs-progs`, `mergerfs`, `snapraid`, `smartmontools`, Samba, and GPU drivers.
