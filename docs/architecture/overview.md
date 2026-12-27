# Overview

Status: Partial · Step 1 · Risk: Red · Code: cmd, internal/brand, internal/service

Which programs acasa consists of, what each may do and how they talk to each other. Read this first.

Working today: the five programs in `cmd/` start and stop, and the three servers answer a health check. `acasad` serves one empty page. `acasa-filed` answers its first requests, but nothing starts it yet. Nothing else on this page is built.

## Rules

- `acasad` faces the network, so it has no root rights and no access to the Docker socket. Docker access is equivalent to root.
- `acasa-hostd` is root and never listens on the network. It has no "run this command" request and never will. See [root-boundary.md](root-boundary.md).
- `acasa-filed` does all file work as the signed-in person's own Linux user. The kernel enforces permissions.
- **Startup rule:** `acasad` and `acasa-hostd` must start and show a useful page when Docker is down, a data disk is missing or the internet is off.
- There is no Postgres, Redis or Docker dependency in the core.
- Every app request goes through the gateway in `acasad`, so sign-in and access rules always apply.
- **Code that must change together lives together.** A service gets its own repository only when it has different contributors, a different licence, a different release schedule or a different toolchain.
- One folder per feature on both sides. An agent working on backups reads `internal/backup` and `web/src/features/backup` and little else.

## How it works

```
 browser / companion app / AI assistant
                 |
           HTTPS, SSE, MCP
                 |
      +----------v-----------+        gRPC over Unix socket
      | acasad               |<------------------------------+
      | user: acasa          |                               |
      | web, API, accounts,  |                     +---------v----------+
      | gateway, jobs, MCP   |                     | remote access      |
      | SQLite (WAL)         |                     | provider plugins   |
      +----+------------+----+                     | (systemd units)    |
           |            |                          +--------------------+
           | gRPC       | HTTP + tus (reverse-proxied)
           |            | via systemd socket activation
      +----v-------+  +-v------------------------+
      | acasa-hostd|  | acasa-filed@.socket      |
      | root       |  | spawns acasa-filed on    |
      | disks,     |  | demand as the Linux user |
      | Docker,    |  | idle-exits automatically |
      | shares,    |  +--------------------------+
      | backups,   |
      | updates    |
      +------------+
```

**`acasa-hostd`** accepts a fixed list of typed gRPC requests.

**`acasa-filed`** does all file manager, upload, streaming and thumbnail work. systemd socket activation (`acasa-filed@.socket` and `acasa-filed@.service`, `User=%i`, `SocketGroup=acasa`, `SocketMode=0660`) spawns it on demand with zero custom `setuid` code. It will exit after 15 minutes of inactivity. All path handling uses Go's `os.Root`.

**Group changes.** Linux reads a program's group memberships only when it starts. When someone's folder access changes, `acasa-hostd` stops their `acasa-filed`, so the change applies immediately and not up to 15 minutes later.

**Restarts without dropped connections.** systemd holds `acasad`'s network ports through `acasad.socket`. While `acasad` restarts, new connections wait a moment instead of failing. Only a [self-update](self-update.md) closes the port for some seconds. `acasad` also needs no special right to use ports 80 and 443.

### Where every service lives

| Service | Repository and folder | Released as |
| --- | --- | --- |
| Web, API, accounts, gateway, jobs, MCP (`acasad`) | `acasa` / `cmd/acasad` | One acasa release |
| Root helper (`acasa-hostd`) | `acasa` / `cmd/acasa-hostd` | Same release |
| File worker (`acasa-filed`) | `acasa` / `cmd/acasa-filed` | Same release |
| Updater (`acasa-updater`) | `acasa` / `cmd/acasa-updater` | Same release, installed last |
| Command line, `doctor`, `diag` | `acasa` / `cmd/acasa` | Same release |
| Web interface | `acasa` / `web` | Inside `acasad` |
| Tailscale and later providers | `acasa` / `providers/<name>` | Same release until the contract is stable, then on their own |
| Plugin SDK | `acasa` / `sdk` | Go module with its own version tags |
| Installer | `acasa` / `install` | With each release |
| AI troubleshooting skill | `acasa` / `skills` | With each release |
| Apps in the store | `acasa-apps` / `apps/<id>` | Signed catalogue, several times a week, without an acasa release |
| Interface texts | `acasa-translations` / `catalog` | Its own versions. Each client pins one |
| Phone apps | `acasa-android`, `acasa-apple` | Through the app stores |

**Keeping repositories in step:** each acasa release opens a pull request in both phone repositories with the new `openapi.json`. The API only grows within a major version, so an older phone app keeps working with a newer server. `acasa-apps` states the oldest acasa version that each app needs.

All ten repositories already exist, and most hold only rules and checks. The [organisation page](https://github.com/acasaorg/.github/blob/main/profile/README.md) says which ones have started.

### Layout of this repository

A folder appears with its first code, so most of these don't exist yet.

```
cmd/            acasad, acasa-hostd, acasa-filed, acasa-updater,
                acasa (command line, doctor and diag)
internal/
  accounts/ apps/ backup/ doctor/ files/ gateway/ jobs/ mcp/
  metrics/ network/ notifications/ plugins/ shares/ storage/ updates/
  api/          routes and API errors, the only place that imports Huma
  service/      starting, health check and stopping, shared by the programs
  platform/     the only place that knows distribution differences
  brand/        product name, domain, paths shown to users
proto/          hostd contract
sdk/            plugin SDK and remote access Protobufs (own Go module, Apache-2.0)
providers/
  tailscale/    first-party remote access provider (also Headscale. WireGuard, Pangolin and NetBird follow)
skills/
  acasa-troubleshooting/   AI troubleshooting skill, for users
AGENTS.md                  rules for all coding agents
.agents/skills/            skills for developing acasa, linked into .claude/skills/
api/openapi.json           generated and committed (Apache-2.0)
design/tokens.json         shared by web and phone apps (Apache-2.0)
web/                       React app, folders match internal/
db/                        migrations and SQL queries
test/vm/                   Scenarios in virtual machines
docs/                      listed in docs/README.md
install/                   install.sh and systemd units (including acasa-filed@.socket)
```

## When it fails

| Failure | What happens |
| --- | --- |
| Docker is down, a data disk is missing or the internet is off | `acasad` and `acasa-hostd` still start and show a useful page |
| `acasad` restarts | New connections wait in `acasad.socket` |
| A bug in `acasad` | It has no root and no Docker socket. The limits are in [root-boundary.md](root-boundary.md) |

## Why this way

Three programs, because each needs different rights. One program with all of them would give root to whoever breaks the web part. Splitting the server programs into their own repositories was rejected too: it would turn one change into four pull requests, and would let their versions drift apart.

Confidence in socket-activated `acasa-filed` with `tus` uploads is high. It is the standard Linux privilege model, as in Cockpit and systemd, and avoids custom `setuid` code and double disk writes. It worked in [spike 4](../design/2026-12-24-files-and-proof.md).

## Tests

- `cmd/*/main_test.go` and `internal/service`: starting, health check and stopping.
- `.golangci.yml` enforces which package may import what.

## Not yet

Everything except starting, the health check and the empty page.
