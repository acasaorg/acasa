# Overview

Status: Partial · Step 1 · Risk: Red · Code: cmd, internal/brand, internal/service

Which programs acasa consists of, what each may do and how they talk to each other. Read this first.

Working today: `acasad` with the web interface, the API, accounts, the gateway, jobs and MCP. `acasa-hostd` with the proof of admins, the audit log and updates of acasa. `acasa-updater` and the command line. `acasa-filed` and the remote access providers are programs that work in tests, but nothing starts them yet. `acasa-hostd` does nothing with disks, Docker, shares and backups yet.

## Rules

- `acasad` faces the network, so it has no root rights and no access to the Docker socket. Docker access is equivalent to root.
- `acasa-hostd` is root and never listens on the network. It has no "run this command" request and never will. See [root-boundary.md](root-boundary.md).
- `acasa-filed` does all file work as the signed-in person's own Linux user. The kernel enforces permissions.
- **Startup rule:** `acasad` and `acasa-hostd` must start and show a useful page when Docker is down, a data disk is missing or the internet is off.
- There is no Postgres, Redis or Docker dependency in the core.
- Every app request goes through the gateway in `acasad`, so sign-in and access rules always apply.
- **Code that must change together lives together.** A service gets its own repository only when it has different contributors, a different licence, a different release schedule or a different toolchain.
- One folder per feature on both sides. An agent working on disks reads `internal/storage` and `web/src/features/storage` and little else.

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

**`acasa-filed`** does all file manager, upload, streaming and thumbnail work. Planned: systemd socket activation (`acasa-filed@.socket` and `acasa-filed@.service`, `User=%i`, `SocketGroup=acasa`, `SocketMode=0660`) spawns it on demand with zero custom `setuid` code. The program already takes such a socket, and exits after 15 minutes of inactivity. All path handling uses Go's `os.Root`.

**Group changes.** Linux reads a program's group memberships only when it starts. When someone's folder access changes, `acasa-hostd` will stop their `acasa-filed`, so the change applies immediately and not up to 15 minutes later.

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
| Apps in the store | `acasa-apps` / `apps/<id>` | The list on our GitHub, several times a week, without an acasa release |
| Interface texts | `acasa-translations` / `catalog` | Its own versions. Each client pins one |
| Phone apps | `acasa-android`, `acasa-apple` | Through the app stores |

**Keeping repositories in step:** each acasa release opens a pull request in both phone repositories with the new `openapi.json`. The API only grows within a major version, so an older phone app keeps working with a newer server. `acasa-apps` states the oldest acasa version that each app needs.

All ten repositories exist, and several hold only rules and checks. The [organisation page](https://github.com/acasaorg/.github/blob/main/profile/README.md) says which ones have started.

### Layout of this repository

```
cmd/            acasad, acasa-hostd, acasa-filed, acasa-updater,
                acasa (command line, doctor and diag)
internal/
  accounts/ activity/ apps/ appstore/ backup/ catalogue/ doctor/ files/
  gateway/ https/ jobs/ live/ mcp/ metrics/ network/ notifications/
  pairing/ plugins/ remoteaccess/ settings/ shares/ storage/ thumbs/
  hostd/        the requests of acasa-hostd
  installer/ release/ channel/ selfupdate/ updates/   installing and updating
  api/          routes and API errors, the only place that imports Huma
  database/     opening and copying the SQLite files
  password/ texts/
  service/      starting, health check and stopping, shared by the programs
  platform/     the only place that knows distribution differences
  brand/        product name, domain, paths shown to users
proto/          contracts of hostd and of remote access
sdk/            plugin SDK (own Go module)
providers/
  tailscale/ wireguard/ pangolin/ netbird/   remote access, the first also for Headscale
skills/
  acasa-troubleshooting/   AI troubleshooting skill, for users
AGENTS.md                  rules for all coding agents
.agents/skills/            skills for developing acasa, linked into .claude/skills/
api/openapi.json           generated and committed
design/tokens.json         shared by web and phone apps
web/                       React app, in src/features/ one folder for each feature
tools/                     restic, and the check of licences
db/                        migrations and SQL queries
test/vm/                   Scenarios in virtual machines
docs/                      listed in docs/README.md
install/                   install.sh and systemd units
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

- The units of `acasa-filed`, and everything that starts it.
- The units of the remote access providers.
- Disks, Docker, shares and backups in `acasa-hostd`.
- The pull requests in both phone repositories with a new `openapi.json`. There is no release yet.
