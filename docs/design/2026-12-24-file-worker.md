# The file worker

Status: part 1 built · 24 December 2026 · [Issue 55](https://github.com/acasaorg/acasa/issues/55)

## Problem

[Spike 4](2026-12-24-files-and-proof.md) proved the idea of one worker per person. What does the real `acasa-filed` accept, what does it answer, and in which order is it built?

## What it is

`acasa-filed --folder <folder> --socket <socket>` serves one person. It holds one folder open through `os.Root`: the one that contains everybody's files. The kernel decides what this person may see inside it. Which folder that is on a server is decided with [storage](../architecture/storage.md).

Only `acasad` reaches the socket. The worker's answers are an inner contract between two programs of the same release, so they can change with every release. The apps see only what `acasad` makes of them.

## Requests of part 1

| Request | What it does |
| --- | --- |
| `GET /files/list?path=` | Every entry of a folder, without an order, up to 100,000 |
| `GET /files/content?path=` | A file, or parts of it with `Range`. `&download` never shows it in the browser |
| `POST /files/folders` `{"path"}` | Makes one folder |
| `POST /files/move` `{"from", "to"}` | Renames or moves, never replaces |

A refusal is `{"code": "name_taken"}`. Paths are relative to the open folder.

## Decisions

- **The whole folder in one answer,** not pages. The app sorts by name, size or date without asking again, and a list of 50,000 files must scroll smoothly. The limit protects the memory of the server.
- **Changing something works through open folders.** The worker opens the parent through `os.Root`, and then names a single entry in it (`mkdirat`, `renameat2`). So a folder that is swapped for a link in the meantime can't lead the change elsewhere.
- **A move is only a rename.** Another disk or Btrfs subvolume gives `other_disk`, and nothing has changed. Copying needs progress and a checksum, so it becomes a job.
- **A new folder takes the group and rights of its parent.** It starts private, so nobody gets in before the group is right. The usual mode of Linux would lock the family out of a new folder in a shared one. When the person isn't in the group of the parent, the folder keeps their own group, and that group gets no rights. The members of the other group don't get more than they had either. With an access list on the parent, the new folder is private.
- **A new folder is made inside a hidden one that only this person can enter,** and moved out when it has its rights. Another member can swap whatever they see in a shared folder, also for a private folder of the same person, which would then get the shared rights. Checking what was opened doesn't help enough: an empty private folder looks like a new one.
- **A refusal means that nothing has changed.** When a new folder can't get its rights, it is removed again.
- **A pipe or a device is never opened.** Opening a pipe waits until somebody writes to it, which could be never.
- **Only a fixed list of file types opens in the browser.** An HTML page or SVG picture from a shared folder would otherwise run its script on acasa's own address, as the person who opens it. Everything else is a download, and everything except PDF is also in a sandbox.
- **The `ETag` holds the last change that the kernel recorded,** not only date and size, which a program can set. So a download that continues doesn't mix two versions. The date isn't sent as `Last-Modified`, because an app could compare with that instead. The kernel's clock moves in steps of some milliseconds, and two changes within one step look the same. So a file that changed in the last tenth of a second gets no `ETag`, and its download starts again instead of continuing.
- **Names that aren't valid UTF-8 are listed and marked.** They can't travel as JSON text, so an app shows and downloads them but can't rename them yet. JSON replaces the damaged letters with U+FFFD, so a change also refuses names that really have this sign.
- **Names that start with `.acasa-` belong to acasa.** They aren't listed, and no request can use them, also not through a link with another name. The worker asks the kernel for the real path of everything it opened.

## Rejected

- **Parts of the first try, on `feat/files-core`:** it copied to another disk within the request, without a job, and held back the names of acasa only in the top folder, although every subvolume has a staging folder. The rule about the group of a new folder comes from there.
- **gRPC, like `acasa-hostd`:** uploads with `tus` and downloads with `Range` are HTTP. A second protocol next to it would bring nothing.
- **A generated client for the worker:** four requests between two programs that are always updated together.

## What comes next

Each is its own pull request: uploads, trash, search, thumbnails, copying between disks as a job, starting through systemd with the stop after 15 minutes, and the requests in `acasad`.

## What could lose data

A move is one step for the kernel: after a power cut the file is in the old place or in the new one. If flushing fails after a move or a new folder, the answer is `internal_error` although it has happened, so an app must load the folder again after any error that isn't a refusal.

## Not decided here

- **Hidden folders that a power cut left behind** need somebody who removes them: the worker or `acasa-hostd`.
- **How much memory one worker may use.** The systemd unit sets the limit with `MemoryMax`.
- **A file that a program changes while it is being sent** can arrive mixed, as from any web server.
- **The units for systemd.** They need the folder that holds everybody's files, so they come when storage has decided it.
- **A data disk that is missing** leaves an empty folder in its place, and a worker would write to the system disk. Whoever starts workers has to check that first.
- **A file moved from a private folder into a shared one keeps its rights,** as with `mv`. So the family may not be able to open it. Changing the rights of whole folders needs its own answer.
- **The worker keeps the disk of the open folder busy.** Before unmounting it, `acasa-hostd` stops the workers.

Uploads, trash, search, thumbnails, copying and the start through systemd came later, without a job for copies. What they do and what is missing is in [files.md](../architecture/files.md).
