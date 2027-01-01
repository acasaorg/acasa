# Build order

Status: Partial · Bootstrap · Risk: Green · Code: none, this is a plan

The steps that lead to the first public release and beyond, and how we know each one is finished.

**Where we are:** the spikes ran, except trying the screens with two people and a real Tailscale network. Step 1 is mostly built. Next comes the [first app](#first-app-one-app-from-start-to-end). Steps 2 to 5 have parts that are written and tested, but a server uses only few of them yet. No step has been declared done, and nothing of step 6 exists except the server's side of [pairing](device-pairing.md).

## Rules

- **[ROADMAP.md](../../ROADMAP.md) decides what comes next.** It splits these steps into tasks, and may take a part of a later step first. This page says when a step is done.
- **One feature at a time.** It goes through every layer, from the screen to the program that does the work, before the next one starts. Fixing what exists comes before adding.
- Each step ends in something the owner uses. Don't start the next one until its "done when" line is true.
- Every open technical risk is tested in step 0, except Btrfs pools, which are tested in step 2.

## What works on a server

A part counts in the last column only after somebody did it on a server or in a virtual machine, with the real programs.

| Feature | Screen | API | Tested code | Works on a server |
| --- | --- | --- | --- | --- |
| Alerts | Yes | Yes | Yes | Not tried there yet |
| Updating acasa | Yes | Yes | Yes | Only with the test key |
| Installing an app | Only saves the setup | Only saves the setup | Only parts: the saved setup, the check of the Compose file, the gateway, and the order of an update. `acasa-hostd` has nothing for apps yet | No |
| Remote access | Yes | Yes | Yes | No |
| Backups | Only the state | Only the state | Only acasa's own data | Only acasa's own data, started by a test |
| Disks | Only looks | Only looks | Only looks | Only looks |
| Files | No | No | Yes | Only `acasa-filed` alone, started by a test |
| Pairing a phone | No | Yes | Yes | No |

## How it works

### Bootstrap: repositories, structure and docs

**Done when:** the repositories exist, their checks pass on a clean clone and every rule of the original plan has a place in the docs.

### Step 0: spikes, throwaway code

1. **One binary and Compose.** Huma, `modernc.org/sqlite` (split pools, WAL and OFD locking), the Moby client and `compose-go` compile into static amd64 and arm64 binaries alongside the bundled Compose v5 binary. Also test whether the Compose v5 Go SDK builds cleanly without dependency bloat. Confirm that Compose runs our resolved file unchanged.
2. **Quiesced rollback.** Upgrade Immich with real sample photos: pull, stop, read-only snapshot, start, break it on purpose, restore. Do it on Btrfs (`snapshot -r`) and on ext4 (local restic). Try to upload a photo during the health check and confirm the gateway refuses it.
3. **Provider-agnostic remote access and Tailscale.** Stand up the remote access gRPC contract and publish one app through Tailscale (`tsnet`), verifying per-app isolation, HTTPS, the permanent user ID from WhoIs, and detection of an existing host Tailscale daemon. Measure memory for 1, 5 and 10 nodes. Write the paper mapping for Pangolin, NetBird and WireGuard.
4. **Root and file boundary.** Non-root `acasad` asks `acasa-hostd` to verify a step-up challenge and install one app. systemd socket activation spawns `acasa-filed` as another Linux user, proxies a `tus` upload with atomic rename, serves a `Range` download, and verifies `os.Root` coverage for all file operations. Upload into a folder on another Btrfs subvolume, and onto a name that already exists. Compare thumbnail speed and memory on 12-megapixel iPhone photos with libvips. The candidates are `gen2brain/h265` for HEIC and `gen2brain/vpx` for WebP, because the `heic` and `webp` libraries chosen first are archived. Try to replace the admin credential from `acasad` without proof, and confirm it is refused.
5. **Three clients from one file.** Generate TypeScript, Kotlin and Swift clients from a sample `openapi.json` with optional fields, empty lists, errors and dates, then compile them. `openapi-generator` still calls its OpenAPI 3.1 support beta, so give Kotlin the most attention. If a generator can't handle 3.1, feed it the 3.0 version that Huma can also write. `@hey-api/openapi-ts` does fail on TypeScript 7, so only that tool already has TypeScript 6. The app itself stays on 7. See [held-back.md](../held-back.md).
6. **Design.** Three clickable screens (home, installing an app, the file manager), tried on a phone and a laptop by two people who don't run servers.

Also confirm that Claude Code, Antigravity and opencode all load the rules and the skills.

**Done when:** each spike has a dated note in `docs/design/`, and the architecture docs it affects are corrected.

### Step 1: core

Three programs and the updater, `acasa-translations` with English and Romanian, accounts, setup code, home screen, command palette, Activity & Health timeline, live metrics, read-only host network view, `acasa doctor` and `acasa diag`, jobs, events, installer, atomic self-update (`VACUUM INTO` plus database rollback), test VMs, checks on our own computer.

**Done when:** one command installs acasa on Debian and Ubuntu VMs, `acasa doctor` reports green, a deliberately broken update with a schema migration rolls back cleanly by itself, even when the new `acasa-hostd` can't start, and `make verify` enforces the limits in [performance.md](performance.md).

### First app: one app from start to end

This comes after step 1 and before step 2. It takes only what one app needs from steps 3 and 4: [Uptime Kuma](https://github.com/acasaorg/acasa-apps/tree/main/apps/uptime-kuma), on the system disk, without a pool. It is one container with data of its own. `acasa-hostd` starts it, the gateway opens it, and the rules in [apps.md](apps.md) hold from the first day: a signed list, the check of the Compose file, and proof by an admin for a changed one.

**Done when:** on a server that stays on, one person installs the app from the store, opens it, updates it, and gets the old version with its data back after a deliberately broken update. Then a wiped server gets acasa and the app with its data back from a backup, using only the recovery key. Removing the app leaves nothing behind that the docs don't name.

### Step 2: storage, files and shares

Disk list and SMART health, format and mount, Btrfs pools as Preview, socket-activated `acasa-filed` with `tus` uploads, `Range` streaming, thumbnails, file manager, SMB.

**Done when:** every storage scenario in [storage.md](storage.md) passes in VMs, and a Mac, a Windows PC and a phone can open an SMB share and stream a video from the web file manager.

### Step 3: apps

The catalogue repository (`acasa-apps`) and its checks, app store, install, quiesced update, rollback, 10 apps.

**Done when:** a bad version of each app rolls back automatically with zero data lost.

### Step 4: backup and restore

**Done when:** a wiped VM returns to its previous state from a restic backup, using only the recovery key. After this step you can put your own data on it.

### Step 5: remote access, alerts and AI operability

The remote access SDK, the deep Tailscale provider with Headscale, then WireGuard, Pangolin and NetBird, network sign-in ("Continue as Maria"), notification channels (email, ntfy, webhook), MCP server, `skills/acasa-troubleshooting`.

**Done when:** someone outside your home opens one shared app over Tailscale, signs in without a password, cannot reach anything else, and an AI assistant can diagnose a simulated fault through MCP and the troubleshooting skill. **First public release.** It doesn't wait for WireGuard, Pangolin and NetBird.

### Step 6: Android companion app

Daily access and drive companion: QR-code pairing with the certificate fingerprint, automatic switching between home network and remote address, optional UnifiedPush alerts, drive and folder browsing, search, media previews (`Range` and thumbnails), background `tus` uploads, Share Sheet ("Save to acasa"), Android `DocumentsProvider` integration, trash, offline pinned files, expiring share links, read-only server and disk health, alerts inbox, and app launcher. Administration stays in the mobile-responsive web interface.

**Done when:** you use the Android app daily for two weeks to browse and upload your drive data, check server health and launch apps, both at home and away.

### Step 7: stable remote access contract, single sign-on for apps, and the iOS companion app

Release the contract as stable `remote_access.v1`, once Pangolin runs on it. Then acasa as an OIDC sign-in provider for catalogue apps, and the native iOS companion app (with an iOS File Provider Extension).

**Done when:** a family member signs in to Immich with their acasa account, at least one non-Tailscale remote provider runs cleanly on `remote_access.v1`, and the iOS app matches the Android companion.

## When it fails

If a "done when" line can't be reached, the step stays open and the doc it depends on is corrected first. The next step doesn't start.

## Why this way

No plan can be 100% right before anything has run. So the open technical risks are tested first, with throwaway code. No alternative was recorded.

**One app comes before storage,** decided by the owner on 1 January 2027. The first plan had disks, files and shares first. But many parts were written and tested without ever meeting each other, and one app joins most of them: the store, `acasa-hostd`, Docker, the gateway, rollback and backup. It needs no pool.

## Tests

Each "done when" line is the test.

## Not yet

Everything that the "done when" lines above ask for.
