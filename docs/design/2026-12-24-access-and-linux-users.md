# Per-account app and folder access and Linux user allocation

Status: proposed, changed on 26 December · 24 December 2026 · Risk: Red · Architecture: [accounts.md](../architecture/accounts.md)

## Problem

acasa has two roles (`admin` and `member`). Members must start with zero access and see only the specific apps and folders an admin grants them, even if they can reach another app's address over a remote network. Accounts with file access also receive a dedicated Linux user with no login shell in a reserved UID/GID range so `acasa-filed@<user>.socket` enforces permissions in the kernel. Finally, promoting a member to admin or demoting an admin is a Red-risk privilege transition that must preserve the invariant that every admin has their own real password and at least one credentialed admin always exists.

## Changed on 26 December

A review found that three things were built in one package, and two of them existed already.

- **App rights are gone from here.** The table `app_access` and `internal/gateway` decide who opens which app. A second list would sooner or later say something else.
- **Role checks are gone.** `acasa-hostd` makes and removes admins, asks for the proof, and keeps the last one. The "proof" here was a value that any caller could make, and it worked as often as they liked. A rule from this note went with it: an admin may now remove themselves while another one stays, as `acasa-hostd` has always allowed.
- **The Linux user IDs moved to `internal/hostd`,** which alone may use them, and changed:
  - **From 60706 to 61183,** 478 in all. The first range began at 60600, which systemd uses for login screens (60578 to 60705). [Its table](https://systemd.io/UIDS-GIDS/) is the source.
  - **Two lists instead of one.** One stays on the server and is never copied, so restoring an older backup can't bring an ID back. The other is in the backup, for a new server.
  - **A lost list is made again from everything that still knows:** the backup's copy, the users of the system, and the owners, groups and access lists of all files. When a data disk is missing, nobody new gets an ID until it is back.
  - **The user is called `ac-` and the whole account ID,** so the system's own list also says whose ID it is. systemd allows 31 characters.
  - **When two sources disagree, `acasa-hostd` gives no IDs at all.** Guessing could give somebody the files of somebody else.

## Options

1. **Check app/folder grants ad-hoc in each HTTP handler and let `useradd` pick arbitrary system UIDs.** Risky: prefix-matching bugs can leak sibling folders (`photos` matching `photos-private`), ad-hoc `useradd` can collide with Debian/systemd ranges or reuse deleted UIDs (exposing leftover files on disk to a new user), and role checks can drift across endpoints.
2. **Centralize app/folder ACLs, reserved monotonic Linux UID/GID allocation, and admin promotion/demotion pre-checks in `internal/accounts/access`.** Automatically inherits `internal/accounts` Red-risk PR checks, enforces deny-by-default and longest-prefix segment-boundary path matching in one tested place, and keeps UID allocation monotonic, persisted, and collision-free against host accounts and systemd ranges.

## Decision

Choose option 2 (`internal/accounts/access`), with strict root-boundary separation:

- **Linux user IDs only inside `acasa-hostd`.** `acasad` sends an account ID and never chooses numbers, names or paths.
- **Deny-by-default app and folder ACLs:** Members see nothing until explicitly granted by an active admin (`MustChangePassword == false`). Folder paths are POSIX case-sensitive, validated as clean NFC-normalized `io/fs.ValidPath` strings (rejecting traversal, leading/trailing slashes, non-printable/BiDi chars, leading/trailing segment spaces, trailing dots, >255-byte segments, and hidden `.acasa*` staging/trash internals), matched on strict path-segment boundaries, and resolved by **longest matching prefix** so a child `read` grant under a parent `write` grant restricts the child to read-only. Calling `ClearAccount` on account deletion and on role promotion/demotion prevents stale grants from resurfacing.
