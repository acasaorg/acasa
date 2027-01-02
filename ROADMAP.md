# Roadmap

What we build next, in which order, and why. Every coding agent reads this before it starts something. Only the owner changes the order.

- **This file** says what comes now and why.
- [Build order](docs/architecture/build-order.md) says what really works and when each step is done.
- [Version 1 scope](docs/architecture/v1-scope.md) and [non-goals](docs/non-goals.md) say what we don't build.

## Now

**Task 4: quiesced app update and automatic rollback.** Stage: design.

| | |
| --- | --- |
| **Goal** | An admin updates an installed app from the store; `acasa-hostd` pulls the new image, closes the gateway door, snapshots the app's data, starts the new version, runs the health check, and automatically rolls back both code and data if the new version fails — surviving power cuts at every step |
| **Write first** | A dated note in `docs/design/`: how `acasad`, `acasa-hostd` and `internal/updates/appupdate` wire together, how Btrfs snapshots vs ext4 restic backups are chosen, and how power cuts recover |
| **Read** | [app-updates.md](docs/architecture/app-updates.md), [apps.md](docs/architecture/apps.md), [root-boundary.md](docs/architecture/root-boundary.md), then `internal/updates/appupdate`, `internal/hostd/apps.go`, `internal/appstore/runner.go` and `internal/gateway` |
| **Leave alone** | Full server backups (Task 5), real release signing key (Task 6), and remote access providers (Task 7) |
| **Risk** | Red (stops running apps, snapshots and restores user data, and changes `acasa-hostd`) |
| **Done when** | In a VM with real Docker (on ext4 and Btrfs), updating Uptime Kuma succeeds with data kept, a deliberately broken update automatically restores the previous version and data while rejecting writes during the health check, and `make e2e` passes with `--fake` |

## Every feature goes this way

**First the design, then the code. No exceptions, also not for small features.** A wrong idea costs one page to correct on paper, and weeks once code, tests and other features depend on it. Agents also follow what is written, so a clear design saves the tokens they would spend on searching and guessing.

1. **Design.** Write the note with the skill `plan-feature`: the goal, what is out of scope, the options and why this one, how it fits the architecture, how it looks if it has a screen, how it fails, and how we see that it works. A small feature needs half a page.
2. **Several agents check the idea,** before any code. None of them wrote the note, and they don't see each other's answers. At least two different models take part, because one model repeats its own mistakes.
   - **Is it a smart choice?** Do we need it now? Is there a simpler way, or something we already have?
   - **How does it break?** Lost data, rights, power cuts, two people at once.
   - **Does it fit?** Does the note match the real code, the architecture and the other docs? For a feature that isn't red, this agent can answer the second question too.
3. **The owner decides,** after reading the note and what the agents found. Only then does code start.
4. **Architecture doc.** The rules of the new part go into `docs/architecture/`, marked as planned.
5. **Build the thinnest version** that goes through every layer, in small commits. The doc changes with the code.
6. **Another agent checks the code,** with the skill `review-change`. It didn't write it.
7. **Prove it** with the skill `finish-feature`, update the table in [build-order.md](docs/architecture/build-order.md), and set the next task here.

## Don't waste work

- **One task at a time.** Work only on what is under "Now".
- **Read what the task names.** Search further only when something is missing there.
- **Test once.** `make check-changed` while working, `make check` once before a push. Slow tests run only when the task needs them. Repeat a test only if it has already failed by chance, and at most ten times.
- **One round of checking.** A second round only if the first found something serious.
- **Found another problem?** Write one line under "Found on the way" and go on. Fix it now only if it blocks the task or loses data.
- **Two failed attempts?** Stop, and tell the owner what was tried.

## The order, and why

The rule behind it: **first what everything else depends on, then what could lose data, then daily use, then comfort.** Many parts of acasa are written but have never met. Each task joins some of them, and the next one relies on that.

### Phase 1: Core app vertical slice (private alpha)

| # | Task | Why we need it | Why at this place |
| --- | --- | --- | --- |
| 1 | `acasa-hostd` starts and stops one app (Uptime Kuma) | Apps are why people install acasa, and none runs today | The store, gateway, updates and backups of apps all need a running app. It is also the largest unknown |
| 2 | "Install" in the store runs it (curated-only; hide unwired custom Compose) | Today the button only saves a setup, and unwired Compose editing breaks "show only what exists" | Needs 1. The signed list and Compose safety check must work before anybody can press Install |
| 3 | Open the app through the gateway, and remove it cleanly | An app that only runs is of no use. What is left behind fills the disk | Needs 2. The gateway is written, and meets its first real app with sealed cookies and Host checks |
| 4 | Quiesced app update and automatic rollback | Tested updates with code and data rollback are acasa's first promise | Needs a running app with data. Before backups, because both save app data and rollback is the smaller case |
| 5 | Backup and restore acasa and app data on an empty machine | Without proven recovery from the recovery key alone, nobody should put real data on acasa | Needs 4. Before real daily use, because afterwards the data is real |

### Phase 2: Owner daily driver (0.1 private release)

| # | Task | Why we need it | Why at this place |
| --- | --- | --- | --- |
| 6 | Real signing key, first private release, and a spare PC that stays on | Only daily use on real hardware shows what VMs and `--fake` miss | Needs 1 to 5, otherwise there is nothing real to use |
| 7 | Live remote access with Tailscale and Headscale client | Daily dogfooding needs access away from home, using the shared `providers/tailscale` binary (Tailscale or an existing Headscale server) | Right after 6 so the spare PC is reachable away from home during daily use |
| 8 | Multi-container curated apps (~10 tested apps: Vaultwarden, Jellyfin, Immich, etc.) | Single-container Uptime Kuma does not prove databases, generated secrets or shared folders | Needs 1 to 7 proven first; validates the store for real home-server stacks |
| 8b | Compose apps of one's own, and changes to the Compose file and `.env` of a catalogue app | People can run what our store doesn't have, and try an app before they bring it to the catalogue | Needs 8, because it is the same work without our signature. The safety check stays, an admin proves who they are, and such an app gets no tested updates |

### Phase 3: Data, multi-person security and HTTPS (beta)

| # | Task | Why we need it | Why at this place |
| --- | --- | --- | --- |
| 9 | Per-person Linux users, folder rights, and Web Files (`acasa-filed`) | The second core reason to install acasa: private and shared files in the browser | After backups (5) and multi-container apps (8), because personal files are irreplaceable |
| 10 | Single-disk storage (SMART health, ext4/Btrfs format and mount) and Samba shares | Adds usable extra disks safely and opens folders to Mac, Windows and phones over LAN | After backups (5) and Linux users/files (9). What it writes to a disk must let that disk grow into a pool later, so a throwaway test of 10b in a VM comes first. See [the design](docs/design/2027-01-02-seamless-storage.md) |
| 10b | Storage with several disks of any size: protected or full capacity, switch between them, add, replace and take out a disk | The choice that people know from other home servers, without having to buy equal disks | Needs 10 and proven backups (5). Labelled "Preview" until the test on a PC with three disks has passed |
| 10c | Move an app or folder to another storage, and combine two storages | Nobody plans their disks right the first time | Needs 10b. Moving is built first, because combining is made of it |
| 10d | Snapshots with "Previous versions", encryption, and the media library (`mergerfs` and `SnapRAID`) | What people with more experience expect | Last, because each is useless without 10b, and the media library is a second technology to look after |
| 11 | HTTPS (CertMagic ACME and mobile-TLS pairing), self-hosted Headscale/Headplane stack, TOTP 2FA, Passkeys (`go-webauthn`), and live MCP admin UI | Safe multi-person servers, public HTTPS for self-hosted Headscale, browser passkeys, phone pairing and AI-assisted diagnostics | Needs running apps, files and disks so MCP diagnoses real faults and HTTPS unlocks self-hosted Headscale and passkeys |
| 11b | Live remote access with WireGuard, Pangolin and NetBird, one after the other, and a stable `remote_access.v1` | Access from outside without Tailscale, and a contract that others can write providers for | Needs 7, which proves the contract, and 11 for public addresses. The code is written but has never run on a server. NetBird's libraries need their security fixes first |
| 11c | Single sign-on: acasa signs people in to catalogue apps (OpenID Connect) | One account for the family instead of one for each app | Needs HTTPS (11) and several real apps (8) |

### Phase 4: Public v1.0 release

| # | Task | Why we need it | Why at this place |
| --- | --- | --- | --- |
| 12 | Android companion app (QR pairing, auto home/remote switch, files, uploads, health, alerts, app launcher) | Daily phone access and drive companion; **public v1.0 release** after two weeks of daily use | Needs files (9), remote access (7), mobile-TLS pairing (11) and an API that no longer changes much |

## Not now, and why

Frozen until public v1.0 ships. Code that exists for these stays, but nobody extends it. Only security problems in something that runs are fixed.

| What | Why it waits |
| --- | --- |
| Native iOS companion app | After Android has been used daily. Two native apps at once double every mistake |
| UI redesigns (floating dock, extra glass, theme rewrites) | The current Material 3 grey-and-pink sidebar and top-bar UI in [design-system.md](docs/architecture/design-system.md) is locked as acasa's official design |

## Found on the way

One line each. The owner decides when they come up.

- NetBird's libraries have known security problems. Nothing starts that provider. Update them before it is used, because `checks.sh` fails until then.
- A backup holds `acasa.db`, but neither `gateway-seal.key` nor `pairing-certs` next to it. Task 5 decides whether they belong to it.
- `TestAStopEndsACopyCleanly` in the files tests failed once by chance.
- The starter list names Jellyfin "12.4", which isn't a valid version for the signed list. Task 6 needs "12.4.0" or another rule.
- Many Romanian texts of the store are missing in `acasa-translations`, such as "Install", so they show in English.
