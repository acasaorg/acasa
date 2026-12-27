# Disk health, and formatting one disk

Status: goes ahead as recommended, see the [decisions of 27 December](2026-12-27-decisions-for-the-next-steps.md) · 25 December 2026 · Nothing here is built

## Problem

The page "Storage" shows what each disk is used for, and only looks. See [storage.md](../architecture/storage.md). Two things come next: saying that a disk is about to fail, and preparing a new disk. Both need root, so both belong to `acasa-hostd`. The second one can destroy everything that somebody owns.

**This happened elsewhere:** a plan offered the disks of an imported ZFS pool for erasing. ZFS doesn't use the kernel's list of holders and doesn't mount a disk by its name. So a check for "mounted, or held by something" finds nothing, and the disks of a running pool look free. This note must make that impossible.

## What acasad can't know

`acasad` has no root, so `lsblk` tells it only what udev wrote down. When a disk has signatures that contradict each other, for example of ZFS and of an older ext4, udev writes down nothing. After a read error it does the same. Such a disk looks exactly like a new one.

So the answer of `GET /api/v1/disks` is for people to read. **It is never the reason to offer, plan or run a change.** `nothing_found` doesn't mean "empty".

## Part 1: health with SMART

- `acasa-hostd` gets one request, `ListDiskHealth`, without any parameter. It finds the disks itself, so `acasad` never sends a path.
- It runs `smartctl --json` with a fixed list of arguments for each disk, one at a time, with a time limit. It never starts a self-test and never changes a setting of a disk.
- `--nocheck=standby` leaves a sleeping disk asleep. The answer is then the last known one, with its time.
- The exit status of `smartctl` is a set of bits, not success or failure. A disk that is failing gives an answer and an exit status that isn't 0.
- The answer has a few values: the disk's own verdict, temperature, hours, sectors that were replaced or can't be read, and for NVMe the wear and the spare blocks. The raw table stays out of the first version.
- The page says one sentence: healthy, getting worse, failing, or "this disk doesn't say". Many USB adapters pass nothing on, and that must never look like "healthy".
- Health never changes what a disk is used for. A healthy disk isn't a free disk.

## Part 2: formatting one disk

**Only one disk, and only a disk that is proved to be empty.** Pools, and disks with files on them, are not part of this.

### Never offered, never planned, never run

`acasa-hostd` refuses a disk when one of these is true for the disk or any of its partitions. There is no "do it anyway", also not with a password or a passkey.

1. **It belongs to ZFS.** Imported or exported, healthy or degraded, a spare, a log or a cache. One ZFS label is enough, and there are four on each disk, two of them at its end. The partition type of ZFS is enough too, also when no label can be read.
2. It belongs to mdadm, LVM, LUKS, bcache, Ceph or bcachefs, or to a Btrfs with more than one disk, whether that is running or not.
3. It is mounted anywhere, used for swap, or held by the kernel.
4. The server runs from it, or acasa keeps data on it.
5. It has any signature, partition table or partition.
6. It is on the network, or isn't a real disk.
7. **Anything about it is unknown, contradicting or unreadable.** A tool that is missing, fails or takes too long counts as a refusal.

To use a disk of an old pool, its owner first takes it out with the pool's own tools. acasa says so and doesn't offer to do it.

### How emptiness is proved

As root, and each on its own is enough to refuse:

| Question | How |
| --- | --- |
| Which signatures are there? | `wipefs --no-act --json`, which lists all of them. `blkid` gives up when they contradict each other |
| Does the kernel use it? | Open the disk with `O_EXCL`, which fails while it or a partition is claimed. ZFS claims its disks this way too |
| Does ZFS know it? | If the ZFS module is loaded, `zpool status -LP` must work and must not name it. If it is loaded and `zpool` is missing, no disk is offered at all |
| Is there something that no tool knows? | The first and the last 16 MB must be only zeros |
| Is it still the same disk? | Serial number, WWN and size, never the name `sda` |

`O_EXCL` alone is not enough, because an exported pool isn't claimed. Signatures alone are not enough either, because they can be damaged while the pool runs. So every question is asked, every time.

### The steps

1. **Plan.** A new action `FormatDisk` in the fixed list of `MakePlan`, with the serial number, WWN and size of the disk. `acasa-hostd` proves emptiness itself and keeps the plan. The answer names the disk and each step.
2. **Proof.** The admin types the name that is shown, and proves who they are with a passkey or password. See [admin proof](2026-12-24-admin-proof.md). One attempt, two minutes.
3. **Check again.** Right before the first write, every question above is asked again. If one answer differs, nothing is written.
4. **Write.** Take the lock on the disk that udev respects. Write each step to the journal, then do it: the partition table, one partition, Btrfs in it. `mkfs.btrfs` runs without `--force`, so it refuses too when it finds something.
5. **Mount** with a systemd unit by UUID and `nofail`, so that the server also starts without the disk.

**After a power cut** the journal says which step was open. The disk was proved to be empty, so nothing of value is on it, but the proof counts only for the same serial number, WWN and size. acasa offers to finish or to leave the disk alone. It never goes on by itself.

## Tests before it may ship

In virtual machines, on all three systems. Each of these must be refused, and a checksum of the whole disk must be the same afterwards:

- A disk of an imported ZFS pool, as whole disks and as partitions
- The same pool exported, degraded, and with the labels at the start destroyed
- ZFS below an older ext4 signature, so that udev says nothing
- One disk of a stopped mdadm array, of LVM, and of a Btrfs with two disks
- A disk that is mounted in the namespace of another service
- A pool that is imported, or a disk that is swapped, between the plan and the proof

Then a power cut at each step of the journal.

## Choices for the owner

- **Disks with files on them.** This note refuses them. Offering them later needs a list of what will be lost.
- **Used disks that were wiped.** They often aren't zeros, so they are refused too. The way out is to overwrite them on another computer, which is slow and safe.
- **`smartmontools`** isn't on every system. The installer could ask for it, or the page could say that it is missing.
- **When to read SMART.** The proposal is once a day, and when somebody opens the page.

## Not decided

Pools, replacing a disk, scrubs and alerts. Each needs a note of its own.
