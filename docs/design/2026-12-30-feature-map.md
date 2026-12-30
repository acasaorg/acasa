# Feature Map for acasa

Status: Agreed · 30 December 2026 · Risk: Green

A clear comparison of **another home-server system** (called “the other system” below) and **ReCasaOS** (`ReCasaOS/CasaOS`) against `acasa`, defining what `acasa` builds modernly and efficiently, what waits past v1, and what stays a non-goal.

## Rules

- **Clean-room AGPL-3.0-or-later only.** The other system is licensed under PolyForm Noncommercial. Never copy code, styles, icons or assets from that system; only study user-experience concepts and implement clean-room equivalents. See [reused-code.md](../architecture/reused-code.md).
- **Root boundary stays intact.** Even when an admin customizes a Docker Compose file, execution stays inside `acasa-hostd` with step-up verification, never by giving `acasad` the Docker socket. See [root-boundary.md](../architecture/root-boundary.md).
- **Zero telemetry.** Fetching upstream GitHub release notes or catalogue metadata never identifies the user or reports usage.

## Feature comparison and decisions

| Area | The other system | ReCasaOS | Decision for acasa |
| --- | --- | --- | --- |
| **Interface** | App launcher, search, light and dark | Dashboard with widgets, light and dark | **Own design:** a calm home page with the apps, a sidebar with names and a search on `⌘K` / `Ctrl+K`, light and dark. See [design-system.md](../architecture/design-system.md) |
| **Home page & live numbers** | App grid and live usage (processor, memory, storage, GPU) | Widgets for processor, memory, storage by disk, network, backups and GPU | **Adopt:** the apps in front, with live processor, memory, storage, network, backups and server addresses. Each person chooses what is shown |
| **Server & account settings** | One place for all settings | Settings panel and dashboard preferences | **Adopt on the server:** one settings page. Settings of the server (admins) and of each person (home page, light or dark) are in SQLite, so every device sees the same |
| **Onboarding** | Browser wizard at its local address (account, password, second factor) | Browser wizard at the server's IP (admin account) | **Adopt & improve:** claim with the setup code, what HTTPS means here, and the server's addresses with next steps. See [2026-12-30-onboarding-flow.md](2026-12-30-onboarding-flow.md) |
| **App Store & versions** | Curated store, transparent permission cards, independent updates, community stores | Curated store + custom Compose & `.env` editor, logs, terminal | **Adopt both safe defaults & power-user override:** Curated versioned maintained Docker Compose apps with transparent permission cards and automatic tested rollback; admins may also **opt into customizing an app's Compose file** (step-up verified, with a clear warning that custom Compose overrides curated rollback guarantees). Display **upstream GitHub release notes and changelogs** directly in the install and update UI |
| **Storage, files & shares** | Unified pool + FailSafe, Files app | Pools, ext4/Btrfs/mergerfs/SnapRAID, Files with trash, authenticated SMB | **Adopt:** Plan→Confirm→Apply storage management (ext4, Btrfs, mergerfs, SnapRAID), virtualized web file manager (`acasa-filed`), authenticated SMB & Time Machine shares |
| **Backups** | Automated app/photo backups | Encrypted backups + Home backup widget | **Adopt:** Verified restic backups (`internal/backup`) with a live **Backups widget** on Home and dedicated Backups & Restore UI |
| **Remote access** | Gateway auth + Tailscale/Tor apps | Self-hosted Headscale relay (`ReCasaOS-Relay`) | **Adopt (acasa advantage):** Provider-agnostic gRPC contract shipping with Tailscale, Headscale, WireGuard, Pangolin and NetBird, unified **Server Addresses** widget, and "Continue as…" network identity |
| **GPU live telemetry** | NVIDIA/AMD/Intel/eGPU live usage | GPU widget (VRAM, temp, power, container list) | **Phase 2 / v1.1:** Read-only DRM/sysfs GPU telemetry in `internal/metrics` and an optional Home GPU widget (hidden when no GPU is present) |
| **Operability & AI** | Minimal UI logs | `ReCasaOS-MCP`, `ReCasaOS-VulnScan` | **Ship MCP & doctor now:** `acasa doctor`, `acasa diag`, Activity & Health timeline, Alerts, and `/mcp` server; evaluate optional read-only image vulnerability badges post-v1 |
| **Built-in photo server/editor** | Built-in photo backup | App store | **Non-goal:** No built-in photo server or photo editor in `acasa`; install Immich from the App Store |
| **Virtual machines (`Virt`)** | None | Optional `CasaOS-VirtManagement` | **Post-v1:** Keep v1 focused on reliable apps, files, storage, backups and remote access |
| **Multi-server (`Fleet`)** | None | Mesh fleet management | **Post-v1:** Single-server SQLite design stays clean in v1 |

## Upstream App Changelogs & Optional Custom Compose

### Versioned apps with GitHub changelogs
- Every catalogue app entry records its upstream GitHub repository (`owner/repo`) and version-to-release tag mapping in `app.yaml` / the signed catalogue index.
- The catalogue build pipeline can bundle sanitized release notes per version (works completely offline and avoids GitHub API rate limits), while the server may optionally fetch the latest release notes for the selected tag directly from the GitHub Releases API when online, caching them in SQLite with strict timeouts and plain-markdown rendering (no raw HTML injection).
- Before installing or updating an app, the UI displays:
  1. Available version(s) and what changed (changelog / release notes from GitHub).
  2. Requested permissions, mounted shared folders, ports and optional GPU access.
  3. Whether automatic tested rollback applies (always on for unmodified curated versions).

### Customizing a premade Compose file
- By default, every app runs the signed, maintained Compose file from `acasa-apps` and receives tested updates with automatic rollback.
- An admin can click **Customize Compose** on an app to edit its Compose YAML directly (switching the app into `custom_compose` mode):
  - Saving a custom Compose file requires admin step-up proof in `acasa-hostd`.
  - `acasa-hostd` still validates YAML structure, prevents writing outside the app's root-owned folder, and surfaces explicit warnings for any elevated capability (such as host networking or extra devices).
  - The UI marks the app as *Customized* and explains that automatic curated updates are paused until the admin updates the custom file or resets to the maintained catalogue version.

## Why this way

Users want the polish of the other system and the flexible home dashboard and Compose freedom of ReCasaOS without giving up `acasa`'s safety: a strict root boundary, verified restores, tested rollback by default, and provider-agnostic remote access. Keeping built-in photos, VMs and multi-server fleets out of v1 preserves focus and maintainability.
