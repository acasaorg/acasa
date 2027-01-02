# Running curated apps in acasa-hostd

Status: agreed · 2 January 2027 · Red · [Roadmap Task 1](../../ROADMAP.md)

## Goal

Give `acasa-hostd` its first typed, verified control over Docker so it can install, start, stop, inspect, and remove one curated app (Uptime Kuma) from a signed catalogue, keeping the app's data across restarts and refusing any app that breaks the safety rules.

The store, gateway, app updates, and backups all depend on a running app in `acasa-hostd`.

## Out of scope

- Web interface, HTTP API routes in `acasad`, `ListApps`, and the App Store screen (Task 2).
- Gateway routing, sealed cookies, `Host` checks, and step-up UX for destructive uninstall (Task 3).
- App updates, snapshots, and rollback (Task 4).
- Backups and restores of app data (Task 5).
- Multi-container apps, generated secrets, `${APP_URL}`, `${SETTING_*}`, shared folders, GPU passthrough, and custom Compose overrides (Tasks 2, 8, and v1.1).

## Options and decision

### 1. How `acasa-hostd` gets catalogue files without internet access

`acasa-hostd` never connects to the internet.

- **Option A (chosen): Caller sends raw signed bytes (`envelope`, `manifest`, `compose`); `acasa-hostd` verifies everything itself.** Mirrors `UpdateAcasa` (`proto/acasa/hostd/v1/hostd.proto`). `acasa-hostd` verifies the Ed25519 signature of `envelope` against its compiled-in catalogue public key (separate from `channel.OfflineKey`), enforces a persisted monotonic `min_sequence`, checks expiry and blocked versions, verifies SHA-256 digests of `manifest` and `compose`, validates `manifest` with `catalogue.ValidateManifest`, explicitly refuses `manifest.HasSecurityExceptions()` (and in Task 1 refuses unsupported `Secrets`, required `Settings`, and `GPU == "required"`), and validates and rewrites `compose` with `apps.Check`. Docs (`root-boundary.md`, `apps.md`) are updated in the same commit to state that signed bytes travel over gRPC just like `UpdateAcasa` and are never trusted before verification.
- **Option B (rejected): Give `acasa-hostd` internet access.** Exposes the root daemon to network parsers, DNS, and TLS bugs.

For tests before a real catalogue signing key exists (Task 6), a separate deterministic test catalogue key (`internal/catalogue/testkey`) is injected only into `TEST_SITE` builds, and `make release` verifies no production binary trusts it.

### 2. How `acasa-hostd` runs Docker Compose and inspects containers

- **Option A (chosen): Bundle `acasa-compose` built from `github.com/docker/compose/v5@v5.8.1` in `tools/compose`** (matching `compose-go/v2 v2.17.0`), built per `GOARCH` into `$(BIN)/acasa-compose`, packaged in `make release`, and checked in `check-go-modules` and `check-licenses`. Invoked via stdlib-only `internal/platform` (`Compose`) with `cmd.Dir` set to root-only `.acasa`, clean env (`PATH=/usr/bin:/bin`, `HOME=<private-tmp>`, `DOCKER_CONFIG=/nonexistent`, `DOCKER_HOST=unix:///var/run/docker.sock`), `--env-file /dev/null`, `-p acasa-<app-id>`, `-f <resolved.yaml>`, `Pdeathsig: syscall.SIGKILL`, and bounded timeouts.
- For Docker reachability (`GET /_ping`), Docker data-root lookup (`GET /info`), and live container status (`GET /containers/json?all=1&filters=...`), `internal/apps` uses a direct stdlib Unix-socket `http.Client` to `/var/run/docker.sock`. Zero subprocess overhead for `GetApp`, works even if `resolved.yaml` is missing, and defers adding the full Moby client dependency tree until logs/events arrive.
- **Option B (rejected): System `docker compose` plugin.** Debian 13 ships Compose v2; behavior diverges from `compose-go v2.17.0`.
- **Option C (rejected): Compose v5 Go SDK.** Rejected in [spike 1](2026-12-24-one-binary-and-compose.md).

### 3. Typed gRPC requests and who may call them

All requests travel over `/run/acasa/hostd.sock` (`0660 root:acasa`). Only `acasad` and `root` can connect.

| RPC | Gating | Purpose |
| --- | --- | --- |
| `InstallApp` | Mutating: requires claimed server, healthy credentials, writable audit log, no open self-update | Verify signed catalogue payloads + `apps.Check`, create app/data folders, run `apps.CheckFolders`, pull images, run `up -d`, run loopback HTTP health check, mark `ever_finished = true` |
| `StartApp` | Mutating (same) | Verify stored signed payloads offline (`VerifyStoredRelease`) + check persisted `blocked` list + `apps.Check` + `apps.CheckFolders`, run `up -d --pull never`, run loopback HTTP health check |
| `StopApp` | Mutating (same) | Run `acasa-compose stop` and record `desired_state = stopped` |
| `RemoveApp` | Mutating (same) | Run `acasa-compose down --remove-orphans` on the project `acasa-<id>`. Never on `<id>`, because that can be a project of somebody else, and Compose would delete its containers. With `delete_data = false` (default): keep `/var/lib/acasa/apps/<id>` and mark `desired_state = removed`. With `delete_data = true`: atomically rename `/var/lib/acasa/apps/<id>` to `.acasa-rm-<id>-<rand>`, remove it, and release `host_port` |
| `GetApp` | Read-only (answers even if audit log is broken or update is open) | Return app state (`installed`, `running`, `stopped`, `removed`, `unfinished`, `docker_unavailable`), version, `host_port`, `docker_available`, and live container statuses |

**Why `RemoveApp(delete_data)` instead of `MakePlan(DeleteAppData)` in Task 1:** `ConfirmPlan` in `internal/hostd/hostd.go` holds `Server.mu` across `p.run`, passes no `context.Context`, wraps errors into `codes.Internal`, and fires `WatchAdmins`. Putting Docker teardown and recursive deletion inside `ConfirmPlan` would block `GetStatus` and freeze a Task 3 uninstall UX contract prematurely under `buf breaking`. Task 3 will design uninstall confirmation UX cleanly.

`MaxRecvMsgSize` in `hostd.ServerOptions()` rises from 64 KiB to 1 MiB to fit signed catalogue envelopes, with strict per-field caps inside `InstallApp` (`envelope <= 512 KiB`, `manifest <= 64 KiB`, `compose <= 32 KiB`).

### 4. Concurrency, locking, and audit limits

- Long-running Docker calls (`pull`, `up`, `stop`, `down`, health check) and recursive deletes never hold `Server.mu`.
- `Server.mu` guards metadata, `apps.json`, `catalogue-seen.json`, and `appBusy map[string]bool`. Overlapping mutations for the same `app_id` fail immediately with `codes.Aborted` (`BUSY`).
- App mutations check `s.isInstalling()` (both on-disk update journal and `s.installing`), and `planUpdate` / `install` refuse while `len(s.appBusy) > 0`.
- Mutating operations record `started` and `done`/`failed` entries in `audit.jsonl` (without secrets, raw Compose YAML, or `apps.Refusal.Text` — only fixed reason codes). Catalogue signature, expiry, rollback, and policy refusals go through `recordRefusal` so nobody can fill `audit.jsonl`.

### 5. Where files live, authority rules, and systemd limits

Per-app portable folder (travels with future backups and rollbacks):

```text
/var/lib/acasa/apps/                       root:root 0700 (created by installer and acasa-updater)
  <app-id>/                                root:root 0700 (explicit Chown(0,0) + Chmod(0700))
    .acasa/                                root:root 0700 (unreachable by containers)
      app.json                             root:root 0600 (format: 1, app, version, secrets, ever_finished, digests)
      catalogue/<version>/                 root:root 0700
        envelope.json                      root:root 0600 (raw signed bytes, never re-marshaled)
        manifest.json                      root:root 0600 (raw verified bytes)
        compose.yaml                       root:root 0600 (raw verified bytes)
      resolved.yaml                        root:root 0600 (regenerated via apps.Check before every start)
    <data-folder>/                         0755 (explicit Chmod(0755) overriding UMask=0077; real dir, never symlink)
```

Server-local state (directly in `/var/lib/acasa/hostd/`, **outside** `hostd/state/` so self-update rollback never rolls back anti-rollback state and `internal/backup/backup_test.go` `TestStateHasNothingElse` stays green):

- `/var/lib/acasa/hostd/catalogue-seen.json` (`0600`, `"format": 1`): persisted `min_sequence` (`uint64`) and `blocked` (`map[appID]map[canonicalVersion]reason`).
- `/var/lib/acasa/hostd/apps.json` (`0600`, `"format": 1`): server-local `host_port` (`uint16` from `20000–20999`) and `desired_state` (`running`, `stopped`, `removed`).

**Authority and crash recovery between files:**

- `/var/lib/acasa/apps/<id>/.acasa/app.json` is the single source of truth for whether an app exists on disk and whether `ever_finished` is true.
- `InstallApp` allocates and flushes `host_port` in `apps.json` only *after* `apps.Check` and audit start succeed, immediately before placing `/var/lib/acasa/apps/<id>`. If a crash happens before `<id>` exists, retry reuses the port. If `apps.json` ever loses an entry while `app.json` exists, `StartApp` and `InstallApp` read `app.json` and lazily re-allocate a `host_port` — finished data is never orphaned (read-only `GetApp` never mutates `apps.json`).
- `ever_finished` is monotonic (`false -> true`, never cleared back to `false`). It flips to `true` and is flushed (file + parent dir via `release.WriteFile`) immediately after the first health check passes and before `InstallApp` returns (before any gateway door ever opens in Task 3).
- Reinstall over retained `ever_finished: true` data (`RemoveApp(delete_data=false)`): same version reuses retained data without emptying; different version is refused with `FailedPrecondition` (`VERSION_MISMATCH`) until Task 4's quiesced updater exists.

**Ports:**

- Add `18000–18999` directly to `internal/apps/ports.go:taken()` (1 line, avoiding a 1,000-element `ServerPorts` slice).
- Allocate loopback `host_port` in `20000–20999` (matching `internal/apps/check_test.go`).
- Build `ServerPorts` by reading `/proc/net/{tcp,tcp6,udp,udp6}` filtering strictly TCP `LISTEN` (`st == 0A`) and bound UDP sockets, plus `release.At("/").Port()` (fallback `80`), `22`, `51820`, and other apps' assigned `host_port`s — excluding this app's own `host_port` and declared `manifest.Ports`.

**Offline `StartApp` verification:**

- Add `catalogue.VerifyStoredRelease(envRaw, manifestRaw, composeRaw, trustedKeys, appID, version)` which verifies the Ed25519 signature *before* parsing `env.Payload`, verifies SHA-256 digests and `ValidateManifest`, and skips `ExpiresAt` / global `MinSequence` so an already-installed app keeps starting on an offline server. `StartApp` also checks `catalogue-seen.json`'s persisted `blocked` map and refuses any version known to be withdrawn.
- **Honest trade-off:** an air-gapped server that never fetches a newer catalogue cannot learn that an already-installed version was later withdrawn. This is an explicit consequence of offline availability.

**Systemd unit changes (`install/units/acasa-hostd.service`):**

- `ReadWritePaths=/var/lib/acasa/hostd -/var/lib/acasa/apps`, and `ExecStartPre=+/bin/mkdir -p -m 700 /var/lib/acasa/apps`, which runs without these limits. So the folder is there also when an older `acasa-updater` upgrades a pre-Task-1 server. **Not `StateDirectory=`:** because of `Group=acasa`, systemd then gave every file of every app to `root:acasa` at each start, and an app with a user of its own lost its data. `TestAppNeighbours` showed it. `acasa-hostd` normalizes ownership to `root:root 0700` at startup; fresh installs also create it in `installer.Install`).
- `CapabilityBoundingSet=CAP_CHOWN CAP_FOWNER CAP_DAC_OVERRIDE` (`CAP_CHOWN` to chown app folders to `root:root` despite `Group=acasa`; `CAP_FOWNER` + `CAP_DAC_OVERRIDE` to remove container-UID-owned files and sticky dirs inside `/var/lib/acasa/apps/<id>`).
- Replace `PrivateNetwork=yes` with `IPAddressDeny=any` + `IPAddressAllow=localhost`, and `RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK`.

**`--fake` mode:**

- `cmd/acasa-hostd` accepts `--apps-dir` (default `/var/lib/acasa/apps`, or `<dir>/apps` in `--fake`) and `--compose` (default sibling `acasa-compose`).
- Under `--fake`, `acasa-hostd` uses an in-memory stub runtime (never touches host Docker) and skips root-only `CheckFolders`.

## Thinnest version

1. Add `tools/compose` (`github.com/docker/compose/v5@v5.8.1`), arch-aware `$(BIN)/acasa-compose` build + `make release` bundling + `check-go-modules` / `check-licenses` + `SYSTEM` updates, and deterministic test catalogue key (`TEST_SITE` only, verified absent in production `make release`).
2. Add `catalogue.VerifyIndexBytes` and `catalogue.VerifyStoredRelease`; add `18000–18999` to `internal/apps/ports.go:taken()`; add `platform.Compose` (stdlib-only) and `internal/apps` Docker Unix-socket client (`Ping`, `DataRoot`, `Containers`), Compose runner, and no-redirect loopback health check.
3. Add `release.Paths.Apps`, installer + updater folder creation, and `acasa-hostd.service` unit updates.
4. Add `InstallApp`, `StartApp`, `StopApp`, `RemoveApp`, `GetApp` to `proto/acasa/hostd/v1/hostd.proto`, regenerate protobufs, and implement `internal/hostd/apps.go` with unit + `-race` tests using a fake runner.
5. Add `test/vm/appctl/main.go` (test-only gRPC helper built in `make vm-test`) and `test/vm/app_lifecycle_test.go` (booting with 2048 MiB RAM, installing the `TEST_SITE` release and `docker.io`, and exercising real Uptime Kuma on Debian 13 and Ubuntu 26.04).

## How it fails

| Failure | What happens | Could it lose data? |
| --- | --- | --- |
| **Power cut during folder creation** | Staged in `/var/lib/acasa/apps/.acasa-new-<id>-<rand>`, flushed, placed with `unix.Renameat2(..., RENAME_NOREPLACE)`. Leftover `.acasa-new-*` directories are cleaned up on startup/retry. | No |
| **Power cut during first `InstallApp` before `ever_finished = true` flush** | Gateway door has never opened yet. Retry sees `ever_finished: false`, runs `down --remove-orphans`, verifies each declared data folder is a real dir (`Lstat`), renames it to `.acasa-empty-<name>-<rand>`, creates a fresh `0755` dir, fsyncs, and calls `os.RemoveAll` (symlink-safe) on the renamed dir before retrying. | No (no user was ever admitted to the app) |
| **Power cut after `ever_finished = true` is flushed** | `app.json` is authoritative and durable before `InstallApp` returns. `ever_finished` is never cleared; existing data is never emptied. | No |
| **Power cut between `app.json` and `apps.json`** | `host_port` is flushed in `apps.json` first; if `apps.json` ever loses an entry for an existing `app.json`, `StartApp`/`InstallApp` lazily re-allocates a port. | No |
| **Power cut during `StopApp` or `RemoveApp`** | Both are idempotent. For `delete_data = true`, `<id>` is renamed to `.acasa-rm-<id>-<rand>` before `RemoveAll`; leftover `.acasa-rm-*` dirs are swept on startup/retry and never mistaken for active apps. | Only when `delete_data = true` was explicitly requested |
| **Full disk** | Pre-flight `statfs` checks both `/var/lib/acasa/apps` (>= 256 MiB free) and Docker's `DockerRootDir` from `GET /info` (>= 1 GiB free), refusing with `ResourceExhausted` (`NO_SPACE`). Mid-write `ENOSPC` cleans temp files and preserves previous atomic files. Mid-pull `ENOSPC` runs `down` and returns a clean error code. | No |
| **Missing image, wrong digest, or offline registry** | `acasa-compose pull` fails within timeout (15m); no containers start; audit records `failed`; returns `FailedPrecondition` (`IMAGE_PULL_FAILED`) with no raw Compose text. | No |
| **Docker stopped or not installed** | `acasa-hostd` starts and serves `GetStatus`/admin RPCs normally. App mutations check `/_ping` and return `Unavailable` (`DOCKER_UNAVAILABLE`). `GetApp` reports `docker_available = false`. | No |
| **Privileged app, host network, Docker socket, bad signature, expired or rolled-back catalogue** | Refused before touching disk or Docker; rate-limited via `recordRefusal`; `apps.Refusal.Text` is never leaked. | No |
| **App folder or ancestor swapped for symlink / wrong owner, or data folder replaced by symlink** | `apps.CheckFolders` runs after folder prep and before every `InstallApp`/`StartApp` and refuses before calling Compose. | No |
| **Health check never passes** | Bounded loopback HTTP check (no redirects, 90s timeout) fails; first install runs `down` and keeps `ever_finished: false`; returns `DeadlineExceeded` (`HEALTH_CHECK_FAILED`). | No |
| **Two requests at once for same app, or concurrent self-update** | Same-app concurrent mutation returns `Aborted` (`BUSY`). Self-update and app mutations mutually exclude each other. | No |

## Done when

In a QEMU virtual machine (2048 MiB RAM) on both Debian 13 and Ubuntu 26.04 with real Docker and a test-key-signed catalogue containing Uptime Kuma (`2.5.13`):

1. `acasa-hostd` starts normally when Docker is stopped; `InstallApp` returns `DOCKER_UNAVAILABLE`.
2. With Docker running, an app requesting `privileged: true` (even when validly signed by the test key) is refused and starts no container.
3. A catalogue with a bad signature or a rolled-back sequence number is refused.
4. `InstallApp` installs and starts Uptime Kuma (`2.5.13`), creates `/var/lib/acasa/apps/uptime-kuma` (`0700 root:root`), and Uptime Kuma answers HTTP `200` on `127.0.0.1:<host_port>/api/entry-page` (and its web port is not reachable on the VM's non-loopback IP).
5. Data written in `/var/lib/acasa/apps/uptime-kuma/data` (plus Uptime Kuma's own SQLite DB) survives `StopApp` (port stops answering) and `StartApp` (answers HTTP `200` again with data intact, using `--pull never`).
6. `RemoveApp(delete_data=false)` removes containers and networks while keeping `/var/lib/acasa/apps/uptime-kuma`.
7. `RemoveApp(delete_data=true)` removes `/var/lib/acasa/apps/uptime-kuma` cleanly, leaving no containers or app files behind.
