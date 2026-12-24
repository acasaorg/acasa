# Installer

Status: Planned · Step 1 · Risk: Red · Code: install, internal/platform

One command that puts acasa on a server you already have, and another that takes it away again.

## Rules

- **Supported in v1:** Debian 13, Ubuntu 24.04 and 26.04, on amd64 and arm64.
- `install.sh` stays small. All real logic lives in Go, where it can be tested.
- Never upgrade the user's OS packages or Docker without asking.
- `acasa uninstall` removes acasa and leaves its data and the apps' data in place.
- **Look first, change later:** nothing changes until every check has passed. Every step can run again.

**Rules that keep the future ISO possible**

- Changing data lives only in `/var/lib/acasa`. Configuration lives only in `/etc/acasa`.
- Never write to `/usr` at runtime.
- The installer alone may also write acasa's units, the description of its Linux user, and one link in `/usr/local/bin`. The ISO will bring these itself.
- Every OS difference goes through `internal/platform`. No `if debian` elsewhere.

## How it works

`install.sh` downloads one archive, compares its checksum, and starts `acasa install` from it. That checks the system, copies the files, starts the services, and prints the address and the setup code. Paths, owners, the order of the steps and their reasons are in the [design note](../design/2026-12-24-installation.md).

- The setup code proves who owns a fresh server. See [accounts.md](accounts.md).
- The server's own certificate arrives with [device pairing](device-pairing.md).
- Releases unpack into `/var/lib/acasa/releases/<version>`, with a `current` symlink. See [self-update.md](self-update.md).

Keeping `internal/platform` isolated lets Arch Linux and CachyOS Server join after 1.0 without touching core code.

The ISO itself will be a read-only Debian image, built with mkosi and systemd-sysupdate in its own repository, `acasa-os`, after 1.0.

## When it fails

- **The system isn't supported:** the installer says so and changes nothing.
- **The checksum doesn't match:** nothing is installed. Updates check a signature instead, with a key that the server already has.
- **The power goes in the middle:** run the same command again.

## Why this way

Unpacking releases into a folder works identically on every distribution, and a rollback doesn't depend on `apt`. The alternative, a package for each distribution, was rejected for that reason.

## Tests

Step 1 is done when one command installs acasa on Debian and Ubuntu VMs.

## Not yet

Everything. There is no installer and no release.
