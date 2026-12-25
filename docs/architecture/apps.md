# Apps

Status: Partial · Step 3 · Risk: Red · Code: internal/catalogue, internal/apps, internal/gateway

Installs apps from the catalogue and opens them through one door, the gateway. Updating and rolling back is in [app-updates.md](app-updates.md).

Working today: `internal/apps` checks a Compose file against a strict allow-list and writes the resolved file that may run (`Check` and `CheckFolders`), and `internal/catalogue` implements domain-separated Ed25519 catalogue index signature verification with expiry and anti-rollback sequence checks, strict JSON parsing, SHA-256 payload verification, settings JSON Schema validation, server-side secret generation with log redaction, deterministic rollout bucketing, and bad-version blocklist refusal. Nothing wires them together to install an app yet.

The catalogue is its own repository, [`acasa-apps`](https://github.com/acasaorg/acasa-apps), from day one, because outsiders contribute there. Its docs own the [app format](https://github.com/acasaorg/acasa-apps/blob/main/docs/app-format.md), the review policy, and how a tested update is rolled out.

## Rules

- Only `internal/apps` talks to Docker, inside `acasa-hostd`.
- acasa installs only apps from our own signed catalogue. There are no custom Compose files in v1.
- `acasad` sends app IDs, versions and settings. `acasa-hostd` loads the app from the catalogue itself, checks the signature, validates the Compose file with `compose-go`, and gives Compose only the resolved file. See [root-boundary.md](root-boundary.md).
- `acasa-hostd` accepts only Compose fields on a fixed list. A new field is a change to the [root boundary](root-boundary.md), and a red one.
- **No privileged containers, host networking or Docker socket.** `acasa-hostd` refuses them, also when `app.yaml` has an exception. The owner decides whether any app may ever have one, see the [design note](../design/2026-12-25-app-safety-check.md). If so, each needs the other AI tool and the owner, and a visible warning.
- **All state lives under the app's own data folder.** A container gets only folders directly in it, which `app.yaml` lists. No volumes of Docker. The folder itself belongs to root, so that no app can swap one of its folders for a link.
- **An image has a version and a digest.** Otherwise the signature says nothing about what runs.
- **No variable from the server.** `acasa-hostd` gives each value itself, and it may stand only in values of `environment`.
- Secrets are generated on the user's server.
- **Apps are reachable only through the gateway.** Containers listen on the server's internal address, and the gateway gives each app its port.
- `compose-go` always matches the version inside the bundled Compose, so both read files the same way.

## How it works

1. The user picks an app and fills in its settings, which `app.yaml` describes as a JSON Schema.
2. `acasad` asks `acasa-hostd` to install that app in that version with those settings.
3. `acasa-hostd` checks everything, writes the resolved file, and reads it again to confirm that it still means the same.
4. The Compose binary pulls the images and starts them, with `--progress json`. The interface shows real progress: downloaded size, current step and time left.
5. The gateway gives the app its port.

The Moby client reads state, events and logs. The Compose binary does `pull`, `up` and `stop`.

**Other kinds of ports,** such as AdGuard Home's DNS, are declared in `app.yaml`. They can't be held closed during an update, so the app's data is marked as at risk while the update is checked.

**The check** is `Check` in `internal/apps`. It gets the Compose file, the parts of `app.yaml` it needs, the app's folder, a port on `127.0.0.1`, and the ports that acasa and SSH really use on this server. No app gets one of those, and without them nothing passes. It returns a new file, or a `Refusal` with a code. The text of a refusal can repeat a part of the file.

1. Read the file as YAML. Refuse unknown fields, aliases, a second document, and every `$` that isn't expected. Count what could keep `compose-go` busy, because nothing can stop it once it runs.
2. Let `compose-go` read it, without the environment of the server, and check the values of what it understood.
3. Turn off that Docker makes missing folders, and add the ports of `app.yaml`. A Compose file can't have ports.
4. Write the file, read it again and compare.

`CheckFolders` looks at the folders on the disk. It has to pass before every start, because Docker follows links and looks a folder up each time. Every folder from `/` down to the app's own has to be a real one that belongs to root and that nobody else can change. Only root can open the app's own (`0700`).

What is allowed is in `internal/apps/testdata/cases.yaml`, as good and bad files that the catalogue's check can use too. Why is in the [design note](../design/2026-12-25-app-safety-check.md).

**Launch with 10 apps, not 30:** Immich, Jellyfin, Silo, Vaultwarden, Nextcloud, Home Assistant, Paperless-ngx, AdGuard Home, Syncthing and Uptime Kuma. Add more only when each has a maintainer.

## When it fails

- **Docker is down:** acasa itself still starts and says so.
- **The signature or the file doesn't pass:** nothing is installed.

## Why this way

Curated apps are what make the root boundary strong, because a Compose file can take over the host. If custom files are added later, they require step-up verification.

Moby, `compose-go` and the Compose binary keep processes apart and add few dependencies. DDEV and Portainer use them too. The alternative, the Compose v5 Go SDK, was rejected: it nearly triples the number of modules and would run Compose inside the root program.

## Tests

- `internal/apps/check_test.go`: every file in `cases.yaml`, which include the bad ones of spike 1, and the first apps of the catalogue.
- `internal/apps/written_test.go`: the whole written file, secrets outside of `environment`, and random files (`FuzzCheck`).
- `internal/apps/limits_test.go`: a small file that would take hours, and the largest file that passes.
- `internal/apps/net_test.go`: rules that lie behind another rule, called directly.
- `internal/apps/folders_test.go`: links, missing folders, wrong owners and rights on a real disk.

Nothing has been tried with Docker except in spike 1.

## Not yet

Wiring `internal/catalogue` and `internal/apps` into `acasa-hostd`, making app folders, installing via the Compose binary and Moby client, the gateway reverse proxy, and the web app store screens. What the ten apps still need is in [issue 57](https://github.com/acasaorg/acasa/issues/57). `tools/check.ts` in the catalogue doesn't use the shared list yet, and is less strict.
