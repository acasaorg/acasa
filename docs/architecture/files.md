# Files

Status: Partial · Step 2 · Risk: Red · Code: cmd/acasa-filed, internal/files, internal/thumbs

Browse, upload, stream, search and delete files in the browser or the companion app, each person with their own rights. Network shares are in [shares.md](shares.md).

Working today: `internal/thumbs` implements the on-demand and background thumbnail cache keyed by `(path, mtime, size, quantized width, quality)`, kernel-enforced `O_NOFOLLOW` traversal on every component (refusing relative and external symlinks and FIFOs), verified `0700` cache directories outside the source root with bounded disk eviction, singleflight deduplication with leader-cancel and panic isolation, weighted concurrency (2 normal jobs concurrently, or 1 exclusive job for photos above 12 megapixels, high-RAM images, or FFmpeg videos), 50 MP / 256 MiB decoded-RAM icon fallback, box downscaling with white alpha compositing, JPEG EXIF orientation correction, and a bounded background worker pool.

## Rules

- All file access by users goes through `acasa-filed`, which runs as that person's own Linux user. The kernel enforces permissions, and all path handling uses Go's `os.Root`.
- Trash, thumbnails and downloads must never cross into a folder the user cannot read.
- **Stage uploads in the same subvolume as the destination.** The same filesystem is not enough: Btrfs refuses to move a file between subvolumes (`EXDEV`). Each subvolume has a staging folder **for each person**, such as `.acasa-uploads/1002`.
- **`acasa-hostd` creates the staging folders** when it gives somebody access. The parent folder belongs to root, and each folder inside it to its person, with mode `0700`. A member who may write in the shared folder can still rename the whole parent and put another one in its place. So this is tidiness, not protection. `acasa-hostd` repairs a missing or swapped one. The worker can't create them itself: the top folder often isn't writable for the person, and never is on ext4 without subvolumes.
- **The worker trusts no staging folder.** It opens both parts of the path without following links, checks that each is a real folder with the right owner and mode, and keeps the handle for the whole upload. If a check fails, it refuses the upload.
- **One connection writes an upload at a time.** When a phone changes network, the old connection can still deliver bytes while the new one continues. A tusd locker ends the old one first.
- **Nothing is moved into place before its size is right.** Compare the staged size with the announced one at every finish, also for "keep both".
- **A moved file takes group and rights from its destination,** not from the staging folder. Set both before the move. Otherwise people with access to a subfolder can't read what was uploaded there.
- **Never overwrite silently.** Go's `os.Rename` replaces an existing file, and so does `os.Root`. So open both folders through `os.Root`, and move a single name between them with `renameat2` and `RENAME_NOREPLACE`. If the name is taken, ask: keep both, replace or skip.
- **Flush the file and its folder to disk before reporting success.** tusd's file store does not do this.
- **Use our own store for tusd, not its file store,** which works with plain paths. Ours does everything through `os.Root` and accepts only random IDs that we generated.
- Check the free space before accepting an upload. Delete the unfinished part when the disk fills up anyway, because it would keep the disk full.
- Moving between folders on different subvolumes or disks is a copy, a checksum and then a delete, shown with progress.

## How it works

The file manager offers browse, search, preview, resumable `tus` uploads, trash with 30 days' retention, and expiring share links.

**The worker.** `acasa-filed` starts on demand and stops after 15 minutes of inactivity. [overview.md](overview.md) explains the socket activation, and why a change of folder access takes effect at once.

**Upload.** `acasad` authenticates the session and reverse-proxies `/api/v1/files/upload/*` directly to the user's `acasa-filed`. Embedded `tusd` writes chunks to the person's hidden staging folder in the same subvolume as the destination, then moves the file into place. That means zero double writes and zero root `chown` hops. The client sends the raw file as the request body, with `creation-with-upload` enabled.

**Fast reading on phones.** Downloads support HTTP `Range` (`206 Partial Content` through `http.ServeContent`), so jumping around in a video or song is instant.

**Thumbnails.** `acasa-filed` serves cached, on-demand WebP or JPEG thumbnails (`GET /files/thumb`), keyed by path, modification time and size. They are made in the background after upload, so opening a folder never waits for them. Two are made at a time, but a photo above 12 megapixels alone, because one with 24 megapixels needed 290 MB of memory. A photo above a fixed number of pixels gets an icon. The preview stored inside a photo is shown first. On an iPhone photo it is only 320 by 240, so the real thumbnail replaces it. Videos get a thumbnail only when the server has FFmpeg from its OS packages. Otherwise they show an icon. The library choice is in [stack.md](stack.md).

## When it fails

| Failure | What happens |
| --- | --- |
| The connection drops during an upload | The upload resumes where it stopped |
| The name is taken | The user chooses: keep both, replace or skip |
| Power cut after "done" | The file is there, because it was flushed first |
| A move between disks stops halfway | The original still exists. It is deleted only after the checksum matches |
| FFmpeg is missing | Videos show an icon |

## Why this way

Running as the person's own Linux user means that the kernel decides who may read what, not our code. The alternative, one file service with root rights that checks permissions itself, would turn every mistake into a leak. It would also need a `chown` for every upload.

## Tests

- [Spike 4](../design/2026-12-24-files-and-proof.md) tried the main path with throwaway code: a `tus` upload with atomic rename, a `Range` download, `os.Root` for all file operations, another subvolume, and a name that exists. It also compared thumbnail speed and memory with libvips.
- Upload to a name that exists, across subvolumes, and on a full disk. See [testing.md](testing.md).
- Two connections that write one upload at the same time, a finish with bytes missing, a staging folder that was swapped for a link, and a subfolder with another group. All with several real users, on Btrfs and on ext4.

## Not yet

Wiring `internal/thumbs` to `acasa-filed` (`GET /files/thumb`), `gen2brain/h265` HEIC decoding, `gen2brain/vpx` WebP encoding/decoding, embedded EXIF preview extraction, tusd upload store, `Range` streaming, trash, and the web file manager. `acasa-filed` currently only starts, answers a health check and stops.
