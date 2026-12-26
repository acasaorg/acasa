# Per-account app and folder access and Linux user allocation

Status: proposed, changed on 26 December · 24 December 2026 · Risk: Red · Architecture: [accounts.md](../architecture/accounts.md)

## Problem

acasa has two roles (`admin` and `member`). Members must start with zero access and see only the specific apps and folders an admin grants them, even if they can reach another app's address over a remote network. Accounts with file access also receive a dedicated Linux user with no login shell in a reserved UID/GID range so `acasa-filed@<user>.socket` enforces permissions in the kernel. Finally, promoting a member to admin or demoting an admin is a Red-risk privilege transition that must preserve the invariant that every admin has their own real password and at least one credentialed admin always exists.

## Changed on 26 December

A review found that three things were built in one package, and two of them existed already.

- **App rights are gone from here.** The table `app_access` and `internal/gateway` decide who opens which app. A second list would sooner or later say something else.

## Options

1. **Check app/folder grants ad-hoc in each HTTP handler and let `useradd` pick arbitrary system UIDs.** Risky: prefix-matching bugs can leak sibling folders (`photos` matching `photos-private`), ad-hoc `useradd` can collide with Debian/systemd ranges or reuse deleted UIDs (exposing leftover files on disk to a new user), and role checks can drift across endpoints.
2. **Centralize app/folder ACLs, reserved monotonic Linux UID/GID allocation, and admin promotion/demotion pre-checks in `internal/accounts/access`.** Automatically inherits `internal/accounts` Red-risk PR checks, enforces deny-by-default and longest-prefix segment-boundary path matching in one tested place, and keeps UID allocation monotonic, persisted, and collision-free against host accounts and systemd ranges.

## Decision

Choose option 2 (`internal/accounts/access`), with strict root-boundary separation:

- **Reserved Linux UID/GID range inside `acasa-hostd` only (`60600..61099`, bounded to `60514..61183`):** Sits strictly above Debian/Ubuntu regular users (`1000..59999`) and `systemd-homed` (`60001..60513`), and strictly below systemd's `DynamicUser` range (`61184..65519`). `LinuxUserAllocator`, `AllocatorState`, `UserAddArgs`, and `GroupAddArgs` run exclusively inside `acasa-hostd`; `acasad` sends only `account_id` (`^[A-Z2-7]{26}$`). Parses `/etc/passwd` and `/etc/group` fail-closed (4 MiB line cap), persists `HighWaterUID` and retired IDs/names via `Snapshot()`/`RestoreLinuxUserAllocator` under `/var/lib/acasa/hostd/state/` so deleted UIDs are never reused across restarts, validates every `LinuxUserSpec` field and terminates `useradd`/`groupadd` options with `--`, and fixes shell to `/usr/sbin/nologin`.
- **Deny-by-default app and folder ACLs:** Members see nothing until explicitly granted by an active admin (`MustChangePassword == false`). Folder paths are POSIX case-sensitive, validated as clean NFC-normalized `io/fs.ValidPath` strings (rejecting traversal, leading/trailing slashes, non-printable/BiDi chars, leading/trailing segment spaces, trailing dots, >255-byte segments, and hidden `.acasa*` staging/trash internals), matched on strict path-segment boundaries, and resolved by **longest matching prefix** so a child `read` grant under a parent `write` grant restricts the child to read-only. Calling `ClearAccount` on account deletion and on role promotion/demotion prevents stale grants from resurfacing.
- **Role transitions:** Promoting a member to admin requires an unexpired `StepUpProof` bound to `(planID, ActionPromote, actorAccountID, targetAccountID)` AND requires the target member to already have their own permanent password (`HasPassword == true && MustChangePassword == false`). Demoting an admin refuses self-demotion (another active credentialed admin must perform it) and verifies at least one other credentialed admin remains. `acasad` uses these functions as pre-checks; `acasa-hostd`'s single-use `MakePlan`/`ConfirmPlan` remains the sole authoritative root boundary.
