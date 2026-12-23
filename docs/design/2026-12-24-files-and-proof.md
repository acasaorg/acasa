# Files as each person, and root only with proof

Status: done · 24 December 2026 · [Spike 4](https://github.com/acasaorg/acasa/issues/8)

## Problem

Can `acasa-filed` handle each person's files as their own Linux user, without ever leaving their folders or replacing a file? Can a taken-over `acasad` make the root program do anything without proof? And are the pure Go thumbnail libraries fast enough?

## What was tried

Three throwaway programs on GitHub machines with Ubuntu 24.04, systemd and a Btrfs disk image. The code is on the branch `spike/files`, which is never merged. It proves the design, it isn't the design's code: the real one gets its own plan and review.

## Files

systemd started one worker for each person, on their first request. A proxy without root passed requests on. tusd 2.10.4 did the upload protocol, with a store of our own instead of its file store.

| Tried | Result |
| --- | --- |
| Upload in two parts, with the worker stopped in between | Continues where it stopped. The finished file is the same file on disk, moved and never copied |
| Owner | The person, without any `chown` |
| `Range` download | `206`, the right bytes |
| A name that exists | Refused with `409`, the old file is untouched, and "keep both" finishes the same upload under another name |
| 20 uploads to one new name at the same time | Exactly one wins |
| A shared folder on another subvolume | Staged there and moved. The file belongs to the person and to the family group |
| Links to `/etc`, to `../../../etc/passwd` and to another person's folder, `../` in names | All refused |
| Another person's private file, or their socket | Refused by the kernel |

**What had to change in the plan:**

- **Each person needs a staging folder of their own,** such as `.acasa-uploads-1002`. With a single `.acasa-uploads/`, the first person to upload to a shared folder owns it, and everybody else is refused.
- **The list of unfinished uploads lives in the person's own folder,** also when the data is staged in a shared one. The worker finds an upload by its ID alone.
- **Our own store for tusd, about 150 lines.** It does everything through `os.Root`, flushes the file and the folder, and accepts only IDs that we made. tusd's file store works with plain paths and does none of this.
- **`os.Root` can't move without replacing.** Its `Rename` replaces an existing file. So both folders are opened through `os.Root`, and `renameat2` with `RENAME_NOREPLACE` moves a single name from one to the other.
- **A full disk stays full.** The upload fails with an error and nothing broken appears in the folder, but the unfinished part keeps its space, 1.3 GB in the test. So the worker checks the free space before it accepts an upload, and deletes the part when the disk fills up anyway.
- **Losing access takes effect when the worker stops,** not earlier. A running worker kept its old groups and still answered. `acasa-hostd` has to stop it with every change of access.

## Root only with proof

A small root program held the admin's credentials and one app that it may install. A client without root tried 21 ways to misuse it, with a simulated passkey device.

- Without proof, with a wrong setup code, or with the setup code a second time: refused.
- The signature for one plan, used for another plan: refused. So was the same signature twice, one that came too late, one without fingerprint or PIN, one from another website, and one from another key.
- An unknown action, an app outside the catalogue, and a request with extra Compose text: refused.
- Reading or writing the credentials file, and using Docker directly: refused by the kernel.
- With the right proof, the app was installed.

**What makes it hold:** `acasa-hostd` keeps the plan itself and gives out only a random ID and challenge. The proof names the plan and can't carry another one. Every plan gets a single attempt, right or wrong.

**One weakness remains.** After five wrong passwords, the password is locked for a minute. A taken-over `acasad` can cause that again and again, and keep the admin's password from working. Passkeys keep working, and so does `sudo acasa` on the server.

## Thumbnails

A 512-pixel WebP thumbnail, as time and peak memory of a whole program run. Two processors:

| Photo | `h265` and `vpx`, amd64 | libvips 8.15, amd64 | `h265` and `vpx`, arm64 | libvips 8.15, arm64 |
| --- | --- | --- | --- | --- |
| iPhone, HEIC, 12 megapixels | 0.52 s, 82 MB | 0.53 s, 111 MB | 0.28 s, 82 MB | 0.42 s, 108 MB |
| Camera, HEIF with 10 bits, 24 megapixels | 1.26 s, 288 MB | 1.61 s, 328 MB | 0.62 s, 287 MB | 0.90 s, 325 MB |
| JPEG, 2.8 megapixels | 0.16 s, 29 MB | 0.09 s, 43 MB | 0.14 s, 29 MB | 0.09 s, 40 MB |
| The preview inside the iPhone photo | 0.05 s, 11 MB | | 0.04 s, 11 MB | |

The pictures look the same as those of libvips, side by side. The program stays static, without a C compiler, and is about 5 MB.

**Decision: `gen2brain/h265` and `gen2brain/vpx`.** For HEIC they are as fast as libvips or faster. The preview inside an iPhone photo is only 320 by 240, so it is shown at once in a list, and replaced by the real thumbnail later.

**Memory needs a limit.** Two large photos at the same time would take 600 MB. A photo above 12 megapixels is made alone.

## Still open

- The proof was tested with a simulated passkey device, not with a phone.
- Videos.
