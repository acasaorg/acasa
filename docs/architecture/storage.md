# Storage

Status: Partial · Step 2 · Risk: Red · Code: internal/storage, web/src/features/storage

Lists disks. Later it also formats and mounts them, builds Btrfs pools and watches their health. For the admin of the server. This part can destroy data, so every change is a plan that a person confirms.

Working today: the page "Storage" and `GET /api/v1/disks` show admins every disk and what it is used for. **It only looks.** No code changes a disk yet, and everything about plans below is still planned.

## Rules

- **When in doubt, a disk is in use.** An unknown type, a missing value or a signature that nobody can read never looks like a free disk.
- **`acasad` never says that a disk is empty.** Without root it can't know. It says `nothing_found`, and no change may ever rely on that.
- **Every change is a plan first:** `Plan`, then the user's confirmation, then `Apply(planID)`.
- `Apply` re-reads the disks and refuses if anything changed: serial, WWN, size, partition table, mounts or holders.
- Each step is written and `fsync`ed to a journal before it runs.
- Only `internal/storage` calls disk tools: `lsblk --json`, `btrfs-progs`, `smartctl --json`, `wipefs`, `sfdisk`, udev events and systemd mount units. Call them with argument lists, using `--` before positional device and path arguments, never through a shell.
- Btrfs RAID 5/6 is refused, because its developers advise against production use.
- Existing mdadm, ZFS and Btrfs pools are shown read-only in v1.0.
- In v1.1, newly created pools stay labelled "Preview" until the 3-disk hardware test below has passed.
- Say clearly in the interface that a mirror is not a backup.
- A storage change without a VM test for interruption is not finished.

## Looking at the disks

`acasad` runs `lsblk --json --bytes` itself, through `internal/platform`, for at most 10 seconds. It has no root and gets no new rights. `lsblk` then opens no disk: it reads `/sys`, the mounts, and what udev wrote down when the disk appeared.

`internal/storage` judges each disk with its partitions and everything built on them. The strongest use counts:

| Use | When |
| --- | --- |
| `system` | Something on it is mounted at `/`, or below `/boot`, `/efi`, `/etc`, `/usr` or `/var`. Also the other disks of the same Btrfs |
| `pool` | A signature or partition type of ZFS, mdadm, LVM, LUKS, bcache or Ceph, running or not. Also Btrfs on more than one disk |
| `in_use` | Mounted, swap, or held by the kernel. Also everything unclear, which the answer marks with `unclear` |
| `data` | Only known file systems, and nothing uses them |
| `nothing_found` | A real disk with a known connection, which udev has examined and on which it recognised nothing |

- **`nothing_found` isn't "empty".** When signatures contradict each other, for example of ZFS and of an older ext4, udev writes down nothing at all. After a read error it does the same. Such a disk looks like a new one.
- **`lsblk` leaves out the whole device mapper,** so LVM and open LUKS, because systemd hides `/dev/mapper` from `acasad`. So `internal/storage` also reads the `holders` of each device in `/sys/class/block`. If that isn't possible, the disk is unclear.
- systemd hides mounts below `/home` and `/root` from `acasad`. So it also asks `/sys/fs`, which knows every open ext4, XFS, F2FS and Btrfs. For Btrfs it names each disk, also one that udev couldn't read. Another file system that is mounted there shows as `data`.
- An NVMe disk can be in another computer, and `lsblk` doesn't say so. Only when the kernel says `pcie` can it be `nothing_found`.
- Loop devices, memory, CD drives and USB readers without a card are left out. A USB disk of zero bytes that isn't removable is broken: it stays, and is unclear.
- `acasad --fake` shows example disks, and says `fake=true` in its log. `make dev` and `make e2e` use it.

## How a change will work

1. `Plan` returns the exact steps, the disks by model, serial and size, what will be lost, and a single-use challenge tied to `plan_id` that expires after 2 minutes.
2. The user confirms by typing the disk's name and completing step-up verification (passkey, or admin password).
3. `Apply` takes `plan_id` and the proof. `acasa-hostd` verifies the proof itself, re-reads the disks, and refuses if anything changed.
4. Each step goes into the journal before it runs, so a power cut leads to a clear "resume or undo" screen.

**Storage in v1.0 vs v1.1:** v1.0 covers SMART health and single-disk ext4 and Btrfs format and mount. Multi-disk Btrfs pools (`raid1`, `raid1c3`, `raid10`), `mergerfs` and `SnapRAID` move to v1.1 once verified on real 3-disk hardware. Existing mdadm, ZFS and Btrfs pools remain visible read-only.

**Always on (planned):** monthly scrub, SMART checks, and alerts for disk errors, a missing disk or a full pool.

## When it fails

| Failure | What happens |
| --- | --- |
| `lsblk` is missing, fails or takes too long | The page says that the disks can't be read, and offers to try again |
| No connection to the server | The page keeps the last known disks and says how old they are |
| A disk changed between plan and apply | `Apply` refuses, and nothing is written |
| Power cut during a change | The journal leads to a "resume or undo" screen |
| Disk errors, a missing disk or a full pool | An alert. Today only for the disk with acasa's data, and for Btrfs that is mounted, see [notifications.md](notifications.md) |

## Why this way

Btrfs is in every target kernel, and its read-only snapshots make instant app rollback possible. ZFS pool creation was the alternative. It is deferred until after 1.0.

Confidence in Btrfs pools is medium. Change the decision if the fault tests lose data.

## Tests

- `internal/storage/storage_test.go`: real answers of `lsblk` from both systems, which `testdata/record.py` recorded, and odd disks made by hand. Without any one column, a disk is unclear.
- `internal/api/disks_test.go`: who may ask, and what a failure looks like.
- `web/e2e/storage.spec.ts`: the page on a laptop and a phone, also while it waits, without disks, after an error and without the server.
- `test/vm/disks_test.go`: extra disks on both systems, seen through the installed `acasad`, and that looking changes nothing on them.

Storage scenarios that must pass in VMs before anything changes a disk:

- **v1.0 (single-disk ext4 and Btrfs):**
  - Disk removed while writing or formatting
  - Power cut at every journal step
  - Disk replaced by another of the same size between plan and apply
  - Device names swapped after reboot
  - Full disk, read errors and slow disks, using device-mapper fault targets
- **v1.1 (multi-disk pools):**
  - Disk removed during a pool change
  - Full pool
  - Mirror running with one disk, then repaired

**Real hardware (v1.1, before "Preview" is removed from pools):** a mini PC with at least three disks, one on USB. Pull cables, cut power and run for 30 days. VMs cannot imitate bad cables, USB adapters or faulty drive firmware.

## Not yet

- Everything that changes a disk, SMART, and alerts about single disks. The [proposal](../design/2026-12-25-disk-health-and-formatting.md) covers SMART and formatting one disk.
- The page doesn't notice by itself when a disk is plugged in. It asks again when it is opened or looked at.
- Btrfs with a missing disk shows as `data`, because nothing says that it had more.
