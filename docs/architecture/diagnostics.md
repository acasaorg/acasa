# Diagnostics

Status: Partial · Step 1 · Risk: Yellow · Code: internal/doctor, internal/network, internal/metrics, cmd/acasa

Finds out what is wrong with a server, and collects what somebody else needs to help.

## Rules

- The diagnostic bundle is redacted, so it is safe to share. No secrets, tokens or sign-in links.
- Host networking is read-only in v1. acasa never changes the server's IP address or firewall.
- "Usage statistics" are CPU, memory, disk and network per app and for the server. They never leave the server.
- Only admins see the measurements of the whole server.
- What a server can't measure is missing, never 0. A virtual machine often has no temperature.

## How it works

**`acasa doctor`** runs built-in health checks in `internal/doctor` through `acasa doctor` and `GET /api/v1/doctor` (admins only). Today it checks `acasad`, `acasa-hostd` (socket, setup state, audit log, version match), installation paths and permissions, data filesystem mount options and free space, database file privacy and header integrity, host networking, and system clock and memory. Checks for disks/SMART, Btrfs, systemd units, Docker, remote reachability and pending updates join with those features.

**`acasa diag`** builds a redacted `.tar.gz` diagnostic bundle through `acasa diag` and `GET /api/v1/diag` (admins only). Every section passes through `internal/doctor.Redact` before being written, and databases, credentials and setup codes are never included.

**Host networking** is a read-only status view in `internal/network` (`GET /api/v1/network`, admins only): interfaces, link speed, IPv4 and IPv6, gateway, DNS and the mDNS hostname. Missing files or sensors leave their fields out instead of failing the rest.

**Metrics** come from procfs and cgroup v2, and are stored in `metrics.db`. See [database.md](database.md). `acasad` measures every 2 seconds and sends the numbers to open pages of admins. The average of each minute is kept for 48 hours, and of each 15 minutes for 90 days. `GET /api/v1/metrics` returns the past in at most about 400 steps.

Old lines are deleted only after the clock has run for an hour without a jump, or one wrong minute could delete everything. A clock that stays wrong for longer, for example with an empty battery and no internet, can still cost the past measurements. Nothing else depends on them.

Only real disks and network cards count. Where acasa finds none, as in some containers, the value is missing. Containers, bridges, partitions and RAID would count the same bytes twice. "Disk used" is about the disk with acasa's own data, until [storage](storage.md) knows the others.

## When it fails

- **Docker, a disk or the internet is down:** the check says so. The command itself still works.
- **`metrics.db` is damaged:** acasa sets it aside and starts a new one. Without any file, the live numbers still work.
- **`acasad` doesn't start:** `acasa doctor` and `acasa diag` still run from the command line and report that `acasad` is unreachable.

## Why this way

One set of checks serves the command line, the interface and AI assistants, so all three give the same answer. Editing the network is not in v1. No reason was recorded, but a mistake there can lock the user out.

## Tests

`internal/metrics` reads recorded `/proc` and `/sys` files, also with some of them missing, and a damaged database. One measurement takes about half a millisecond on a laptop.

`internal/network` reads recorded `/proc`, `/sys`, `/etc` and `/run` files covering interfaces, link speed, IPv4 and IPv6 gateways, DNS (including systemd-resolved stub fallback), mDNS hostname (only when Avahi is running), and missing files. `internal/api` checks that only admins can read `GET /api/v1/network`.

`internal/doctor` and `cmd/acasa` test a healthy server, a fresh server waiting for setup, each subsystem broken once, `EACCES` returning `unknown` instead of `ok`, running when `acasad` and `acasa-hostd` are down, and searching a diagnostic bundle for planted secrets. `internal/api` checks that only admins can read `GET /api/v1/doctor` and `GET /api/v1/diag`.

Step 1 is done when `acasa doctor` reports green on fresh Debian and Ubuntu VMs.

## Not yet

Checks for parts that don't exist yet (disk SMART, Btrfs, systemd units, Docker, remote reachability, pending updates), and metrics per app, which come with the first app.
