# Files

Status: Planned · Step 2 · Risk: Red · Code: cmd/acasa-filed, internal/files

Browse, upload, stream, search and delete files in the browser or the companion app, each person with their own rights. Network shares are in [shares.md](shares.md).

## Rules

- All file access by users goes through `acasa-filed`, which runs as that person's own Linux user. The kernel enforces permissions, and all path handling uses Go's `os.Root`.
- Trash, thumbnails and downloads must never cross into a folder the user cannot read.
- **Stage uploads in the same subvolume as the destination.** The same filesystem is not enough: Btrfs refuses to move a file between subvolumes (`EXDEV`). Each subvolume has its own staging and trash folder.
- **Never overwrite silently.** Go's `os.Rename` replaces an existing file, so move with `renameat2` and `RENAME_NOREPLACE`. If the name is taken, ask: keep both, replace or skip.
- **Flush the file and its folder to disk before reporting success.** tusd's file store does not do this.
- tusd's file store does not use `os.Root`. Give it only the staging folder and random IDs that we generate.
- Moving between folders on different subvolumes or disks is a copy, a checksum and then a delete, shown with progress.

## How it works

The file manager offers browse, search, preview, resumable `tus` uploads, trash with 30 days' retention, and expiring share links.

**The worker.** `acasa-filed` starts on demand and stops after 15 minutes of inactivity. [overview.md](overview.md) explains the socket activation, and why a change of folder access takes effect at once.

**Upload.** `acasad` authenticates the session and reverse-proxies `/api/v1/files/upload/*` directly to the user's `acasa-filed`. Embedded `tusd` writes chunks to a hidden `.acasa-uploads/` directory in the same subvolume as the destination, then moves the file into place. That means zero double writes and zero root `chown` hops. The client sends the raw file as the request body, with `creation-with-upload` enabled.

**Fast reading on phones.** Downloads support HTTP `Range` (`206 Partial Content` through `http.ServeContent`), so jumping around in a video or song is instant.

**Thumbnails.** `acasa-filed` serves cached, on-demand WebP or JPEG thumbnails (`GET /files/thumb`), keyed by path, modification time and size. They are made in the background after upload, two at a time, so opening a folder never waits for them. Use the preview stored inside a photo when there is one. Videos get a thumbnail only when the server has FFmpeg from its OS packages. Otherwise they show an icon. The library choice is in [stack.md](stack.md).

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

- Spike 4: a `tus` upload with atomic rename, a `Range` download, `os.Root` for all file operations, another subvolume, and a name that exists. It also compares thumbnail speed and memory on 12-megapixel iPhone photos.
- Upload to a name that exists, across subvolumes, and on a full disk. See [testing.md](testing.md).

## Not yet

Everything. `acasa-filed` only starts, answers a health check and stops.
