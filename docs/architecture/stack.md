# Stack

Status: Partial · Step 0 · Risk: Yellow · Code: go.mod, web/package.json, mise.toml

What acasa is built with, why, how sure we are of each choice, and how everything stays current.

In use today: Go, Huma, gRPC, SQLite, sqlc, `compose-go` and bundled `acasa-compose` v5.8.1 (`tools/compose`), procfs, go-systemd, restic (only in tests), React with the React Compiler, TypeScript, Vite, `@hey-api/openapi-ts`, oxlint, oxfmt, Vitest, TanStack Query and Router, Tailwind CSS, react-intl, Playwright, Bun, golangci-lint, mise and QEMU. The exact versions are in the lockfiles.

**Planned, and not in the code yet:** the Moby client, CertMagic, go-webauthn, the MCP SDK, the libraries for HEIC and WebP, FFmpeg, TanStack Virtual, uPlot, xterm.js, CodeMirror and GoReleaser.

## Rules

The versions below are where we started on 23 December 2026, not where we stay.

1. **Latest stable release of everything.** No alpha, beta or release candidate in anything we ship. When something is added, take the latest version of that day.
2. **Exact versions in lockfiles.** Pins make builds repeatable. Renovate moves them, so pinned never means old.
3. **Minor and patch updates merge by themselves** once they are three days old and all checks pass, including the VM tests. The wait protects against hijacked packages. Security fixes skip it.
4. **Major updates get their own pull request within two weeks.** Do the migration completely. Never keep the old and new way side by side. Use current patterns only.
5. **Exceptions are written down** in [held-back.md](../held-back.md) with the reason and what ends them. `make check` fails when an entry has not been reviewed for 60 days.
6. **A package with no release for a year** needs a decision: replace it, or record why it is finished and not abandoned.
7. **Browsers:** the last two versions of Chrome, Edge, Safari and Firefox. Use modern CSS and browser features directly, with no polyfills.

This applies to what we build with. On users' servers, OS packages and Docker are never upgraded without asking, and catalogue apps update only after testing.

## How it works

### Backend

| Need | Choice | Notes |
| --- | --- | --- |
| Language | Go 1.27.5 | Docker, Compose and Tailscale all provide first-class Go libraries |
| HTTP API | Huma 2.41 on the standard library router | Go types generate OpenAPI 3.1. See [api-contract.md](api-contract.md) |
| Internal RPC | gRPC and Protobuf, built with buf 1.76 | Used for `acasa-hostd` and remote access plugins |
| Database | SQLite through `modernc.org/sqlite` 1.64.0 | Pure Go, static builds, cross-compiles to arm64. See [database.md](database.md) |
| Queries | sqlc 1.32 | SQL in, typed Go out. No ORM |
| Migrations | Our own, in `internal/database` | Forward only, all in one transaction. See [database.md](database.md) |
| Apps | Moby client 0.6.4, `compose-go` 2.17.0 and the bundled Compose 5.8.1 binary | Moby for reads, events and logs. `compose-go` validates YAML and policies and writes the resolved file. The Compose binary runs `pull`, `up` and `stop` with `--progress json`. Spike 1 rejected the Compose Go SDK |
| Live updates | Server-sent events | WebSocket only for the terminal |
| Certificates | CertMagic 0.25 | The gateway is Go's `ReverseProxy` plus this |
| Passkeys | go-webauthn 0.18 | Used for both sign-in and `acasa-hostd` step-up verification |
| Backups | restic 0.20 | Built from its source (`tools/restic`), driven through its JSON output |
| Metrics | procfs 0.23 and cgroup v2 | Stored in a separate `metrics.db` |
| System services | go-systemd 22.8 | Units, socket activation, journal, D-Bus |
| Uploads | The `tus` 1.0.0 protocol, written in `acasa-filed` itself | Resumable raw-stream uploads (`creation-with-upload` enabled), reverse-proxied by `acasad`. Spike 4 used tusd, but needed a store of its own for all file work, and little of tusd was left |
| Thumbnails | `gen2brain/h265` 0.3 for HEIC and `gen2brain/vpx` 0.4 for WebP | Go's standard library cannot read iPhone HEIC photos or write WebP. These need no C compiler. In [spike 4](../design/2026-12-24-files-and-proof.md) they were about as fast as libvips on HEIC |
| Video thumbnails | FFmpeg from the OS package | Optional: without it, videos show an icon |
| MCP | Official Go SDK 1.9 | See [mcp.md](mcp.md) |

### Web

| Need | Choice |
| --- | --- |
| Framework | React 19.3 with React Compiler, TypeScript 7.1, Vite 8.4 |
| Routing and data | TanStack Router 1.172, TanStack Query 5.108 |
| Components | Our own, in `web/src/ui`, on the elements of the browser. Tailwind CSS 4.3 |
| Font and icons | Google Sans and Material Symbols, both part of acasa |
| Long lists | TanStack Virtual 3.15 |
| Motion | CSS and the animations of the browser. No library, see [design-system.md](design-system.md) |
| API client | `@hey-api/openapi-ts` 0.99, generated from the committed OpenAPI file |
| Charts | uPlot 1.6 |
| Terminal and editor | xterm.js 6, CodeMirror 6 |
| Translation | react-intl. See [i18n.md](i18n.md) |
| Lint and format | oxlint with type-aware rules, oxfmt |
| Tests | Vitest 5, Playwright 1.66 |
| Package manager | Bun 1.5. Node stays, because Vite, Vitest and the client generator are built for it |

It is a mobile-responsive single-page app, and an installable PWA once HTTPS is active. It is embedded in the `acasad` binary. There is no server rendering and no Node on the user's server. Look and feel are in [design-system.md](design-system.md), and speed limits in [performance.md](performance.md).

### Tooling

- **mise** pins Go, Node, Bun, buf and sqlc, so every machine and agent session gets the same tools.
- **QEMU** runs the test virtual machines on the developer's Linux PC, without root.
- **golangci-lint 2.16** enforces import boundaries between packages.
- **GoReleaser 2.20** builds releases.

## When it fails

- **An update breaks a check:** it doesn't merge. After merging, rolling back a dependency is one revert.
- **Huma is abandoned:** handlers are ordinary Go functions and the OpenAPI file stays, so only the registration code changes.
- **A library stops being maintained:** rule 6 forces a decision.

## Why this way

No plan can be 100% right before anything has run. This table says what each choice rests on, and what would change it.

| Choice | Confidence | Based on | Change it if |
| --- | --- | --- | --- |
| Go for the server | Very high | Docker, Compose and Tailscale libraries are written in Go. Silo and CasaOS use it | Nothing foreseeable |
| SQLite in the core | Very high | Must start on a broken system. Split pools and WAL handle single-server concurrency cleanly | acasa ever manages many servers at once |
| React, TypeScript, Vite | Very high | Silo uses it, and AI tools know it best | Nothing foreseeable |
| OpenAPI as the contract | Very high | Standard format with generators for web, Android and iOS | Nothing foreseeable |
| Huma | High | Silo runs a larger API on it. Low lock-in at the HTTP edge | Maintenance stops |
| Separate root helper (`acasa-hostd`) | High | Follows from the Docker socket being equal to root. Nothing got around it in spike 4 | Asking for proof annoys people in daily use |
| Socket-activated `acasa-filed` with `tus` uploads | High | Standard Linux privilege model (Cockpit, systemd). Avoids custom `setuid` and double disk writes. Worked in spike 4, with a tusd store of our own | A real phone or browser upload fails through the proxy |
| Moby, `compose-go` and the Compose binary | High | Clean process isolation, low dependency bloat, battle-tested by DDEV and Portainer | A future Compose SDK is much smaller |
| restic | High | Mature, stable format | Restore tests fail |
| Remote access contract on systemd (Tailscale first) | Medium | Survives `acasad` restarts, but one provider can't prove a shared contract. Stays alpha until Pangolin works | Spike 3 or the paper mapping shows a bad fit |
| Kotlin client from OpenAPI 3.1 | High | Spike 5 called a sample API with it. The generator still calls its 3.1 support beta | A new version of it fails on our file. Then feed it OpenAPI 3.0 |
| HEIC and WebP libraries | Medium | Fast in spike 4, and the pictures are right. But both are young and written by one person | They stop being maintained, or fail on real photo collections. Then libvips in a program of its own |
| Btrfs pools | Medium | In every target kernel. Read-only (`-r`) snapshots power instant quiesced rollback | Fault tests lose data |

Every open technical risk is tested in step 0, except Btrfs pools, which are tested in step 2. See [build-order.md](build-order.md).

## Tests

`make check` confirms that generated files are current and that every entry in [held-back.md](../held-back.md) was reviewed within 60 days (`docs/held_back_test.go`). `tools/checks.sh` in the `.github` repository looks for known vulnerabilities.

## Not yet

- Everything in the list of planned parts above.
- The Renovate app may not be installed yet.
