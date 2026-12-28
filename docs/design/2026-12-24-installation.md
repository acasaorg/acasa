# Installation

Status: agreed · 24 December 2026 · [Issue 23](https://github.com/acasaorg/acasa/issues/23)

Built with the first pull requests of the issue: the present is in [installer.md](../architecture/installer.md). Since 28 December 2026 it installs [on any distribution](2026-12-28-install-on-any-distribution.md), not only on a supported one.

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
| `…/updater` | `root` 0700 | `acasa-updater` and its journal, outside of every release. Comes with the update |
| `…/installation.json` | `root` 0644 | The version that the data belongs to, and whether the installation is finished. Always replaced as a whole |
| `/etc/acasa` | `root` 0755 | Configuration. Empty until there is some |
| `/etc/systemd/system/acasa*` | `root` 0644 | Copies of the release's units, and a drop-in file for another port |
| `/etc/sysusers.d/acasa.conf` | `root` 0644 | Describes the Linux user `acasa` |
| `/run/acasa/hostd.sock` | `root:acasa` 0660 | How `acasad` reaches `acasa-hostd`. The unit creates the folder and gives the group |
| `/usr/local/bin/acasa` | link | The command line. Written only by the installer |

- Every file is replaced as a whole: written next to its place, flushed to disk, renamed, and its folder flushed too. So no later step is on the disk without the earlier ones.
- The installer sets the rights itself, and compares them too. With the strict umask of a hardened server, `acasad` couldn't open its own program.
- **The units are copies, not links into `/var/lib`.** systemd reads them before it mounts a separate `/var`. So an update replaces them too, and a rollback brings the old ones back.
- `acasad` can write only to `core`. The units forbid the rest, also if `acasad` is taken over.
- The Linux user `acasa` is a system user without a shell. `systemd-sysusers` creates it from a file in `/etc/sysusers.d`, which works the same on every distribution. If somebody is already called `acasa`, the installer refuses: that person would own the accounts. Its own user is the one whose home folder is `core`.
- systemd holds the port in `acasad.socket`, so `acasad` never needs the right to open port 80. Another port is a drop-in file next to the unit, which survives updates but not an uninstall.

## How it installs

`install.sh` only finds out the processor, downloads one archive, compares its checksum, unpacks it and starts `acasa install` from it. All of it is one function that the last line calls, so half a script does nothing. Everything else is Go.

`acasa install` first looks, and changes nothing until every answer is yes:

- root, [everything that acasa needs](2026-12-28-install-on-any-distribution.md) from the system, and a complete release for this processor
- 1 GB of space, and programs may run from `/var/lib` (no `noexec`)
- a free port, or one that acasa itself already holds
- nobody else is called `acasa`, and nobody else is in the group `acasa`. They could talk to `acasa-hostd`
- `/usr/local/bin/acasa` is missing or acasa's own link
- acasa's units, its port file and `/etc/sysusers.d/acasa.conf` are missing or its own, and no package brings a unit with the same name
- acasa's folders are missing or real folders, not links
- no update is open in the journal
- no other version is installed. That is the job of the update, which can go back. An installation that never finished doesn't count, so any version may continue it
- this version isn't older than the one that the data belongs to, also after an uninstall. It couldn't read the data

Then it works in this order:

1. Create the user and the folders.
2. Delete a `releases/<version>.partial` that was left over. Compare `releases/<version>` with the download. If anything is missing or different, copy the release to `releases/<version>.partial` and flush it to disk.
3. Stop acasa if it runs. Write the version into `installation.json` and take away the mark that the installation is finished. Then put the new copy in place of the old folder, point `current` to it, and copy the units.
4. Make a setup code, unless the server has an owner already.
5. Flush everything to disk, and let systemd read the units. Enable and start the services, and wait until both are ready and `acasad` answers. `acasa-hostd` reads the code only when it starts.
6. Flush the links that start acasa at boot. Mark the installation as finished, and print the address and the code.

**Every step can run again.** After a power cut, the same command starts from the beginning and arrives at the same result. So does a newer version, because the mark is gone before anything that runs is touched. It never deletes `core` or `hostd`. Because only a hash of the setup code is saved, a second run on a server without an owner makes a new code, and the old one stops working. The installer makes the code itself, with the same Go function as `acasa-hostd --new-setup-code`.

**A newer version over data that was kept can't go back.** It changes the database, and only the update makes a copy first. The installer says so before it starts, and names the version that the data belongs to.

**When `installation.json` is missing or damaged,** the installer goes on without it. `acasad` checks the database itself: it refuses one from a newer version and leaves it unchanged. The installation then stays unfinished, and a newer version can continue it.

## How it uninstalls

`acasa uninstall` refuses while an update is open. Otherwise it works in this order, so that the command itself is there until the end and can run again after a power cut:

1. Stop and disable the services, and remove the units. Flush `/etc`: the programs can be on another disk, and units must never outlive them.
2. Take away the mark that the installation is finished.
3. Remove the updater, and every release except the program `acasa` of the current one.
4. Remove that program, the link to it if it is acasa's own, and files that a power cut left half written.

It keeps `core`, `hostd`, `installation.json`, `/etc/acasa`, the Linux user with its file, and everything that belongs to apps, and prints where they are. Installing again continues with them. There is no option that deletes data. The command only prints how to do it by hand.

## Which files are acasa's own

- **Every unit and `port.conf` starts with the line `# Managed by acasa.`,** and the description of the Linux user with its own first line. No list is needed, so it also works after a power cut and between versions. That is why these lines can never change.
- A file without the line, a link in its place and a masked unit belong to somebody else. `install` and `update` refuse and name them, and `uninstall` leaves them and says so. Drop-ins of the administrator, for example from `systemctl edit`, stay too.
- A group `acasa` without a user is acasa's own if its description is there: an earlier run was interrupted between the two. Then the installer goes on.

## One command at a time

`install`, `update` and `uninstall` hold a lock on `/run/acasa-install.lock` from the first check to the last step. A second one stops at once and says why. Linux lets go of the lock when the command ends, also after a crash.

## Who is trusted

- **The first installation trusts the website that `install.sh` comes from,** over HTTPS. The script holds the checksum of the archive. A signature checked by the same download would add nothing, because whoever changes one can change the other. Checking the signature by hand helps only against a key from another place, so its fingerprint is also in the repository.
- **Every update trusts only the offline key,** which is built into the version that already runs. So updates are as trustworthy as the first installation was. See [releases.md](../architecture/releases.md).

This changes the rule in installer.md that the installer checks a signature.

## Only `internal/platform` runs programs

It may start the programs that [installer.md](../architecture/installer.md) lists, and later `apt-get`, always with an argument list and never through a shell. Nothing else in the installer may.

## What was rejected

- **A `.deb` package:** it can't bring data back after a failed update, and Arch would need another one.
- **Everything in one unit with `DynamicUser=`:** the user would have no fixed number, and folders shared with apps need one.
- **A folder in `/opt`:** the read-only system planned after 1.0 can only write to `/var` and `/etc`.

## Not decided here

The server's own certificate comes with [device pairing](../architecture/device-pairing.md), the first thing that uses it. The name `acasa.local` comes with [network identity](../architecture/network-identity.md). Until then the installer shows the IP address.

## How do we know it works?

On throwaway machines with Debian 13, Ubuntu 24.04 and 26.04, on amd64 and arm64:

- install, `acasa doctor`, restart the machine, install again, uninstall, install again: the owner can still sign in
- cut the power at many moments of installing and uninstalling, and run the command again
- the same version twice, also with a damaged release folder or a damaged `installation.json`
- continue an unfinished installation with a newer version, and install an older one over kept data
- with the update: roll back, uninstall, and install the old version again
- a taken port, a person called `acasa`, an open update, and a user who isn't root: nothing has changed afterwards
- as the user `acasa`: every folder except `core` refuses to be written
