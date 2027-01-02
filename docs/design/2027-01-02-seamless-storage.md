# Storage that grows from one disk to a pool

Date: 2027-01-02 · Status: the owner agreed to the direction on 2 January 2027 and asked for both modes, mixed sizes and combining. Checked by three agents with two models on the same day, and corrected. Not built · Risk: Red · See [storage.md](../architecture/storage.md)

## Goal

Somebody who has never heard of a file system plugs in a disk, answers one question, and has storage. Later they plug in a second disk, press "Protect my files", and nothing moves or stops. Somebody who knows Btrfs can choose every part of it, on the same screen.

This note joins [formatting one disk](2026-12-25-disk-health-and-formatting.md) and [pools](2026-12-26-storage-ext4-mergerfs-snapraid.md) into one way of working. All of it comes before v1.0, in the order of [ROADMAP.md](../../ROADMAP.md): one disk is task 10, the rest are 10b to 10d. What task 10 writes to a disk decides whether that disk can grow later, so both are designed together.

## Out of scope

- Creating ZFS, mdadm or LVM, and Btrfs RAID 5/6
- Moving the system disk into a pool
- SSD caches in front of slow disks, and automatic spare disks

## The idea: one storage, not many pools

A person sees a **storage** with a name, such as "Home". It has one or more disks of any size, and one of two modes:

| Mode | What it means | On the disk |
| --- | --- | --- |
| **Protected** | Everything **in this storage** exists twice, on two disks. Any one disk may break | Btrfs, data and metadata `raid1` |
| **Full capacity** | Every disk counts fully. If one breaks, expect to lose everything | Btrfs, data `single`, metadata `raid1` (`dup` on one disk) |

With one disk there is no choice, and the screen says "not protected". With two or more, acasa recommends "Protected" and shows the space of both modes next to each other. The words pool, RAID, subvolume and balance appear only under "Advanced".

**The mode can change at any time, in both directions, while apps run.** "Protected" needs room for a second copy. If there isn't enough, acasa says how much is missing and which disk would be enough. What is still on the system disk isn't protected by this, and the page lists it. Another home-server system with the same two modes, built on ZFS, can't go back from protected without erasing everything, and with several SSDs can't go to it either.

### Disks of different sizes

Each disk is used as far as possible, not only as far as the smallest. For "Protected" the space is half of everything, but never more than all disks except the largest one:

| Disks | Full capacity | Protected | If each disk counted like the smallest, one set aside |
| --- | --- | --- | --- |
| 4 + 8 TB | 12 TB | 4 TB, and 4 TB wait for another disk | 4 TB |
| 2 + 2 + 4 + 4 TB | 12 TB | 6 TB | 6 TB |
| 4 + 8 + 12 TB | 24 TB | 12 TB | 8 TB |
| 4 × 8 TB | 32 TB | 16 TB | 24 TB |

The last line is the honest weak side: with equal disks, two copies give less than one parity disk. Only the media library below gives that space, and not for apps.

SSDs and hard disks can share a storage, but everything then runs at the speed of the slow one. So acasa recommends two: a fast one for apps, and a large one for files.

### A new disk

When acasa sees a new disk, it asks what it is for, and recommends one answer:

| Answer | What acasa does | Recommended when |
| --- | --- | --- |
| **Protect my files** | Adds the disk to the storage and keeps two copies of everything | There is a storage that isn't protected |
| **More space** | Adds the disk to the storage, in the same mode | The storage is protected, or has full capacity on purpose |
| **Keep my files on it** | Opens the disk only for reading, copies the files into the storage, and compares them. Erasing the disk is a separate question afterwards | The disk has files, and there is room for them |
| **Use this storage again** | Opens a storage that acasa made on another server or before a new installation. Nothing is erased | acasa recognises its own storage |
| **Keep it separate** | A second storage of its own | There is no storage yet |
| **Backups** | A place for [backups](../architecture/backups.md), never part of a storage | The disk is on USB |

Before anything is written, the screen says how much space there will be, and how many disks may break without losing files. Example: "4 TB and 8 TB: 4 TB for your files, and one disk may break. 4 TB stay unused until you add another disk."

A USB disk is never recommended for a protected storage, because its cable and adapter can drop it at any moment. Under "Advanced" it is possible, with that sentence next to it.

"Protect my files" appears only when the new disk is large enough for what is already there.

### Combining storages

Btrfs can't join two file systems that both hold files. Nothing else can do it in place either, except for showing them as one. So "combine" can mean four things, and the screen offers the first that fits:

| What the person wants | What acasa does | Erased? |
| --- | --- | --- |
| **See everything in one place** | Nothing on the disks. Files shows the folders of all storages in one list, and each keeps its own mode | No |
| **Move to another storage** | Moves one app or folder, for example from the slow storage to the fast one | No |
| **Make one storage out of two** | Moves everything from B to A. Then asks a second time, erases the disks of B, and adds them to A | B, after the check |
| **Join disks that are full of media** | Makes a media library of disks that acasa formatted. Files are moved only within their own disk | No |

Combining is nothing but moving everything, followed by adding empty disks. So moving is built and tested first.

Rules for a move:

- It starts only when A has room, in the mode of A. It never makes room by giving up the protection of B. When B is protected and A isn't, acasa warns.
- **One app or folder at a time, each in the same order:** copy while it runs, stop it, copy the rest, compare, switch to A, start, check. The journal says how far each one is. B's copy becomes read-only at the switch, and stays.
- **Stopping halfway loses nothing:** what was switched stays on A, the rest stays on B. Going back after the switch is another move, because B's copy doesn't have what was written since.
- It keeps owners, rights, access lists and extended attributes. It isn't the copy that [Files](../architecture/files.md) uses between disks, because that one drops them. The trash moves too. The points for going back to an older app version don't, so a move waits until no update can be taken back any more, or the person gives that up.
- acasa writes the new place into apps, shares and rights by itself. Paths that somebody typed elsewhere change, and the plan lists the old and the new ones.

**Erasing B needs a new plan and a new proof,** because the first ones are long gone after hours of copying. Only a Btrfs that is in acasa's own record may be erased, by its UUID and the ID of each disk, and only while it isn't mounted. Every other pool stays refused.

A media library refuses disks on which two different files have the same path, because only one of them would be seen. The plan lists them.

Never combined: a storage with a pool of ZFS or mdadm. Files can be copied from there, and that pool is never erased.

**Splitting is the way back:** taking a disk out of a storage is possible whenever the rest has room for the files.

## Which technology, and why

| | Btrfs, two copies | mergerfs with SnapRAID | ZFS | mdadm and LVM, as Synology does |
| --- | --- | --- | --- | --- |
| Grows by one disk of any size | Yes | Yes | Mixed sizes not in a release yet | Yes, with many steps |
| Finds and repairs rotten data | Yes, when reading | Only when it scrubs | Yes | Finds it only with Btrfs on top |
| Protects at once | Yes | No, only what the last sync saw | Yes | Yes |
| Good for apps and databases | Yes | No | Yes | Yes |
| In the kernel of every target system | Yes | Runs as a program | No | Yes |

**Btrfs is the one default,** for one disk and for many. It is the only choice that goes from one disk to two copies while in use, and [app rollback](../architecture/app-updates.md) is designed around its snapshots. Its own [status page](https://btrfs.readthedocs.io/en/latest/Status.html) says OK for RAID1 and RAID10, and unstable for RAID56.

**mergerfs with SnapRAID is the second kind, "Media library".** acasa offers it only when it gives more space, and says what it costs:

| Disks | Two copies | Media library, one parity disk |
| --- | --- | --- |
| 4 + 8 TB | 4 TB | 4 TB, so not offered |
| 4 + 8 + 12 TB | 12 TB | 12 TB, so not offered |
| 4 + 4 + 8 + 8 TB | 12 TB | 16 TB |
| 4 × 8 TB | 16 TB | 24 TB |

It never holds apps, databases or the only copy of photos. Files that changed since the last sync aren't protected. Its folders are plain folders and not subvolumes, because SnapRAID doesn't look into a subvolume: the files there would have no protection at all.

**ZFS stays read-only.** Mixed disk sizes (AnyRAID) were [merged on 4 November 2026](https://github.com/openzfs/zfs/pull/17567) and are in no release. So far they only make copies, without parity. Look again once they have been in a stable release for a year.

**bcachefs is out,** because it left the kernel. So is [NonRAID](https://github.com/qvr/nonraid), the open copy of Unraid's driver: a kernel update must never be able to take away somebody's files.

## What task 10 must already get right

These can't be changed later without moving all files. So they count from the first formatted disk:

1. **Btrfs is the default.** ext4 is under "Advanced", with the sentence "This disk can't be protected with a second one later".
2. **One partition, which leaves the last 1 GB free.** A new disk "of the same size" is often a little smaller, and `btrfs replace` refuses a smaller one.
3. **The path belongs to the storage, not to the disk:** `/srv/acasa/<id>`, with `apps/<app>` and `folders/<name>` in it. Adding, replacing or removing a disk never changes a path. Today the place of app data is fixed to `/var/lib/acasa/apps`, in the Compose file, the safety check and the unit of `acasa-hostd`. That becomes a list of allowed places, which only `acasa-hostd` keeps.
4. **Each app and each shared folder is a subvolume of its own,** so each can have snapshots. Snapshots lie outside them. `acasa-hostd` makes the folders for uploads and trash in each new one.
5. **No file without checksums.** Files marked `nodatacow` have none, so nobody can tell which of two different copies is right. acasa never sets the mark, and looks for it before a storage becomes protected.
6. **Opened by acasa, not by the system.** The system's own mount waits for all disks of a Btrfs, and so never opens one with a disk missing. So the storage service finds the disks by UUID, compares them, and mounts. Never by `/dev/sda`.
7. **A missing storage can't fill the system disk.** Its folder is then empty, locked (`chattr +i`), and refuses writes.
8. **Docker never starts an app by itself.** Catalogue apps say `restart: unless-stopped`, so today Docker starts them before anybody has looked at the disks. `acasa-hostd` changes that line in the file it writes, and starts each app once its storage is open. It also has to restart one that crashed.
9. **The list of disks is kept twice:** on the system disk and in the storage itself. It says which disks belong to it, and whether it was written to without one. It is never rolled back with an update of acasa or restored from a backup. When the two lists differ, the storage opens only for reading.
10. **Room is kept free on each disk, where files can't reach it.** The file system is made smaller than its partition, and grows into the rest only while acasa changes the storage. An alert at 90% isn't enough: on a disk filled to the last byte, [nothing else helped](#what-the-test-showed). A large disk works in pieces of 1 GB, so the room must hold several of them. How many is still to be tested with large virtual disks.
11. **The programs for Btrfs are there.** The Debian 13 cloud image has none, so the installer adds `btrfs-progs`.

## Who does the work

`acasa-hostd` can't do any of this today, and shouldn't: its service sees no disks, can't mount, and can't write units. It gets typed requests and checks plans and proofs, as now. A separate service, `acasa-storage`, does one checked plan at a time, has no network, and is the only one that may open disks. It is a new part of the [root boundary](../architecture/root-boundary.md) and needs its own review.

## How a storage changes

Every change uses the plan, the proof and the journal from [storage.md](../architecture/storage.md). Long work then runs as a job, which continues after a restart. The storage stays usable in the meantime.

| Change | Steps | What can go wrong |
| --- | --- | --- |
| Protect one disk with a second | Add the empty disk, then at once write everything anew in two copies, first the metadata | Until the end either disk can take the storage with it, and the page says so. A power cut only pauses it, and it goes on before apps start |
| Add a disk to a protected storage | Add it, then spread the files | As above |
| Replace a disk that still works | `btrfs replace` to the new one, then use its full size, then check everything | `replace` skips files it can't read and still says it is done. Its own counter stays at 0 too. So acasa checks all data afterwards, names the files, and keeps the old disk until the check is clean |
| Replace a dead disk | `btrfs replace` by its number, then make a second copy of whatever was written in between | Forgetting the last part leaves files with one copy, so the job isn't done before it. For a smaller new disk: add it, then remove the dead one |
| From full capacity to protected, or back | Check the room first, then write everything anew in the other mode | While it runs, the old promise counts: "not protected" until the last block, and after the first block on the way back |
| Combine two storages | See [above](#combining-storages) | Power cuts at any step, a file that changed meanwhile, and B erased too early. The worst risk of this note |
| Take a disk out | Check that the rest has room and no disk has errors. If one disk remains, go to full capacity first. Then move the files, and say which disk to pull, by model and serial number | Refused when protection would be lost, unless the person chooses that |

### When a disk of a protected storage is missing

- **While the server runs,** it goes on, and a critical alert is sent.
- **When the server starts,** it waits for slow disks, then opens the storage only for reading, and says which disk is missing. Files can be read. One button, "Keep working without this disk", starts the apps again. Before the first write, both lists of disks say so.
- **The missing disk comes back,** and nothing was written without it: acasa checks everything. If something was written, acasa doesn't trust the old disk. It asks to erase it and builds it up again like a new one, because a check can't repair every kind of old data.
- **A disk that was left behind never opens alone,** and never together with the other one before acasa has compared them. Otherwise there are two different versions of the files, and Btrfs can't join them. Its own count of changes doesn't tell which disk is right, because the one that was left behind can have the higher number. Only acasa's list does.

## Always on, without a setting

- SMART once a day, and a check of all data every month, at night
- An alert before a storage is full, at 80% and 90%, and when a disk has no unused space left. No change that needs room starts on a full one
- An alert for the first read error, not only when a disk is dead
- "Protected" is never shown because a setting says so. It is read from the real copies each time
- "Two copies aren't a backup" stays on the screen until there is a backup on another disk or elsewhere

## For people who know more

On the same screen under "Advanced". Each has a safe default, and nobody needs to open it.

| What | When |
| --- | --- |
| ext4 or Btrfs, compression, the name of the disk, the exact commands of a plan before it runs | task 10 |
| **A folder I manage myself:** acasa uses a folder on ZFS, mdadm, LUKS or anything else that is mounted, and never changes the disk below it. Like every place for apps, each folder above it must belong to root | task 10, new in its scope |
| Long SMART tests, the full SMART table, when to check | task 10 |
| Three copies (`raid1c3`), RAID 10, data spread for speed (`raid0`), adding an existing Btrfs pool | 10b |
| Snapshots on a schedule, "Previous versions" in Files and Windows | 10d |
| Encryption below the storage, chosen when a disk is added. The key lies on the system disk and with the recovery key, so the disks also open on another server | 10d |
| Media library: policy, number of parity disks, limits for the sync | 10d |

"A folder I manage myself" gives people with ZFS everything else in acasa, without acasa ever creating a ZFS pool.

## Changes to earlier notes

- **SnapRAID comes with acasa,** as Compose does, instead of from the system. Since [version 15](https://github.com/amadvance/snapraid/blob/master/HISTORY) of October 2026 it works from Btrfs snapshots. So a file that was deleted or changed after a sync can still help to recover another disk. That was its worst weakness, and the feature is only three months old, so it gets its own test. Debian 13 has 12.4 and Ubuntu 26.04 has 13.0.
- **Disks of a media library are always Btrfs,** no longer also ext4, because of those snapshots. The parity disk stays ext4.
- **Disks with old files** may be erased, as [decided](#decided-by-the-owner). The rules, the proof of emptiness and the tests in [formatting one disk](2026-12-25-disk-health-and-formatting.md) change with it, before any code.

## Thinnest versions

1. **Health:** SMART, on the page that exists.
2. **One disk:** a new disk becomes the storage "Home". It can be used again after a new installation.
3. **Both modes:** protect, full capacity, add, replace, take out. Only for Btrfs, labelled "Preview".
4. **Moving** an app or folder, and then **combining** two storages.
5. **Media library.**

**Before 2, a throwaway test of 3** in a virtual machine: make one disk as described here, add a second, cut the power in the middle, take one out, start, and bring it back. Also fill both disks to the last byte and add a third. It costs little, and shows whether the layout of task 10 is right while no real disk has it.

### What the test showed

Debian 13 with Linux 6.12 and btrfs-progs 6.14, on virtual disks of 3 to 8 GB, on 2 January 2027:

| What was tried | What happened |
| --- | --- |
| A second disk for one that is full to the last byte | Two copies can't be made: "No space left on device". Moving some files to the new disk first fails the same way. No file was damaged |
| The same, with 900 MB that the file system didn't know about | Works |
| One of two disks is pulled while files are written | Writing goes on, and every file that was reported as saved is there |
| The pulled disk comes back, and the system opens both | They are joined without a warning. Files with checksums are right. A file without them gives old and new data in turns, also after a full check |
| Start with one disk missing | The system's own mount waits for it. Opening it only for reading works, and all checksums are right |
| Each disk is written to without the other, then both are opened | It opens, and the older disk has the higher count of changes. After trying to repair it, no file could be read any more |
| Writing with one disk missing | The new files have one copy, so the last step of a repair is needed |
| A replacement 40 MB smaller | Refused |
| Replacing a disk with a damaged file | Reports success and 0 errors, but the file can't be read |
| Writing to the locked folder of a missing storage | Refused, also for root |

## Done when

For step 3, in a virtual machine and then on real disks:

1. One disk with an app and files becomes protected while the app runs. Every checksum is the same afterwards.
2. The same with the power cut at each step of the journal, and ten times at random while it copies.
3. One of two disks is pulled while files are written. Everything that was reported as saved is there.
4. The server starts with only the first disk, and then with only the second. The second start opens nothing old. The same when the power fails right between opening and writing the list, and after an update of acasa that was taken back.
5. A new disk replaces the missing one. The page says "protected" only when no block has a single copy.
6. A storage of one disk, and one of two, is filled to the last byte. Each can still be made larger with one more disk.
7. Three disks of different sizes give the space that the screen promised, within 2%, in both modes and after changing from one to the other.

For step 4: two storages with an app each become one, with the power cut at each step. Every checksum is the same, and no disk is erased before the second question. Stopped halfway, every app has all that was written to it.

## Decided by the owner

On 2 January 2027:

1. **acasa may erase a disk with old files,** when it has one known file system that nothing uses. acasa shows its name, size and how much is on it, and the person types the name and proves who they are. Disks of ZFS, mdadm, LVM, LUKS or any pool that acasa didn't make stay refused, always. A disk with unknown data stays refused too, and acasa explains how to clear it. This replaces "never" from [27 December](2026-12-27-decisions-for-the-next-steps.md).
2. **Two copies stay the recommendation,** also with four or more disks.
3. **Both modes, disks of different sizes, and combining storages** are part of the design.
4. **All of it comes before v1.0.** Pools no longer wait for v1.1.

## Open question for the owner

**A protected storage starts with a disk missing: wait for a person, or go on by itself?** The design uses the recommendation until the owner says otherwise: files can be read at once, and apps start after one press. Going on by itself keeps apps running while nobody is home, but every mistake about which disk is the newer one would cost files.
