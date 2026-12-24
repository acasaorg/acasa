# Installation

Status: agreed · 24 December 2026 · [Issue 23](https://github.com/acasaorg/acasa/issues/23)

## Problem

Where does acasa live on a server, who owns which file, and what happens when the installation stops in the middle? `acasa doctor`, the update and the uninstaller all need the same answer.

## Where everything is

| Path | Owner and mode | What |
| --- | --- | --- |
| `/var/lib/acasa` | `root` 0755 | Everything that changes |
| `…/releases/<version>` | `root` 0755 | One release: `bin/` and `units/`. Never changed after it is complete |
| `…/releases/current` | link | The release that runs |
| `…/core` | `acasa` 0700 | `acasa.db` and `metrics.db` |
| `…/hostd` | `root` 0700 | Admin passwords and the audit log |
| `…/updater` | `root` 0700 | `acasa-updater` and its journal, outside of every release |
| `/etc/acasa` | `root` 0755 | Configuration. Empty until there is some |
| `/etc/systemd/system/acasa*` | `root` 0644 | Copies of the release's units |
| `/run/acasa/hostd.sock` | `root:acasa` 0660 | How `acasad` reaches `acasa-hostd` |
| `/usr/local/bin/acasa` | link | The command line. Written only by the installer |

- **The units are copies, not links into `/var/lib`.** systemd reads them before it mounts a separate `/var`.
- `acasad` can write only to `core`. The units forbid the rest, also if `acasad` is taken over.
- The Linux user `acasa` is a system user without a shell. `systemd-sysusers` creates it from a file in `/etc/sysusers.d`, which works the same on every distribution.
- systemd holds the port in `acasad.socket`, so `acasad` never needs the right to open port 80. Another port is a drop-in file next to the unit, which survives updates.

## How it installs

`install.sh` only finds out the processor, downloads one archive, compares its checksum, unpacks it and starts `acasa install` from it. Everything else is Go.

`acasa install` first looks, and changes nothing until every answer is yes: root, a supported system, systemd, the right processor, a free port, 1 GB of space, and no newer acasa. Then it works in this order:

1. Create the user and the folders.
2. Copy the release to `releases/<version>.partial`, flush it to disk, and rename it.
3. Point `current` to it, and copy the units and the updater.
4. Make a setup code, unless the server has an owner already.
5. Start the services, or start them again, and wait until `acasad` answers. `acasa-hostd` reads the code only when it starts.
6. Print the address and the code.

**Every step can run again.** After a power cut, the same command starts from the beginning and arrives at the same result. It never deletes `core` or `hostd`. Because only a hash of the setup code is saved, a second run on a server without an owner makes a new code, and the old one stops working.

A server with another version is not changed: that is the job of the update, which can go back.

## How it uninstalls

`acasa uninstall` stops and removes the services, the releases, the updater and the link. It keeps `core`, `hostd`, `/etc/acasa`, the Linux user and everything that belongs to apps, and prints where they are. Installing again continues with them. There is no option that deletes data. The command only prints how to do it by hand.

## Who is trusted

- **The first installation trusts the website that `install.sh` comes from,** over HTTPS. The script holds the checksum of the archive. A signature checked by the same download would add nothing, because whoever changes one can change the other. The page also shows how to check the signature by hand.
- **Every update trusts only the offline key,** which is built into the version that already runs. See [releases.md](../architecture/releases.md).

This changes the rule in installer.md that the installer checks a signature.

## Only `internal/platform` runs programs

It may start `systemctl`, `systemd-sysusers` and later `apt-get`, always with an argument list and never through a shell. Nothing else in the installer may.

## What was rejected

- **A `.deb` package:** it can't bring data back after a failed update, and Arch would need another one.
- **Everything in one unit with `DynamicUser=`:** the user would have no fixed number, and folders shared with apps need one.
- **A folder in `/opt`:** the read-only system planned after 1.0 can only write to `/var` and `/etc`.

## Not decided here

The server's own certificate comes with [device pairing](../architecture/device-pairing.md), the first thing that uses it. The name `acasa.local` comes with [network identity](../architecture/network-identity.md). Until then the installer shows the IP address.

## How do we know it works?

On throwaway machines with Debian 13, Ubuntu 24.04 and 26.04, on amd64 and arm64:

- install, `acasa doctor`, restart the machine, install again, uninstall, install again: the owner can still sign in
- stop the installer after every step, and run it again
- a taken port, an unknown system, no space, and a user who isn't root: nothing has changed afterwards
- as the user `acasa`: every folder except `core` refuses to be written
