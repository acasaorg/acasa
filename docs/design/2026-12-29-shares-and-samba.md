# Shares, Samba and discovery wiring

Status: agreed, not built · 29 December 2026 · Yellow

## Problem

`internal/shares` validates share definitions, renders `/etc/samba/acasa.conf` (including Time Machine `fruit` VFS settings) and `/etc/avahi/services/acasa-smb.service`, and inserts or removes the single `include = /etc/samba/acasa.conf` line in `/etc/samba/smb.conf` without altering user settings. What is still missing is the privileged `acasa-hostd` execution path, Samba password synchronization with acasa Linux users, service reloads (`smbd`, `avahi-daemon`, `wsdd`), and the API and web UI.

See [shares.md](../architecture/shares.md) and [2026-12-24-access-and-linux-users.md](2026-12-24-access-and-linux-users.md).

## Decision

1. **Typed `acasa-hostd` RPCs — never raw config text from `acasad`.**
   - `ApplyShares(shares []ShareSpec)`: `acasad` sends only structured share definitions (name, folder path under the managed storage root, valid Linux usernames, read-only flag, Time Machine flag and quota). `acasa-hostd` validates every field through `internal/shares`, writes `/etc/samba/acasa.conf` atomically (`0644`), ensures the single `include =` line in `/etc/samba/smb.conf`, validates syntax via `testparm -s` (rolling back if invalid), writes `/etc/avahi/services/acasa-smb.service`, and reloads `smbd`, `avahi-daemon`, and `wsdd` (when installed).
   - `SyncSambaUser(username, password)` / `RemoveSambaUser(username)`: invoked by `acasa-hostd` when an account's password is set or changed or when a Linux user is removed, piping the password over stdin to `smbpasswd -a -s` (never in argv, never logged).
2. **Enforce real Linux permissions underneath SMB.**
   - Every share sets `guest ok = no`, `hide unreadable = yes`, `access based share enum = yes`, and `valid users` matching the exact Linux group/users granted access to that shared folder.
   - If Samba (`smbd`) is not installed on the server, `ApplyShares` returns a clear `samba_not_installed` error rather than failing silently or installing packages automatically.
3. **Persistence, API and web screens.**
   - Store share definitions in `acasa.db` (`shares` table) and expose admin CRUD endpoints under `/api/v1/shares` (`GET`, `POST`, `PUT /{id}`, `DELETE /{id}`) plus capability/daemon status (`smbd`, `avahi-daemon`, `wsdd`).
   - Web UI shows each shared folder's SMB address (`smb://<host>/<share>` and `\\<host>\<share>`), Time Machine toggle/quota, and allowed household members.

## Rejected

- **Rewriting `/etc/samba/smb.conf` wholesale.** Destroys existing Samba setups on servers the owner already configured.
- **Passing rendered `smb.conf` text from `acasad` to `acasa-hostd`.** Violates the root boundary ([root-boundary.md](../architecture/root-boundary.md)); `acasa-hostd` renders and validates the file itself.

## Tests

- Unit tests in `internal/hostd` (fake mode) verifying validation, rollback on failed `testparm`, missing-Samba error code, and zero password leakage in logs or argv.
- VM test in `test/vm` installing `samba`, creating a share and user, mounting/reading via `smbclient`, confirming unreadable folders stay hidden, and confirming pre-existing `smb.conf` lines survive untouched.
