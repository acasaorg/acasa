# Installer

Status: Partial · Step 1 · Risk: Red · Code: cmd/acasa, install, internal/installer, internal/platform, internal/release

One command that puts acasa on a server you already have, and another that takes it away again.

Working today: `make install-script` builds `install.sh` for the branch `releases`, and the archives that it downloads from the release on GitHub. With them there, this installs acasa:

```sh
curl -fsSL https://raw.githubusercontent.com/acasaorg/acasa/refs/heads/releases/install.sh | sh
curl -fsSL https://raw.githubusercontent.com/acasaorg/acasa/refs/heads/releases/install.sh | sh -s -- --port 8080
```

`sudo acasa install` and `sudo acasa uninstall` do the work. That address is empty until the first release. It is on GitHub and not on a domain of our own, because whoever holds the domain could then bring any program to new servers.

## Rules

- **Supported in v1:** Debian 13 and Ubuntu 26.04, on amd64 and arm64. Every version is tested there before its release. Until then, tests run on Debian 13 alone.
- **Allowed everywhere else,** if the server has what acasa needs. The installer says that the system isn't tested, and goes on. It looks for abilities and never for the name of a distribution. The list is in the [design note](../design/2026-12-28-install-on-any-distribution.md).
- Never change a firewall or switch SELinux off. Print the command, or bring the rule that acasa needs.
- `install.sh` stays small. All real logic lives in Go, where it can be tested.
- Never upgrade the user's OS packages or Docker without asking.
- `acasa uninstall` removes acasa and leaves its data and the apps' data in place.
- **Look first, change later:** nothing changes until every check has passed. Every step can run again.

**Rules that keep the future ISO possible**

- Changing data lives only in `/var/lib/acasa`, except the identity of a server in [a private network](remote-access.md#how-it-works). Configuration lives only in `/etc/acasa`.
- Never write to `/usr` at runtime.
- The installer alone may also write acasa's units, the description of its Linux user, one link in `/usr/local/bin`, and a rule for SELinux. The ISO will bring these itself.
- Every OS difference goes through `internal/platform`. No `if debian` elsewhere.

## How it works

`install.sh` downloads one archive, compares its checksum, and starts `acasa install` from it. That checks the system, copies the files, starts the services, and prints the address and the setup code. Paths, owners, the order of the steps and their reasons are in the [design note](../design/2026-12-24-installation.md).

- `internal/installer/installer.go` has every step in order. `internal/release` knows every path, and replaces files so that a power cut leaves the old one or the new one. The updater uses it too.
- Every unit and `port.conf` starts with the line `# Managed by acasa.`. Installing, updating and uninstalling never replace or remove a file without it, and leave drop-ins of the administrator alone, such as `override.conf`. A release whose units lack the line is refused.
- One command at a time: `install`, `update` and `uninstall` hold a lock on `/run/acasa-install.lock`.
- `uninstall` writes the changes in `/etc` to the disk before it removes a program, because `/var` can be another disk.
- `internal/platform` is the only package that starts programs of the system: `systemctl`, `systemd-sysusers`, `semodule`, and `firewall-cmd` and `ufw` to ask whether the port is open.
- **SELinux:** `internal/release` gives every program the label `bin_t` when it writes it, so the updater does that too. The installer adds a rule called `acasa`, which keeps the labels when a system labels all files again.
- The units in `install/units` hold the limits of each program. A new right is added there together with the feature that needs it.
- `acasad` gets its port from systemd, and both services tell systemd when they are ready.
- The setup code proves who owns a fresh server. See [accounts.md](accounts.md).
- The server's own certificate arrives with [device pairing](device-pairing.md).
- `acasa uninstall` also removes an archive that waits for an update.
- Releases unpack into `/var/lib/acasa/releases/<version>`, with a `current` symlink. See [self-update.md](self-update.md).

The ISO itself will be a read-only Debian image, built with mkosi and systemd-sysupdate in its own repository, `acasa-os`, after 1.0.

## When it fails

- **The server doesn't have what acasa needs:** the installer names everything that is missing and changes nothing.
- **SELinux doesn't take the rule:** the installer says so, and acasa runs. If it stops after an upgrade of the system, installing again repairs the labels.
- **The checksum doesn't match:** nothing is installed.
- **The power goes in the middle:** run the same command again.

## Why this way

Unpacking releases into a folder works identically on every distribution, and a rollback doesn't depend on `apt`. The alternative, a package for each distribution, was rejected for that reason.

## Tests

`TestScript` in `test/vm/script_test.go` installs with one line, on the supported systems and on seven others: half a script, a changed archive, no archive, another port, a restart, all labels of SELinux again, and uninstalling.

`test/vm/install_test.go` runs on every supported system:

- `TestInstall`: a taken port, a person called `acasa`, installing twice, a restart, another port, uninstalling and installing again. The owner can still sign in. It also tries to write outside `core` with the limits of `acasad`.
- `TestPowerCuts`: the plug is pulled at many moments of installing and uninstalling, and the same command runs again.
- `TestForeignFiles`: units, a drop-in, a user description, a folder and a group that belong to somebody else, before installing and before uninstalling. Nothing touches them.
- `TestInterruptedUninstall`: the programs are on another disk, and the power goes away after only that one is saved.
- `TestVersions`: another version, an older one, an open update, and a damaged installation.

Step 1 is done when one command installs acasa on Debian and Ubuntu VMs.

## Not yet

- A release to download ([issue 23](https://github.com/acasaorg/acasa/issues/23)).
- Tests on arm64. The archive for it is built, but never started.
