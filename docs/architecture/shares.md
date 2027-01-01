# Shares

Status: Partial · Step 2 · Risk: Yellow · Code: internal/shares

Folders that a Mac, a Windows PC or a phone opens over the home network.

Working today: `internal/shares` validates shares, renders acasa's managed Samba include file (including Time Machine `fruit` VFS and quota settings) and Avahi `_smb._tcp`/`_adisk._tcp` XML, and adds/removes the single `include =` line in `smb.conf` without altering user settings.

## Rules

- Never rewrite a user's own `smb.conf`. acasa owns one generated file, which the main config includes.
- A share never shows a folder to somebody who can't read it.

## How it works

Nothing calls this package yet. The plan:

- **SMB** runs through Samba, configured by that one generated file (`/etc/samba/acasa.conf`, referenced via a single `include =` line in `/etc/samba/smb.conf`). Every share sets `guest ok = no`, `hide unreadable = yes`, `access based share enum = yes`, and explicit `valid users`.
- **Time Machine** is supported, so a Mac can back up to the server.
- **Discovery** runs through Avahi (`/etc/avahi/services/acasa-smb.service`) and wsdd, so the server appears by itself on Macs and on Windows PCs.

`acasa-hostd` will manage shares, because that needs root.

## When it fails

- **The user already has Samba:** their settings stay as they are. Removing our include line removes acasa's part.

## Why this way

Many servers already have a Samba setup. Taking over the whole file would destroy it, so acasa adds one line to it.

## Tests

- `internal/shares` tests share/user/path injection validation, case-insensitive duplicate rejection, Time Machine VFS and Avahi `_adisk._tcp` XML generation, and adding/removing acasa's include line while preserving a user's existing `smb.conf` verbatim.
- Step 2 is done when a Mac, a Windows PC and a phone can open an SMB share.

## Not yet

Wiring `acasa-hostd` RPCs to reload Samba/Avahi/wsdd, Samba user password sync, and the API/web share management screens.
