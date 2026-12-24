# Apps

Status: Partial · Step 3 · Risk: Yellow · Code: internal/apps, internal/gateway

Installs apps from the catalogue and opens them through one door, the gateway. Updating and rolling back is in [app-updates.md](app-updates.md).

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
- **An app never shares an address with acasa,** such as `/apps/photos`. A script in a page may do everything that the visitor may do on the same address, so one bad app could act as the admin.
- `compose-go` always matches the version inside the bundled Compose, so both read files the same way.

## How it works

1. The user picks an app and fills in its settings, which `app.yaml` describes as a JSON Schema.
2. `acasad` asks `acasa-hostd` to install that app in that version with those settings.
3. `acasa-hostd` checks everything, writes the resolved file, and reads it again to confirm that it still means the same.
4. The Compose binary pulls the images and starts them, with `--progress json`. The interface shows real progress: downloaded size, current step and time left.
5. The gateway gives the app its port.

**The gateway** is `internal/gateway`. For each request it:

1. Asks whether this person may open this app. A browser without a session goes to the sign-in page, and everything else gets an error. A connection that stays open is checked again every minute.
2. Lets the request in only while the door of the app is open. A new app starts with a closed door.
3. Removes acasa's session and everything that a visitor could write to look like somebody else, and passes the rest on unchanged. The app also gets the real address of the visitor.
4. Removes from the answer what would change more than the app: acasa's cookie names, `Clear-Site-Data`, `Strict-Transport-Security` and `Alt-Svc`. Browsers use these for every port of an address.

**Closing the door** lets nobody in any more, and waits for those inside. When the time is up, they are cut off. Only after that does `Close` say that the app is quiet, so nothing is saved behind the back of an update. The health check goes to the app directly, not through the gateway.

The Moby client reads state, events and logs. The Compose binary does `pull`, `up` and `stop`.

**Other kinds of ports,** such as AdGuard Home's DNS, are declared in `app.yaml`. They can't be held closed during an update, so the app's data is marked as at risk while the update is checked.

**Launch with 10 apps, not 30:** Immich, Jellyfin, Silo, Vaultwarden, Nextcloud, Home Assistant, Paperless-ngx, AdGuard Home, Syncthing and Uptime Kuma. Add more only when each has a maintainer.

## When it fails

- **Docker is down:** acasa itself still starts and says so.
- **The signature or the file doesn't pass:** nothing is installed.

- **The app doesn't answer, or its door is closed:** the gateway says which of the two it is.

**Known limit:** browsers treat all ports of an address as one site. A page of one app can therefore send requests to another app in the name of the visitor, unless that other app checks where requests come from, as most do. acasa itself refuses them. Only a separate name for each app solves this.

## Why this way

Curated apps are what make the root boundary strong, because a Compose file can take over the host. If custom files are added later, they require step-up verification.

Moby, `compose-go` and the Compose binary keep processes apart and add few dependencies. DDEV and Portainer use them too. The alternative, the Compose v5 Go SDK, was rejected: it nearly triples the number of modules and would run Compose inside the root program.

## Tests

The tests in `internal/gateway` use real connections: a WebSocket and a download that nobody reads while the door closes, forged headers, and an app that tries to replace acasa's session.

Spike 1 confirmed that Compose runs our resolved file unchanged. Its test files, one good and seventeen bad, become the first tests of the real check. The catalogue checks its own format, and `acasa-hostd` checks the same rules again.

## Not yet

Everything except the gateway, and `acasad` doesn't use that yet: there are no apps, and nobody can be given one. The page that a person sees while an app is updating is missing too. The catalogue holds one example app that proves its checks.
