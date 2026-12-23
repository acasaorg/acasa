# Installer

Status: Planned · Step 1 · Risk: Red · Code: install, internal/platform

One command that puts acasa on a server you already have, and another that takes it away again.

## Rules

- **Supported in v1:** Debian 13, Ubuntu 24.04 and 26.04, on amd64 and arm64.
- `install.sh` stays small. All real logic lives in Go, where it can be tested.
- Never upgrade the user's OS packages or Docker without asking.
- `acasa uninstall` removes acasa and leaves the apps' data in place.

**Rules that keep the future ISO possible**

- Changing data lives only in `/var/lib/acasa`. Configuration lives only in `/etc/acasa`.
- Never write to `/usr` at runtime.
- Every OS difference goes through `internal/platform`. No `if debian` elsewhere.

## How it works

`install.sh` checks the system, installs OS packages, downloads the signed release, starts the services, and prints the address and the setup code.

- The setup code proves who owns a fresh server. See [accounts.md](accounts.md).
- The installer creates the server's own certificate. See [https.md](https.md).
- Releases unpack into `/var/lib/acasa/releases/<version>`, with a `current` symlink. See [self-update.md](self-update.md).

Keeping `internal/platform` isolated lets Arch Linux and CachyOS Server join after 1.0 without touching core code.

The ISO itself will be a read-only Debian image, built with mkosi and systemd-sysupdate in its own repository, `acasa-os`, after 1.0.

## When it fails

- **The system isn't supported:** the installer says so and changes nothing.
- **The signature doesn't match:** nothing is installed.

## Why this way

Unpacking releases into a folder works identically on every distribution, and a rollback doesn't depend on `apt`. The alternative, a package for each distribution, was rejected for that reason.

## Tests

Step 1 is done when one command installs acasa on Debian and Ubuntu VMs.

## Not yet

Everything. There is no installer and no release.
