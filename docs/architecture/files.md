# Files

Status: Partial · Step 2 · Risk: Red · Code: cmd/acasa-filed, internal/files, internal/files/sharelinks, internal/thumbs

Browse, upload, stream, search and delete files in the browser or the companion app, each person with their own rights. Network shares are in [shares.md](shares.md).

Working today: `acasa-filed` lists folders, searches subtrees without following symlinks, sends files and parts of them, serves cached on-demand thumbnails (`GET /files/thumb` when `--thumb-cache` is configured, with ETag/`304` validation, `.acasa-*` and symlink refusal, and automatic background queueing after upload finish), makes folders, renames and moves within one disk or subvolume, copies or moves across disks/subvolumes (`POST /files/transfer`) with SHA-256 verification and manifest-safe source cleanup, moves items to/from the trash of each subvolume, which keeps them for at least 30 days (`.acasa-trash/<uid>`), and accepts resumable `tus` 1.0.0 uploads staged per person in verified `.acasa-uploads/<uid>` folders. `internal/files.Client` talks to a worker over its Unix socket (including `StreamThumb`), `internal/files/sharelinks` manages expiring, revocable share links with redacted tokens and escalating lockout, and `internal/thumbs` implements the on-demand and background thumbnail cache keyed by the path, the version of the file (size, date and the last change that the kernel recorded), width and quality with `O_NOFOLLOW` traversal, verified `0700` cache directories outside the source root, singleflight deduplication, weighted concurrency (2 normal or 1 exclusive >12 MP / video job), 50 MP / 256 MiB icon fallback, box downscaling with alpha compositing, JPEG EXIF orientation correction, and a bounded background worker pool. Nothing starts `acasa-filed` yet, and `acasad` doesn't expose public file routes yet.

## Rules

- All file access by users goes through `acasa-filed`, which runs as that person's own Linux user. The kernel enforces permissions, and all path handling uses Go's `os.Root`.
- Trash, thumbnails and downloads must never cross into a folder the user cannot read.
- **Stage uploads in the same subvolume as the destination.** The same filesystem is not enough: Btrfs refuses to move a file between subvolumes (`EXDEV`). Each subvolume has a staging folder **for each person**, such as `.acasa-uploads/1002`.
- **`acasa-hostd` creates the folders for uploads and the trash** when it gives somebody access. The parent folder belongs to root, and each folder inside it to its person, with mode `0700`. A member who may write in the shared folder can still rename the whole parent and put another one in its place. So this is tidiness, not protection. `acasa-hostd` repairs a missing or swapped one. The worker makes them itself only where the top folder of the subvolume belongs to its person. Everywhere else it can't, and refuses with `not_set_up` when they are missing.
- **The worker trusts none of these folders.** It opens both parts of the path without following links, checks that each is a real folder with the right owner and mode and without an access list, and keeps the handle for the whole work. If a check fails, it refuses. The trash and the uploads use the same check, in `own.go`.
- **One connection writes an upload at a time.** When a phone changes network, the old connection can still deliver bytes while the new one continues. The new one ends the old one first.
- **Nothing is moved into place before its size is right.** Compare the staged size with the announced one at every finish, also for "keep both".
- **A finished upload takes group and rights from its destination,** not from the staging folder. Set both before the move. Otherwise people with access to a subfolder can't read what was uploaded there.
- **Never overwrite silently.** Go's `os.Rename` replaces an existing file, and so does `os.Root`. So open both folders through `os.Root`, and move a single name between them with `renameat2` and `RENAME_NOREPLACE`. If the name is taken, ask: keep both, replace or skip.
- **Flush the file and its folder to disk before reporting success.**
- **An upload is known by a random ID that we generated,** never by a path.
- **An upload that nobody touched for 7 days is deleted,** when the worker starts, and when a new upload finds no space or 256 others. `GET /files/upload` lists the open ones, so an app can continue them or free their space. The dates come from the clock. One that is far ahead can end an upload too early, and the app then sends the file again.
- **The last answer can get lost.** The worker remembers the last 1,000 finished uploads, so an app that asks again hears that all is well. A restart forgets them. The app then gets `not_found`, and `name_taken` if it sends the file again.
- Check the free space before accepting an upload. Delete the unfinished part when the disk fills up anyway, because it would keep the disk full.
- **A browser shows only a fixed list of file types.** Everything else is downloaded, because an HTML page or SVG picture could run a script on acasa's address.
- **Never open a pipe or a device.** It could wait forever.
- **Half a folder never looks whole.** An item in the trash gets another name before its first part is deleted. If the deletion is cut off, the list marks it as `deleting`, restoring it is refused with `partly_deleted`, and the next purge goes on. The app can still ask for the rest (`"rest": true`), because a deletion also stops at a folder that belongs to somebody else.
- **A wrong clock never empties the trash.** Many small servers have no battery for their clock, and start with an old time. So the purge counts the days on which it has seen an item, and starts again when the clock went back. An item goes when it has been seen on 31 days and its date has passed too. A jump of the clock can add one day, never thirty. That only works when the purge is called every day. When days are missed, or the count is lost, items stay longer.
- **A new folder takes group and rights from the folder it is in.** If the person isn't in that group, their own group gets no rights. If the parent has an access list (ACL), the new folder is only for the person: the group in its mode doesn't say what the group has. On a disk without Linux rights, such as most USB sticks, it is refused with `not_possible`.
- **A new folder is made where nobody can swap it.** Whoever may write in a shared folder can swap everything in it. So the worker first makes a hidden `.acasa-new-…` folder that only the person can enter, makes the real one inside, gives it its rights, and moves it to its place. A power cut can leave the hidden one behind. It is always empty, but only the person or root can delete it. Until then, others can't delete the shared folder around it either, and no app shows why. Nothing cleans it up yet.
- **A download continues only with the same version of the file.** The `ETag` holds the last change that the kernel recorded. A file that changed in the last tenth of a second gets none, because two changes can share one step of the clock.
- **Names that start with `.acasa-` belong to acasa.** They aren't listed, and no request can use them, also not through a link.
- **A listing always ends.** It holds up to 100,000 entries. All links together get one second, and the rest are shown as `other`. Four listings run at once for each person, and one stops when its request ends.
- **A search always ends and never follows links.** It returns up to 200 matches by default (at most 1,000), visits at most 100,000 entries, descends at most 64 folders deep, and stops after 5 seconds (returning `more: true` when truncated). Two searches run at once per person on their own limit so they cannot block folder listings.
- **A client that stops reading is cut off.** Otherwise its answer would stay in memory. It has two minutes to read the next part, from 64 KB up to what the system keeps waiting for it, and there is no limit for a whole download. A download that is paused for longer continues with `Range`.
- **The person needs to read every folder on the way,** not only to pass through it, because `os.Root` opens each one. So `acasa-hostd` must not give access to a subfolder with the right to pass through (`x`) alone.
- **Whoever reaches the socket of a worker acts as its person.** So its rights are narrow before anybody can connect, and the worker also asks the kernel which Linux user connects. By default only that person and root are accepted; `--allow-uid` adds `acasad`'s Linux user when started by systemd.
- **Moving between subvolumes or disks is a copy, a check and then a delete.** The copy is made in the person's folder for uploads on the other disk, read back and compared, moved into place, and flushed. Only then the source goes, and of it only what is still exactly what was copied: same size, date, and last change that the kernel recorded. Whatever changed or came in since stays, and the answer is an error, so the app looks at both folders again.
- **A copy that is cut off leaves nothing for long.** A description of it is on the disk before its first byte. The worker looks for such descriptions when it starts, and deletes what belongs to them. A lock tells a copy that still runs from one that was cut off. When the worker stops, it ends its copies and cleans up itself.
- **A copy takes group and rights from its new folder,** as an upload does. So it loses the right to be run as a program, and its extended attributes. After a move between disks, both are gone.

## How it works

The file manager will offer browse, search, preview, resumable `tus` uploads, trash with 30 days' retention, and expiring share links. The requests for most of it exist in `acasa-filed`.

**The worker.** `acasa-filed` accepts a systemd-activated Unix socket (`service.Inherited()`) or `--socket`, notifies readiness via `sd_notify`, and stops cleanly after 15 minutes of inactivity (`--idle-timeout`, never cutting off an in-flight upload or download). [overview.md](overview.md) explains the socket activation, and why a change of folder access takes effect at once.

**Requests.** `internal/files/files.go` does the work, and `internal/files/serve.go` answers `acasad` over the socket. The [design note](../design/2026-12-24-file-worker.md) lists the requests and their reasons. After a refusal, such as `name_taken`, nothing has changed.

**Upload.** `acasad` will check the session and pass `/api/v1/files/upload/*` on to the user's `acasa-filed`. `acasa-filed` speaks `tus` itself (`uploads.go`). It writes chunks to the person's hidden staging folder in the same subvolume as the destination, then moves the file into place. That means zero double writes and zero root `chown` hops. The client sends the raw file as the request body, with `creation-with-upload` enabled.

**Fast reading on phones.** Downloads support HTTP `Range` (`206 Partial Content` through `http.ServeContent`), so jumping around in a video or song is instant.

**Thumbnails.** `acasa-filed` makes JPEG thumbnails on request (`GET /files/thumb`) and in the background after an upload, so opening a folder doesn't wait for them, and keeps them in a private folder. Two are made at a time, but a photo above 12 megapixels alone, because one with 24 megapixels needed 290 MB of memory.

A picture that somebody else put into a shared folder must not fill the memory or keep the worker busy. So the header decides, before anything is decoded:

- An icon is shown for more than 50 megapixels, and for whatever would take more than 256 MB.
- **An icon is shown for a progressive JPEG above 9 megapixels.** Go needs up to 24 bytes for each of its pixels, and a file of some KB can make it go over the picture for hours. Smaller ones, as most apps and websites make them, work. A process of its own with fixed limits was the other choice. It would need a second way to start programs, and wouldn't show more pictures, so a plain limit was enough.
- What was checked is what gets decoded, also when the file changes in the meantime.
- Decoding ends within a moment when nobody waits for it, when the worker stops, and after 30 seconds. A picture that took too long isn't tried again until the worker restarts.

Videos show an icon. The library choice for more formats is in [stack.md](stack.md).

## When it fails

| Failure | What happens |
| --- | --- |
| The connection drops during an upload | The upload resumes where it stopped |
| The name is taken | The user chooses: keep both, replace or skip |
| Power cut after "done" | The file is there, because it was flushed first |
| A move between disks stops halfway | The original still exists. It is deleted only after the checksum matches. The next worker removes the half copy |
| A file changes while it moves to another disk | It stays where it was, with its new content |
| The clock of the server is wrong | The trash keeps things for longer. A jump of the clock can cost one of the 30 days, not more |
| acasa's own folders are missing or swapped | Trash, uploads and copies are refused, and nothing changes |
| FFmpeg is missing | Videos show an icon |

## Why this way

Running as the person's own Linux user means that the kernel decides who may read what, not our code. The alternative, one file service with root rights that checks permissions itself, would turn every mistake into a leak. It would also need a `chown` for every upload.

## Tests

- `internal/files`: links that lead outside, pipes, many moves onto one name, another disk, names that aren't valid UTF-8, a new folder that somebody swaps, access lists, listings that take too long, parts of a file that changed, files with scripts, bounded `O_NOFOLLOW` tree search, the trash with wrong clocks, long paths and deletions that were cut off, acasa's own folders when somebody changed them, old, open and finished uploads, resumable `tus` 1.0.0 uploads, cross-disk copy/move (SHA-256 verification after `FADV_DONTNEED`, `mtime` preservation, files that change or arrive during a move, what is flushed before a source goes, copies that were cut off or stopped, `.acasa-*` and read-only source guards, mid-copy cancellation cleanup, and concurrent destination races), `GET /files/thumb` + upload background queueing + `Client.StreamThumb` hardening, and the Unix-socket `Client`.
- `internal/thumbs`: the most memory that a picture may take, pictures with endless work, a file that changes after its check, and the limit of the cache.
- `TestFileWorker` in `test/vm`: two Linux users with a shared folder, on ext4 and on Btrfs with a subvolume. They have the same main group. Private files, links to them, the other one's socket, the rights of new folders, and a power cut right after a new folder and right after a move.
- [Spike 4](../design/2026-12-24-files-and-proof.md) tried the main path with throwaway code: a `tus` upload with atomic rename, a `Range` download, `os.Root` for all file operations, another subvolume, and a name that exists. It also compared thumbnail speed and memory with libvips.

Planned, with uploads:

- Upload to a name that exists, across subvolumes, and on a full disk. See [testing.md](testing.md).
- Two connections that write one upload at the same time, a finish with bytes missing, a staging folder that was swapped for a link, and a subfolder with another group. All with several real users, on Btrfs and on ext4.

## Not yet

- **Nothing starts the purge of the trash.** `acasad` has to ask for it every day, for each person and subvolume (`POST /files/trash/purge`).
- A copy between disks happens within its request. The [design note](../design/2026-12-24-file-worker.md) wants a job with progress. `Copy` and `CrossMove` already report progress, but nothing passes it on.
- On a full disk, putting something into the trash can fail, because its description needs space first. Deleting what is already in the trash works. There is no way to delete a file without the trash.
- A disk that is mounted inside a folder goes into the trash with that folder, and then can't be deleted there.
- A thumbnail stays in the person's private cache after its picture was deleted, until the cache is full.

Also missing: wiring an OS FFmpeg video renderer into `acasa-filed`, `gen2brain/h265` HEIC decoding, `gen2brain/vpx` WebP encoding/decoding, embedded EXIF preview extraction, wiring `internal/files/sharelinks` to `acasad` SQLite/HTTP routes, systemd unit files for `acasa-filed@`, the requests in `acasad`, and the web screens.
