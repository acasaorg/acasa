# Shares

Status: Planned · Step 2 · Risk: Yellow · Code: internal/shares

Folders that a Mac, a Windows PC or a phone opens over the home network.

## Rules

- Never rewrite a user's own `smb.conf`. acasa owns one generated file, which the main config includes.
- A share never shows a folder to somebody who can't read it.

## How it works

- **SMB** runs through Samba, configured by that one generated file.
- **Time Machine** is supported, so a Mac can back up to the server.
- **Discovery** runs through Avahi and wsdd, so the server appears by itself on Macs and on Windows PCs.

`acasa-hostd` manages shares, because that needs root.

## When it fails

- **The user already has Samba:** their settings stay as they are. Removing our include line removes acasa's part.

## Why this way

Many servers already have a Samba setup. Taking over the whole file would destroy it, so acasa adds one line to it.

## Tests

Step 2 is done when a Mac, a Windows PC and a phone can open an SMB share.

## Not yet

Everything.
