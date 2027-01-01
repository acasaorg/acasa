# App Catalogue, Multi-File Compose, `.env` Management, Safe Auto-Updater and Backup

Status: agreed, only the store and its saved setups are built · 30 December 2026 · Risk: Red · Architecture: [apps.md](../architecture/apps.md), [app-updates.md](../architecture/app-updates.md), [backups.md](../architecture/backups.md)

Defines the full lifecycle of apps on an `acasa` server: community-maintained templates in `acasa-apps`, versioned changelog timelines, multi-file Docker Compose editing, admin-visible `.env` management, built-in safe container updates, and unified backup/restore.

## Rules

- **Root boundary stays intact.** `acasad` never talks to Docker and never writes app runtime files directly. Every install, config edit, Compose merge, update and rollback executes through typed `acasa-hostd` RPCs.
- **Only admins install or configure apps.** Household members access only their own files, Samba shares, and apps granted to them. Admin `.env` values are directly visible and editable to admins in the UI, stored `0600` on disk, and excluded from member endpoints and diagnostic bundles.
- **Breaking updates never apply silently.** Whenever an update (or an intermediate version in a multi-version jump) is marked `breaking: true` or carries a required human action in `maintainerNote`, automatic updates pause and raise an alert until an admin confirms.
- **No blind Watchtower-style restarts.** Every update — curated or custom — snapshots `<app-folder>` before recreating containers, verifies health behind a closed gateway door, and rolls back code, `.env`, and data together on failure.

## 1. Community Catalogue (`acasa-apps`) and Version Changelogs

Each app folder under `acasa-apps/apps/<id>/` contains:

- `app.yaml`: metadata (`id`, `name`, `description`, `about`, `category`, `developer`, `maintainers`, `source`, `version`, `minimumAcasaVersion`, `web`, `ports`, `healthCheck`, `data`, `gpu`, `minimumMemoryMB`, `networkIdentity`, `envDefaults`, `autoSecrets`, `exceptions`).
- `compose.yaml`: maintained multi-arch (`amd64` + `arm64`) Compose file with digest-pinned images.
- `changelog.yaml`: newest-first list of release entries:
  - `version`, `date`, `githubReleaseTag`, `securityFix`, `breaking`, `maintainerNote`, `upstreamSummary`.
- `icon.svg`: sanitized vector icon checked by `tools/icon.ts`.
- Optional `hooks.yaml` (pre-backup dump hook) and `screenshots/`.

Upstream GitHub release summaries are pulled into `changelog.yaml` at catalogue build time and shipped inside the signed catalogue bundle (`index.json`), avoiding GitHub API rate limits on user servers, working offline, and keeping telemetry at zero. Direct links to `<source>/releases/tag/<githubReleaseTag>` appear beside each timeline entry.

## 2. Multi-File Compose and `.env` Layout on Disk

Every installed app (curated, overridden, or standalone custom) uses one uniform root-owned (`0700`) folder under `/var/lib/acasa/apps/<id>/` (a Btrfs subvolume on Btrfs disks):

```text
/var/lib/acasa/apps/<id>/
  .acasa/
    app.json                # id, source ("catalogue"|"custom"), version, mode ("curated"|"override"|"custom"),
                            # composeFiles, autoUpdate ("safe"|"security"|"manual"), githubRepo
    .env                    # admin-visible & editable KEY=VALUE file (0600)
    compose.yaml            # maintained template (or custom base Compose)
    compose.override.yaml   # optional admin override layered on top of compose.yaml
    compose.<extra>.yaml    # optional additional Compose fragments
    compose.resolved.yaml   # merged, validated file passed by acasa-hostd to Docker Compose
    catalogue/<version>/    # immutable signed copy for offline rollback
  <data-folders>/           # mounted as ${APP_DATA}/<folder>; containers never see .acasa/
```

Three Compose modes:

| Mode | Behaviour | Updates |
| --- | --- | --- |
| `curated` | Maintained `compose.yaml` + admin `.env` | Eligible for automatic safe updates and quiesced rollback |
| `override` | Maintained `compose.yaml` + admin `compose.override.yaml` (and extra files) merged by `compose-go` | Catalogue updates pause for diff review instead of overwriting overrides; 1-click update keeps override files |
| `custom` | Admin-edited `compose.yaml` or standalone "+ Custom App" | Checked by built-in OCI registry digest checker; manual by default with opt-in auto-update |

The **"+ Custom App"** UI includes a friendly callout inviting admins to submit a pull request to `acasaorg/acasa-apps` so other users get 1-click install and tested updates.

Saving custom Compose files produces a **Capability Diff** (flagging host network, privileged mode, Docker socket, extra mounts, or raw ports) and requires admin step-up confirmation. On first install, `autoSecrets` declared in `app.yaml` are generated once by `acasa-hostd` and persisted into `.acasa/.env`. Reserved runtime variables (`APP_DATA`, `APP_URL`, `ACASA_*`, `DOCKER_*`, `COMPOSE_*`) remain protected.

## 3. Built-In Safe Auto-Updater and OCI Digest Checker

- **Curated apps:** `acasad` refreshes the signed catalogue daily (or on demand) and checks staged rollout waves and bad-version blocklists.
- **Custom apps:** `acasad` runs a lightweight OCI Registry `HEAD /v2/<repo>/manifests/<tag>` digest check daily (or on demand) to detect newer images without Watchtower.
- **Per-app policy** (`safe` | `security` | `manual`) plus a server-wide quiet maintenance window (default `03:00–05:00` local time):
  - `safe`: auto-applies non-breaking curated updates during the maintenance window when disk space is healthy; alerts and waits when `breaking: true`, a `maintainerNote` asks for action, or permissions expand.
  - `security`: auto-applies only non-breaking `securityFix: true` updates.
  - `manual`: notifies in the App Store and Alert Inbox; admin clicks Update.
- Every update runs the journaled pipeline in [app-updates.md](../architecture/app-updates.md): pull while running → close gateway door → quiesce → snapshot `<app-folder>` (data + `.env` + Compose together) → start & health-check → commit or auto-rollback, keeping rollback points and old image digests for 7 days before automatic pruning.

## 4. Backup, Restore and Portable Config Export / Import

Because `.acasa/.env`, `.acasa/compose*.yaml`, `.acasa/app.json`, and app state folders live together in `/var/lib/acasa/apps/<id>/`:

- Encrypted restic server backups (`internal/backup`) automatically capture every app's `.env`, Compose files, and state folders (running `hooks.yaml` dumps first when defined).
- Full server restore brings back `acasa.db` and every app folder, pulls pinned digests, restores gateway bindings, and restarts apps with zero manual `.env` re-entry.
- Admins can also export a portable **App Config Bundle** (`app.json`, `.env`, `compose*.yaml` for one or all apps) and import it onto a new server.
