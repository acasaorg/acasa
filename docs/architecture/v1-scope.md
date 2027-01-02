# Version 1 scope

Status: Partial · Steps 0 to 6 · Risk: Green · Code: none, this is a decision record

What acasa is for, what the first version contains and what waits. Read it before proposing a feature. The order of work is in [build-order.md](build-order.md). Things that are closed for good are in [non-goals.md](../non-goals.md).

## Rules

acasa is different in four ways. **If a feature supports none of these four, it waits.**

1. **Every app update is tested before users get it**, and rolls back cleanly (code and data together) if it still goes wrong.
2. **Remote access is part of the product.** Built on a provider-agnostic contract from day one, shipping with deep Tailscale and Headscale integration in v1. WireGuard, Pangolin and NetBird follow on the same contract, also before v1.0.
3. **It installs on a server you already have**: Debian 13 and Ubuntu 26.04 are supported and tested, other distributions with systemd are allowed, amd64 or arm64, and it still boots when Docker or a data disk is down.
4. **Built for modern operability and extension**: AI-assisted diagnostics (MCP and a troubleshooting skill), clean versioned contracts, and a fast daily companion app.

### Not in v1

- Virtual machines
- ZFS or mdadm creation
- Btrfs RAID 5/6, which is [closed for good](../non-goals.md)
- Support for other distributions than Debian and Ubuntu. acasa [installs there](../design/2026-12-28-install-on-any-distribution.md), untested
- Importing CasaOS stores
- Our own relay, for network or push
- Managing several servers
- Editing the host's static IP or firewall
- JavaScript micro-frontend plugins
- Native mobile admin screens and iOS companion app (Android ships in v1.0; iOS follows in v1.1)
- Photos
- An ISO
- acasa as a sign-in provider for apps
- A built-in AI chat

## How it works

The decisions, taken on 23 December 2026:

| Topic | Decision |
| --- | --- |
| Licence | AGPL-3.0-or-later for everything: core, plugin SDK, plugins, catalogue, website and mobile apps |
| Storage in v1 | SMART health, one disk (ext4 or Btrfs), several disks of any size as protected or full capacity, moving and combining, snapshots, encryption, `mergerfs` and `SnapRAID`. See the [design](../design/2027-01-02-seamless-storage.md). Existing mdadm, ZFS and Btrfs pools are shown read-only; ZFS pool creation stays post-1.0. See [storage.md](storage.md) |
| Apps | Curated, signed, versioned Docker Compose catalogue (with upstream GitHub release changelogs in the UI and tested rollback). Compose apps of one's own and changes to catalogue apps come before v1.0, with proof by an admin and without tested updates. See [apps.md](apps.md) |
| Urgent security fixes | Ship after automated tests, without waiting for a human tester. Rollback protects the user |
| Versions | Always the latest stable release of everything, updated by a bot within days. Exceptions are in [held-back.md](../held-back.md) |
| Plugins in v1 | Only the remote access contract is a public out-of-process gRPC plugin contract (separate systemd unit, no sandbox). It is marked experimental, as `remote_access.v1alpha1`, until a second provider runs on it. Other extension points stay internal Go interfaces until after 1.0. Plugin UI uses declarative JSON Schema |
| Remote access | Provider-agnostic contract. Deep Tailscale and Headscale integration ships in v1.0: shared `providers/tailscale` client access moves ahead of files and storage (Task 7), and the curated Headscale/Headplane control-plane stack follows once public HTTPS lands (Task 11). WireGuard, Pangolin and NetBird follow before v1.0 (Task 11b). We run no relay |
| Host networking | Read-only inspection in v1 (interfaces, link speed, IP, gateway, mDNS). Static IP and firewall editing with automatic rollback is deferred to v1.1 or the ISO |
| Single sign-on for apps | Before v1.0 (Task 11c). The account model supports it from the first migration |
| Sign-in by network identity | Yes, off by default: "Continue as Maria" for people reaching acasa through a remote access provider, without a password |
| Interface | Locked to the Material 3 grey-and-pink sidebar and top-bar design in [design-system.md](design-system.md): calm home screen with curated defaults, server-persisted settings, guided onboarding and a unified Activity & Health timeline. Not a desktop with windows and no floating dock. The limits in [performance.md](performance.md) and the rules in [design-system.md](design-system.md) are release requirements |
| AI and operability | MCP server with admin UI, `acasa doctor`, redacted `acasa diag` bundle, and a companion AI troubleshooting skill |
| Mobile | Daily companion app (like Synology DS File or the Zima client) for drive and file access, uploads, server and disk health, alerts and app launching. Native Android ships as the final gate of Public v1.0; iOS follows in v1.1. Full server administration stays in the mobile-responsive web interface |
| Push alerts | No relay in v1: email, ntfy and webhook alerts, and an in-app alert inbox. Pushover later, and UnifiedPush with the Android app. A stateless push relay is an option after 1.0, only if iOS push becomes essential |
| Photos | Immich from the app catalogue. We build no photo server of our own |
| Future ISO | Read-only Debian image with whole-system rollback |
| Team | One developer who reviews Go, with AI writing most code |

### Assumptions to correct if wrong

- "Usage statistics" means CPU, memory, disk and network per app and for the server. It does not mean tracking users. acasa sends no telemetry.
- The interface ships in English and Romanian from the start.

### Settled reversals and removals

Decisions changed deliberately since the first plan. Recorded here so an agent never mistakes an intentional change for drift or brings back a retired pattern.

| Changed or removed | When | Why |
| --- | --- | --- |
| GitHub Actions workflows | 24 Dec 2026 | Private-repo minutes ran out in two days. All checks, VMs, reviews and builds run on the owner's own computer. See [pull-requests.md](pull-requests.md) |
| Pull-request ceremony for solo owner and local agents | 25 Dec 2026 | Squashed PRs created multi-thousand-line commits and burned tokens. Owner and local agents rebase and push small commits directly to `main`; pull requests stay for external contributors |
| Custom WebAuthn passkey verifier | 27 Dec 2026 | Design reversed in favour of `go-webauthn` per [2026-12-27-decisions-for-the-next-steps.md](../design/2026-12-27-decisions-for-the-next-steps.md), keeping the strict test cases. Not migrated in `internal/accounts/passkey` yet; see [stack.md](stack.md) |
| First-visit 200 KB frontend download cap | 1 Jan 2027 | Deferred while building the core features and UI; runtime speed and idle limits remain enforced. See [performance.md](performance.md) |
| Storage before the first running app | 1 Jan 2027 | One app end-to-end (Uptime Kuma on the system disk) joins the store, `acasa-hostd`, Docker, gateway, rollback and backup before disk pools start. See [build-order.md](build-order.md) and [ROADMAP.md](../../ROADMAP.md) |
| Floating dock and heavy glass UI experiments | 2 Jan 2027 | Official UI locked permanently to the Material 3 grey-and-pink sidebar and top-bar design in [design-system.md](design-system.md) |
| Custom Compose overrides in v1.0 | 2 Jan 2027 | Curated-only apps through v1.0 so updates and rollback stay predictable; unwired custom Compose UI hidden in Task 2 and re-enabled in v1.1. See [apps.md](apps.md) |
| Multi-disk pools in v1.0 and late Tailscale/Headscale | 2 Jan 2027 | Tailscale and Headscale moved up to Phase 2 (Task 7) for daily dogfooding; pools were to wait for v1.1. The pools came back the same day, see the next line |
| Pools, custom Compose, more remote access providers and single sign-on wait for v1.1 | 2 Jan 2027 | The owner wants them before v1.0, which is months away, so that acasa attracts contributors. Only iOS still waits. This replaces the two lines above |

## When it fails

The open risks, and what to do about each:

| Risk | What to do |
| --- | --- |
| The name is close to CasaOS, which IceWhale claims as a trademark, in the same product category | Get advice before buying domains or making a logo. Keep the name in `internal/brand` |
| One person maintains everything | Keep the [build order](build-order.md). Keep to the few planned repositories, and support only Debian and Ubuntu. Find catalogue maintainers before adding apps |
| Community testing needs a community | Until there are testers, the owner is the tester. That limits the number of apps |
| Other home-server systems already have more features | Compete on tested updates, built-in remote access, modern operability and running on any server, not on feature count |
| Always using the latest versions brings new bugs and hijacked packages sooner | Three-day wait before automatic merges, VM tests before every merge, exact pins, no beta versions. Rolling back a dependency is one revert |
| Storage is tested only in VMs | Test single-disk storage on the spare PC in v1.0; buy 3-disk test hardware before multi-disk pools leave Preview |

## Why this way

One person maintains acasa, so a small scope that works beats a long list of features. The alternative, matching other home-server systems feature by feature, was rejected: they are already ahead there.

## Tests

None. The "done when" line of each step in [build-order.md](build-order.md) says whether the scope was reached.

## Not yet

This page says what version 1 will be, not what exists. The status line of each doc says what works, and the [README](../../README.md) has a summary. There is no release.
