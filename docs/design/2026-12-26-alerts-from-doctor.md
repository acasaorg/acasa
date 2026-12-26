# Alerts from `acasa doctor`

Date: 2026-12-26 · Status: Implemented in [notifications.md](../architecture/notifications.md) and [diagnostics.md](../architecture/diagnostics.md)

## Problem

`acasad` has an alert inbox, delivery channels (email, ntfy, webhook), live browser events and localized alert texts, but nothing raises real alerts automatically yet. Admins only discover a filling disk, a degraded Btrfs pool, a broken audit log or a wrong clock when they remember to open the server or run `acasa doctor` by hand.

## Decision

Run a subset of the existing `internal/doctor` checks inside `acasad` in the background (`internal/notifications/monitor.go`) on a slow cadence, raising system alerts (`account_id = NULL`, visible to admins) on state transitions and sending an `info` alert when a problem ends.

No second set of health checks is written: `doctor.RunChecks` runs the exact same check functions used by `acasa doctor` and `GET /api/v1/doctor`.

### Which checks alert (and which stay out)

Only non-root, directly actionable checks run in the background monitor:

| Problem family | `doctor` check | Problem -> alert code (severity) | Recovery alert (`info`) |
| --- | --- | --- | --- |
| Disk space | `storage` | `disk_low` -> `disk_space_low` (`warning`), `disk_critical` -> `disk_space_critical` (`critical`) | `disk_space_ok` |
| Disk mount | `storage` | `mount_readonly` -> `disk_readonly` (`critical`) | `disk_writable` |
| Btrfs pools | `btrfs` | `missing_device` -> `btrfs_missing_device` (`critical`), `readonly` -> `btrfs_readonly` (`critical`) | `btrfs_ok` |
| System helper | `hostd` | `unreachable` -> `hostd_unavailable` (`critical`), `audit_log_broken` -> `hostd_audit_broken` (`critical`), `credentials_damaged` -> `hostd_credentials_damaged` (`critical`) | `hostd_recovered` |
| Database | `database` | `database_corrupt`, `database_not_regular` -> `database_damaged` (`critical`) | `database_ok` |
| Memory | `system` | `memory_low` -> `memory_low` (`warning`) | `memory_ok` |
| Clock | `system` | `clock_skew` -> `clock_wrong` (`warning`) | `clock_ok` |

Checks kept out of the background monitor:

- **`acasad`**: `acasad` cannot alert about itself being unreachable (`SelfHealthy: true`).
- **`installation`** and **`updates`**: inspect root-owned paths (`/var/lib/acasa/hostd`, `/var/lib/acasa/updater`, mode `0700`); non-root `acasad` receives `permission_denied`.
- **`systemd`**: spawns `systemctl` subprocesses; `acasa-hostd` availability is already checked directly over its Unix socket by `hostd`.
- **`network`**: LAN-only home servers legitimately lack a default gateway or DNS server (`no_gateway`, `no_dns`), and `no_link` cannot deliver external alerts anyway.
- **Transient/non-actionable codes** inside included checks: `unknown` / `permission_denied`, `hostd` `setup_waiting` and `version_mismatch` (normal during rolling updates), and `database` `not_created` and `metrics_corrupt` (auto-recreated by `acasad`).

### Cadence and idle CPU

- **Startup delay**: 30 seconds, so boot, NTP sync and `acasa-hostd` startup settle before the first check.
- **Check interval**: every 5 minutes. Running the five selected checks (`statfs`, `/proc/self/mountinfo`, `/proc/meminfo`, `/sys/fs/btrfs`, SQLite header read and one local Unix-socket RPC) takes a few milliseconds every 300 seconds — well under 0.01% of one CPU core, far below the 1% idle budget.

### Avoiding repeats, flapping and restart storms

1. **Edge-triggered**: one alert when a problem begins, never one per run while the problem persists.
2. **Consecutive confirmation**: threshold and transient conditions (`disk_space_low`, `disk_space_critical` on initial entry, `memory_low`, `clock_wrong`, `hostd_unavailable`) require **2 consecutive unhealthy readings** before alerting. Hard faults (`disk_readonly`, `btrfs_missing_device`, `btrfs_readonly`, `hostd_audit_broken`, `hostd_credentials_damaged`, `database_damaged`) alert on the first detection.
3. **Hysteresis**: a value hovering around a threshold must not oscillate between warning and ok:
   - **Disk space** alerts below the `doctor` limits (2 GiB floor, or <10% capped at 20 GiB; critical at 1 GiB floor, or <5% capped at 5 GiB), and only clears once free space stays at or above **3 GiB AND (>= 12% OR >= 25 GiB)** for 2 consecutive runs.
   - **Memory** alerts below `128 MiB` available, and only clears once available memory stays at or above **192 MiB** for 2 consecutive runs.
   - All other families require **2 consecutive healthy readings** to clear and emit their `info` recovery alert.
4. **Severity escalation**: escalating from `disk_space_low` (`warning`) to `disk_space_critical` (`critical`) alerts immediately without waiting for cooldown. Downgrading from `critical` to `warning` stays active without sending a second alert.
5. **Re-entry cooldown**: after a family recovers, re-alerting for the same severity waits at least **30 minutes** since the previous alert in that family (severity escalation bypasses cooldown).
6. **No false clears on short-circuited checks**: when `storage` returns `mount_readonly` (skipping `statfs`), `disk_space` sees no observation and keeps its state; when `system` returns `clock_skew` (skipping `meminfo`), `memory` keeps its state.
7. **Restart persistence without a migration**: on startup, the monitor reads recent system alerts (`account_id IS NULL`) from the existing `alerts` table (`ListSystemAlertHistory`). For each family, the newest alert determines whether a problem is already active (and when it last alerted). Restarting `acasad` during an ongoing problem therefore never re-alerts, and once the problem is fixed after the restart, the monitor still sends the `info` recovery alert. Trade-off: if an admin manually deletes an active alert from the inbox right before restarting `acasad`, that problem is treated as new on the next start; this avoids adding a SQLite migration while other branches add migrations in parallel.
