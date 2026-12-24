# Apps

Status: Partial · Step 3 · Risk: Yellow · Code: internal/apps, internal/gateway

Installs apps from the catalogue and opens them through one door, the gateway. Updating and rolling back is in [app-updates.md](app-updates.md).

Working today: `internal/gateway` implements the single reverse-proxy door (`/apps/<appID>/...`, redirecting `/apps/<appID>` to `/apps/<appID>/`) restricting backends to loopback HTTP or Unix sockets, failing closed on authentication by default, stripping acasa session cookies and `X-Acasa-*` headers on both requests and responses, draining in-flight requests and gating traffic with `503 Service Unavailable` during quiesced updates while allowing only local health-check probes, and verifying remote-access provider headers bound to the provider connection.

The catalogue is its own repository, [`acasa-apps`](https://github.com/acasaorg/acasa-apps), from day one, because outsiders contribute there. Its docs own the [app format](https://github.com/acasaorg/acasa-apps/blob/main/docs/app-format.md), the review policy, and how a tested update is rolled out.

## Rules

- Only `internal/apps` talks to Docker, inside `acasa-hostd`.
- acasa installs only apps from our own signed catalogue. There are no custom Compose files in v1.
- `acasad` sends app IDs, versions and settings. `acasa-hostd` loads the app from the catalogue itself, checks the signature, validates the Compose file with `compose-go`, and gives Compose only the resolved file. See [root-boundary.md](root-boundary.md).
- `acasa-hostd` accepts only Compose fields on a fixed list. A new field is a change to the [root boundary](root-boundary.md), and a red one.
- No privileged containers, host networking or Docker socket unless the app cannot work without it. `acasa-hostd` enforces this by inspecting the file with `compose-go`. An exception needs the other AI tool and the owner, and a visible warning.
- All state lives under the app's own data folder. No anonymous volumes.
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

**Launch with 10 apps, not 30:** Immich, Jellyfin, Silo, Vaultwarden, Nextcloud, Home Assistant, Paperless-ngx, AdGuard Home, Syncthing and Uptime Kuma. Add more only when each has a maintainer.

## When it fails

- **Docker is down:** acasa itself still starts and says so.
- **The signature or the file doesn't pass:** nothing is installed.

## Why this way

Curated apps are what make the root boundary strong, because a Compose file can take over the host. If custom files are added later, they require step-up verification.

Moby, `compose-go` and the Compose binary keep processes apart and add few dependencies. DDEV and Portainer use them too. The alternative, the Compose v5 Go SDK, was rejected: it nearly triples the number of modules and would run Compose inside the root program.

## Tests

Spike 1 confirmed that Compose runs our resolved file unchanged. Its test files, one good and seventeen bad, become the first tests of the real check. The catalogue checks its own format, and `acasa-hostd` checks the same rules again.

## Not yet

`internal/apps` (catalogue signature check, `compose-go` validation, resolved Compose execution, Moby client), wiring `internal/gateway` into `cmd/acasad`, and the web app catalogue/install screens. The catalogue holds one example app that proves its checks.
