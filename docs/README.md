# Docs

For people and agents who change the code. Guides for people who *use* acasa will be in `acasa-website`.

## How these docs work

| Place | What it holds |
| --- | --- |
| `architecture/` | **The truth about the present.** How each part works now, one file per subsystem. Changed first, together with the code. It never tells the history |
| `design/` | **Thinking before building.** Dated proposals and test results, such as `2026-12-28-app-rollback.md`. A note states the problem, the options and the decision. When it ships, its result moves into `architecture/`, and the note gets a line saying where. Afterwards it is not edited. When something else replaces what it describes, the note is removed. Appears with the first note |
| `<area>-api.md` | One file per API area, for app and plugin developers. Written with the feature, never in advance |

- A doc lives in the repository that owns the behaviour. Other repositories link to it and never copy it.
- Write each fact in one place and link to it from others.
- Agents' task lists and working notes stay out of the repository. The one plan is [ROADMAP.md](../ROADMAP.md): what comes now, and why in that order.
- Keep each file under about 1,500 words, and split it by topic when it grows. Silo's backup doc has 27,000 words, which fills much of an agent's memory before it starts working.
- `AGENTS.md` holds rules and links, and explanations belong here. It has at most 1,200 words, which a test checks. Move something out before it grows further.

Every architecture doc starts with a status line, such as `Status: Planned · Step 3 · Risk: Red · Code: internal/apps`, because many describe things that don't exist yet:

| Status | Meaning |
| --- | --- |
| `Planned` | Decided, not built. Don't assume that any code exists |
| `Partial` | Some of it works. The doc says exactly which parts |
| `Shipped` | Describes the current code, with real file paths |

Then one paragraph says what the part does and for whom, and these sections follow:

| Section | What it holds |
| --- | --- |
| Rules | What must always be true. Breaking one is a bug |
| How it works | The flow, with file paths once they exist |
| When it fails | Each failure, what the user sees, how it recovers |
| Why this way | The decision and the main alternative that was rejected |
| Tests | Which tests protect the rules |
| Not yet | Known gaps, with issue numbers |

## Scope and plans

| Doc | What it covers |
| --- | --- |
| [Version 1 scope](architecture/v1-scope.md) | What acasa is for, the decisions, what waits, and the open risks |
| [Build order](architecture/build-order.md) | The steps, the six spikes, and when each one is done |
| [Stack](architecture/stack.md) | What acasa is built with, why, how sure we are, and how it stays current |
| [Non-goals](non-goals.md) | What acasa will never do, and why |
| [Held back](held-back.md) | Versions that are not the latest, and why |

## Server

| Doc | What it covers |
| --- | --- |
| [Overview](architecture/overview.md) | The programs, what each may do, and where every service lives. Read this first |
| [Root boundary](architecture/root-boundary.md) | What keeps the network-facing part away from root |
| [Database](architecture/database.md) | SQLite rules, migrations and safe copies |
| [API contract](architecture/api-contract.md) | One file that the web, Android and iOS clients come from |
| [HTTPS](architecture/https.md) | When acasa is encrypted, and what the user is told |
| [Installer](architecture/installer.md) | Supported systems, folders, and the rules for a future ISO |
| [Self-update](architecture/self-update.md) | How acasa replaces itself and rolls back |
| [Diagnostics](architecture/diagnostics.md) | `acasa doctor`, `acasa diag`, metrics and the network view |
| [Activity & Health](architecture/activity.md) | The timeline of what the server did |
| [Notifications](architecture/notifications.md) | Alerts without a server of ours in between |

## People

| Doc | What it covers |
| --- | --- |
| [Accounts](architecture/accounts.md) | Signing in, roles, and the Linux users behind them |
| [Network identity](architecture/network-identity.md) | "Continue as Maria", through a remote access provider |
| [Device pairing](architecture/device-pairing.md) | Connecting a phone with a QR code |

## Data

| Doc | What it covers |
| --- | --- |
| [Storage](architecture/storage.md) | Disks, pools, and why every change is a plan first |
| [Files](architecture/files.md) | Uploads, streaming, trash and thumbnails, as the right Linux user |
| [Shares](architecture/shares.md) | Samba, Time Machine and discovery |
| [Backups](architecture/backups.md) | Encrypted copies, and proving that they can be restored |

## Apps and extensions

| Doc | What it covers |
| --- | --- |
| [Apps](architecture/apps.md) | Installing from the catalogue, and the gateway |
| [App updates](architecture/app-updates.md) | Updating with a way back for code and data |
| [Remote access](architecture/remote-access.md) | One contract for every provider, Tailscale first |
| [Plugins](architecture/plugins.md) | What a plugin is and how far it is trusted |
| [MCP server](architecture/mcp.md) | What an AI assistant may do on a server |

## Web interface

| Doc | What it covers |
| --- | --- |
| [Design system](architecture/design-system.md) | The idea behind every screen, and the rules that follow from it |
| [Performance](architecture/performance.md) | Speed limits and how to stay inside them |
| [Texts and languages](architecture/i18n.md) | How `acasa` uses the shared translations |

## Working on acasa

| Doc | What it covers |
| --- | --- |
| [Building with AI](architecture/ai-development.md) | From idea to code with Claude Code, Antigravity and opencode |
| [Pull requests](architecture/pull-requests.md) | Risk levels, checks and who reviews what |
| [Testing](architecture/testing.md) | Test levels, and what acasa must survive |
| [Verification guide](architecture/verification-guide.md) | Per-area scenarios to prove a change works on real programs |
| [Releases](architecture/releases.md) | Channels, the list of versions, and why our GitHub is trusted |
| [What is new](news/README.md) | The texts that people read before an update |
| [Reused code](architecture/reused-code.md) | What we learn from Silo and ReCasaOS, and under which licence |

## Design notes

| Note | What it decided |
| --- | --- |
| [Decisions for the next steps](design/2026-12-27-decisions-for-the-next-steps.md) | **Read this first.** The answer to every open question of the notes below, and what only the owner decides |
| [Accounts, setup and sign-in](design/2026-12-24-accounts-and-sign-in.md) | Tables, sessions, slowing down wrong passwords, and how `acasad` follows `acasa-hostd` |
| [Access grants and Linux users](design/2026-12-24-access-and-linux-users.md) | Rights to folders, and a Linux user for each person with an ID that is never given twice |
| [Authenticator codes and API tokens](design/2026-12-24-totp-and-api-tokens.md) | Pure-stdlib RFC 6238 TOTP with replay/rate-limit defenses, hashed recovery codes, and scoped API tokens |
| [Admin proof and audit log](design/2026-12-24-admin-proof.md) | The first requests of `acasa-hostd`, its files, and what they mean after a crash |
| [App catalogue verification and rollout](design/2026-12-24-app-catalogue.md) | Signed catalogue envelopes, `acasa-apps` manifest validation, bad-version blocklists, and rollout waves |
| [App update and rollback](design/2026-12-24-app-update-and-rollback.md) | Immich to a new major version and back, on Btrfs and ext4, and why ext4 copies twice |
| [File worker](design/2026-12-24-file-worker.md) | What `acasa-filed` accepts and answers, and why nothing it does can replace a file |
| [Files as each person, and root only with proof](design/2026-12-24-files-and-proof.md) | A staging folder per person, our own upload store, how a proof is tied to a plan, and the thumbnail libraries |
| [Installation](design/2026-12-24-installation.md) | Where every file lives and who owns it, the order of the steps, and whom the first installation trusts |
| [One line to install, on any distribution](design/2026-12-28-install-on-any-distribution.md) | What a server needs instead of a certain name, SELinux and firewalls, and why the script is short |
| [Self-update](design/2026-12-24-self-update.md) | The journal, the order of the steps forwards and back, and what happens after a power cut in each |
| [Backup and restore of acasa itself](design/2026-12-25-backup-and-restore.md) | What one backup holds, the recovery key, why admin credentials stay out, and how a restore can go back |
| [Three clients from one file](design/2026-12-24-three-clients-one-file.md) | How answers are written so that an installed app keeps working with a newer server |
| [One binary and Compose](design/2026-12-24-one-binary-and-compose.md) | Static builds, the Compose binary instead of its SDK, and how a checked file stays the same |
| [Remote access contract](design/2026-12-24-remote-access-contract.md) | One contract that also fits Pangolin, NetBird and WireGuard |
| [More remote access providers](design/2026-12-24-more-remote-access-providers.md) | Tailscale Services, Headscale, WireGuard, Pangolin and NetBird: what each can publish, who it says is calling, and six dangers |
| [Disk health and formatting](design/2026-12-25-disk-health-and-formatting.md) | Proposed: SMART through `acasa-hostd`, formatting one disk with proof, and why a disk of a ZFS pool is never offered |
| [Device pairing and server certificate](design/2026-12-24-device-pairing.md) | Pinned self-signed TLS certificate, short-lived QR codes, and per-device tokens |
| [Passkeys and plan-bound admin step-up](design/2026-12-24-passkeys-and-plan-signing.md) | Stdlib ES256/EdDSA WebAuthn assertion verifier, per-address HTTPS origin binding, and plan-digest-bound step-up challenges |
| [Secrets of an app](design/2026-12-25-app-secrets.md) | Proposed: passwords that `acasa-hostd` makes and keeps next to the data they open, and a first start that survives a power cut |
| [The address of an app](design/2026-12-25-app-address.md) | Proposed: one main address for each app, and a gateway that refuses names it doesn't know |
| [Names and cookies of apps](design/2026-12-25-app-names-and-cookies.md) | Proposed: sealed cookies before the first app, names for each app later, and what that means at home, with a domain and with Tailscale |
| [The safety check of apps](design/2026-12-25-app-safety-check.md) | Which values a Compose file may have, one list of test files for the server and the catalogue, and a recommendation for each change of issue 57 |
| [Finding updates of acasa](design/2026-12-25-finding-updates.md) | How a server learns about a new version, and how an admin starts it in the web interface |
| [Apps without a browser](design/2026-12-25-apps-without-a-browser.md) | Proposed: how phone and TV apps, public pages and webhooks reach an app behind the gateway |
| [Alerts from `acasa doctor`](design/2026-12-26-alerts-from-doctor.md) | Which `doctor` checks raise background alerts in `acasad`, cadence, hysteresis and zero-migration restart state |
| [Storage: Btrfs, ext4, mergerfs and SnapRAID](design/2026-12-26-storage-ext4-mergerfs-snapraid.md) | Proposed: single-disk ext4/Btrfs, `mergerfs` media/file pools, scheduled SnapRAID parity/scrub, and why `acasa-os` stays on Debian |
| [Storage that grows from one disk to a pool](design/2027-01-02-seamless-storage.md) | Agreed: protected or full capacity, disks of any size, combining, Btrfs as the one default, and what the first formatted disk must get right so it can grow |
| [Running curated apps in acasa-hostd](design/2027-01-02-hostd-app-lifecycle.md) | Agreed: typed app lifecycle RPCs in `acasa-hostd`, bundled Compose v5, file layout and failure recovery |
| [The store really runs an app](design/2027-01-02-store-runs-apps.md) | Agreed: signed files from the website, `ListApps` as the only truth, jobs for install, start, stop and remove, and no editors in v1.0 |
| [An app opens, and goes without leaving anything](design/2027-01-02-app-opens-and-goes.md) | Agreed: the store tells the gateway about each app, and deleting data needs the password of an admin, checked by `acasa-hostd` |
| [An app updates, and comes back when that fails](design/2027-01-02-app-updates.md) | Agreed: `acasa-hostd` runs the steps with a journal, a plain copy of the app's folder is the way back, and only the button starts an update |
| [The way back from a restore](design/2027-01-02-restore-in-the-updater.md) | Agreed: the updater swaps the data of acasa with a journal, so that a power cut or a failed check brings the old data back |
| [Apps in the backup, and back on an empty machine](design/2027-01-02-backup-with-apps.md) | Agreed, not built: one tar file for each app, packed by `acasa-hostd` while the app is stopped, and apps that are expected before the restored database is used |
| [The first private release](design/2027-01-02-first-private-release.md) | Decided by the owner: no signing keys, our GitHub is trusted. Proposed: a small program without rights that loads the lists, so that `acasad` can't invent one |
| [Opening acasa from outside](design/2027-01-02-first-remote-access.md) | Proposed, waits for the owner: Tailscale or Headscale as a part of the release, one node for acasa and all apps, and the password of an admin for each network |
| [HTTPS and TLS listeners in `acasad`](design/2026-12-29-https-and-tls.md) | Plain HTTP on day one, CertMagic ACME for custom domains, separate mobile-TLS pairing listener and setup warnings |
| [MCP server wiring, persistence and live tools](design/2026-12-29-mcp-server-wiring.md) | SQLite token persistence (`0008_mcp.sql`), live read-only diagnostic tools, `/mcp` mounting and admin API/UI |
| [Shares, Samba and discovery wiring](design/2026-12-29-shares-and-samba.md) | Typed `acasa-hostd` RPCs for managed Samba/Avahi config, password sync, reloads and share management UI |
| [Remote access supervision, gateway wiring and network sign-in](design/2026-12-29-remote-access-wiring-and-sign-in.md) | `acasa-plugin@<id>` supervision, gateway `IdentifyPeer` + "Continue as …" wiring, declarative settings UI and live Pangolin/Newt |
| [Feature map](design/2026-12-30-feature-map.md) | What acasa builds, what waits and what stays out, compared with other systems, and the rules for changelogs and Compose files of one's own |
| [Guided onboarding and sign-in experience](design/2026-12-30-onboarding-flow.md) | Three steps: claim the server, what HTTPS means here, and the addresses of the server with next steps. Also signing in |
| [App catalogue, multi-file Compose, `.env` and safe auto-updater](design/2026-12-30-app-catalogue-compose-and-updater.md) | Community `acasa-apps` catalogue, version changelog timeline, `curated`/`override`/`custom` Compose, admin-visible `.env`, OCI digest checker and backup integration |
