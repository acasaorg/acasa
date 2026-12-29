# One line to install, on any distribution

Status: built. The website is `https://orga.casa`, and it is empty until the first release · 28 December 2026 · Red

The present is in [installer.md](../architecture/installer.md). This adds to the [installation](2026-12-24-installation.md), and replaces its rule that only a supported system may install.

## Problem

`acasa install` refused everything except Debian 13 and Ubuntu 26.04. The owner decided on 28 December 2026: these two are supported and tested, and acasa may be installed on anything else. There was also no `install.sh`. What does a server really need, and what should the script do itself?

## What others do

| | Tailscale | ReCasaOS | acasa |
| --- | --- | --- | --- |
| Length of the script | 750 lines | 3,400 lines | 90 lines, the rest is in Go |
| How it installs | Adds a package source for each distribution | Installs a dozen packages and Docker, then unpacks | Unpacks one archive. No packages |
| Another distribution needs | New lines in the script | New lines in the script | Nothing |
| Before it changes something | Looks at the name of the system | Looks at name, memory and disk | Looks at everything that the installation needs, and names all problems at once |
| Checks the download | Through the package manager | SHA-256 in the script | SHA-256 in the script |
| Run again after a failure | Mostly works | Puts the old files back after an update | The same command always goes on |

From Tailscale come the function around everything, so that half a download does nothing, and the search for `sudo`, `doas` or `run0`. From ReCasaOS comes the checksum inside the script. No code was copied.

## What a server needs

The installer asks for abilities, never for the name of a distribution:

- Linux on amd64 or arm64
- systemd 247 or newer, with `systemd-sysusers`. An older one ignores some of the limits of `acasad` without an error
- `/etc/systemd/system`, `/usr/local/bin` and `/var/lib` that can be written to. NixOS fails here, before anything has changed
- `curl` or `wget`, `tar`, `gzip`, `sha256sum` and `mktemp`, for the script alone

So it doesn't install on Alpine, Devuan and Void (no systemd), NixOS, RHEL 8 and Debian 10 (systemd too old).

## What was in the way

Tried in virtual machines. Arch worked at once. Four things were different elsewhere:

- **SELinux** (Fedora, AlmaLinux, openSUSE) doesn't let systemd start a program from `/var/lib`. So acasa gives its programs the label `bin_t` when it writes them, in the same step for an installation and an update. The installer also adds a small rule with `semodule`, or a system that labels all files again would take the label away. SELinux needs five to seven seconds for that, once. `acasa uninstall` removes the rule.
- **Firewalls** (`firewalld`, `ufw`) can keep other devices out. The installer never changes one. It prints the command that opens the port.
- **`sudo acasa`** isn't found on AlmaLinux and RHEL, because `sudo` doesn't look into `/usr/local/bin` there. The installer then says so, with the whole path.
- **The port** can still be in use in the first 5 seconds after a start of the server, with systemd before 254 (AlmaLinux 9, Debian 12). Login prompts that are about to start keep a copy of it. So the installer and the updater try again for 10 seconds.

## Speed

- No package manager runs, which is where other installers spend their time.
- The programs are built without the tables that only a debugger reads. The download went from 51 to 26 MB.
- Measured in virtual machines with two processors, without the time of the download: 1.3 to 2.5 seconds, and 8 to 10 with SELinux.

## What was rejected

- **Packages for each distribution:** see the [installation](2026-12-24-installation.md).
- **Asking "this isn't supported, go on?":** with `curl | sh` there is often nobody to answer. It says so in one line, and goes on.
- **Opening the firewall by itself:** it is a decision about the whole server.
- **Switching SELinux off, or to warnings:** it protects everything else on the server.
- **zstd or xz for the archive:** a fifth smaller, but small systems have no program to unpack them.
- **Checking a signature in the script:** see "Who is trusted" in the [installation](2026-12-24-installation.md).

## How do we know it works?

`TestScript` in `test/vm` does what a person does, on the two supported systems and on seven others: Debian 12, Ubuntu 24.04, Fedora 44, AlmaLinux 9 and 10, openSUSE Leap 16.1 and Arch. See [testing.md](../architecture/testing.md).
