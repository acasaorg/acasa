# Diagnostics

Status: Planned · Step 1 · Risk: Yellow · Code: internal/doctor, internal/network, internal/metrics, cmd/acasa

Finds out what is wrong with a server, and collects what somebody else needs to help.

## Rules

- The diagnostic bundle is redacted, so it is safe to share. No secrets, tokens or sign-in links.
- Host networking is read-only in v1. acasa never changes the server's IP address or firewall.
- "Usage statistics" are CPU, memory, disk and network per app and for the server. They never leave the server.

## How it works

**`acasa doctor`** runs built-in health checks: disk SMART and mounts, Btrfs status, permissions, systemd units, the Docker daemon, remote reachability and pending updates. They are available through the command line and the API.

**`acasa diag`** makes the redacted bundle with one click or one command. The bug report form asks for its output.

**Host networking** is a status view: interfaces, link speed, IPv4 and IPv6, gateway, DNS and the mDNS hostname.

**Metrics** come from procfs and cgroup v2, and are stored in `metrics.db`. See [database.md](database.md).

## When it fails

- **Docker, a disk or the internet is down:** the check says so. The command itself still works.
- **`acasad` doesn't start:** `acasa doctor` should still run from the command line. Confirm this when it is built.

## Why this way

One set of checks serves the command line, the interface and AI assistants, so all three give the same answer. Editing the network is not in v1. No reason was recorded, but a mistake there can lock the user out.

## Tests

Step 1 is done when `acasa doctor` reports green on fresh Debian and Ubuntu VMs.

## Not yet

Everything. `cmd/acasa` only checks that it starts.
