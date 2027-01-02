# Verification guide

Status: Partial · Bootstrap · Risk: Green · Code: none, this is a verification guide

How to prove that a change works on real programs before calling it done. Automated tests catch regressions in parts; this guide lists the scenarios to exercise with disposable data or inside a test VM when using the `finish-feature` skill. Scenarios below apply as each area is wired into the running programs; [build-order.md](build-order.md) tracks what works on a server today.

## Rules

- Run against disposable data, `--fake` mode on the developer's PC, or a QEMU VM (`make vm-test`) for anything touching root, disks, systemd or Docker.
- Never run disk-changing commands or `acasa-hostd` without `--fake` on the developer's PC.
- Record real observations: the command or screen, the steps taken, what happened, and what was **not** tested. Never report a check as passed unless it ran.
- For visible web changes, check both light and dark themes, phone width (320 px with no horizontal overflow) and keyboard-only navigation, and keep before-and-after captures when useful for the owner.

## How it works

Pick every section that your change can affect, exercise the happy path, and trigger at least one real failure.

### Apps, store and gateway

- Install an app from a signed test catalogue, start it, open it through the gateway, write a piece of data inside the app, stop and restart it, and verify the data remains.
- Trigger a deliberate failure: an app asking for privileged rights or the Docker socket must be refused; a broken update must roll back both code and data; removing the app must leave no unlisted files behind.
- For member accounts, verify that admin-only app settings, `.env` values and Compose files are not returned by the API or shown on screen.

### Storage, files and shares

- **Storage (VM only):** run `Plan`, confirm, and `Apply(planID)` on a virtual disk; verify `Apply` refuses if the disk identity changed; trigger a mid-step `powerCut` and verify journal recovery leaves no corrupt state. Never touch host disks.
- **Files:** run `acasa-filed` as two separate Linux users in a VM; verify `os.Root` containment, upload to an existing name (refused, never silently overwritten), upload across subvolumes, `Range` streaming, trash and restore.
- **Shares:** verify config generation, reload and access as the right Linux user in a VM; verify a user without a grant is refused.

### Backups and restore

- Create an encrypted backup in a VM, wipe the machine, and restore from the recovery key alone.
- Verify the restored server starts, data is intact, and admin credentials or remote access links follow the rules in [backups.md](backups.md).

### Accounts, access and pairing

- Complete setup with a setup code, sign in, verify wrong-password throttling, and verify admin step-up proof rejects missing, replayed or expired proof.
- Verify a member cannot reach admin routes or another person's alerts, files or tokens.
- Change a password or revoke admin rights and confirm active sessions, API tokens and open approvals for that account end immediately.

### Remote access and network identity

- Never join a real Tailscale, Headscale, Pangolin or NetBird account in tests. Use `testcontrol` with a local loopback DERP server or a local Headscale instance on `127.0.0.1`.
- Verify per-app isolation (reaching an unshared app fails), forged `X-Acasa-*` headers are stripped, tagged or subnet-routed callers receive no identity, and stopping or disconnecting makes the app unreachable.

### Notifications, activity and diagnostics

- Point channels only at local fake SMTP, ntfy and webhook listeners on `127.0.0.1`.
- Verify a new alert appears in two open tabs via SSE without polling, stored channel secrets never reappear in responses or DOM, a failed test shows its reason in plain words, and `acasa diag` redacts secrets, tokens and sign-in links.

### Self-update and installer

- Run `make vm-test` on Debian 13, and before a release also on Ubuntu 26.04: fresh install, `acasa doctor` green, deliberately broken update with a schema migration rolling back cleanly (including when the new `acasa-hostd` fails to start), and uninstall keeping user data.

### Web interface

- Open every affected screen in light and dark themes at laptop and 320 px phone width.
- Walk the flow by keyboard alone, confirm loading, empty, error and offline states, verify zero raw colours outside `design/tokens.json` and zero hardcoded English sentences outside `acasa-translations`.

## When it fails

If a verification step fails or exposes a gap in another area, fix it if it blocks the task or can lose data; otherwise add one line under "Found on the way" in [ROADMAP.md](../../ROADMAP.md) and report it clearly to the owner.

## Why this way

Unit tests often mock the boundaries where real bugs live: permissions, sockets, subvolumes, SSE updates and phone layouts. Writing down concrete per-area checks keeps agents from stopping at green unit tests without making every change run every slow suite.

## Tests

`docs/feature_docs_test.go` verifies this file is indexed in [docs/README.md](../README.md) and carries a valid status line.

## Not yet

- Real-hardware 3-disk pool verification checklist (arrives before "Preview" leaves multi-disk Btrfs pools in [storage.md](storage.md)).
- Native Android and iOS companion verification cases (arrive with steps 6 and 7).
