# Apps

Status: Partial · Step 3 · Risk: Red · Code: internal/catalogue, internal/apps, internal/appstore, internal/gateway, web/src/features/apps

Installs apps from the catalogue and opens them through one door, the gateway. Updating and rolling back is in [app-updates.md](app-updates.md).

Working today: `internal/gateway` proxies apps on dedicated ports with per-app access checks, header/cookie isolation, AES-256-GCM per-app/per-account sealed cookies (with `Domain` stripping and plain-cookie collision dropping), browser storage clearing on account switches, cross-app `Origin` rejection (including `Origin: null`), unknown-`Host` `421` refusal pages, and maintenance drain (`acasad` serves `GET /api/v1/apps` and access routes); `internal/apps` checks a Compose file against a strict allow-list and writes the resolved file that may run (`Check` and `CheckFolders`); and `internal/catalogue` implements domain-separated Ed25519 catalogue index signature verification, manifest/Compose SHA-256 verification, settings validation, secret generation, rollout bucketing, and bad-version blocklists. Nothing wires them together to install an app yet.

The catalogue is its own repository, [`acasa-apps`](https://github.com/acasaorg/acasa-apps), from day one, because outsiders contribute there. Its docs own the [app format](https://github.com/acasaorg/acasa-apps/blob/main/docs/app-format.md), the review policy, and how a tested update is rolled out.

## Rules

- Only `internal/apps` talks to Docker, inside `acasa-hostd`.
- acasa installs versioned, maintained Docker Compose apps from our signed catalogue by default (showing upstream GitHub release changelogs and release notes before install and update). Admins may opt in to customizing an app's Compose file with step-up verification; customized apps display a clear notice that curated automatic updates and rollback are paused until reset. See [2026-12-30-feature-map.md](../design/2026-12-30-feature-map.md).
- `acasad` sends app IDs, versions and settings. `acasa-hostd` loads the app from the catalogue itself, checks the signature, validates the Compose file with `compose-go`, and gives Compose only the resolved file. See [root-boundary.md](root-boundary.md).
- `acasa-hostd` accepts only Compose fields on a fixed list. A new field is a change to the [root boundary](root-boundary.md), and a red one.
- **No privileged containers, host networking or Docker socket.** `acasa-hostd` refuses them, also when `app.yaml` has an exception. None may have one in the first release, see the [design note](../design/2026-12-25-app-safety-check.md). If so, each needs the other AI tool and the owner, and a visible warning.
- **All state lives under the app's own data folder.** A container gets only folders directly in it, which `app.yaml` lists. No volumes of Docker. The folder itself belongs to root, so that no app can swap one of its folders for a link.
- **An image has a version and a digest.** Otherwise the signature says nothing about what runs.
- **No variable from the server.** `acasa-hostd` gives each value itself, and it may stand only in values of `environment`.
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

**The gateway** is `internal/gateway`. Each app has a port between 8100 and 8999, on the address where `acasad` itself listens. For each request the gateway:

1. Asks whether this person may open this app: an admin always, a member only when an admin gave them the app. A browser without a session goes to the sign-in page, and from there on to the app. Everything else gets an error. A connection that stays open is checked again every minute, and at once when an admin takes the app away.
2. Lets the request in only while the door of the app is open. A new app starts with a closed door.
3. Removes acasa's session and the known headers with which a visitor could look like somebody else, and passes the rest on unchanged. Only WebSockets may leave HTTP, because in any other protocol a visitor could write those headers again.
4. Removes from the answer what would change more than the app: acasa's cookie names, `Clear-Site-Data`, `Strict-Transport-Security` and `Alt-Svc`. Browsers use these for every port of an address.

**A port belongs to one app for good,** also after the app is removed. Browsers keep what an app stored, and scripts that it left running, under its port. The next app there would find them.

**Closing the door** lets nobody in any more, and waits for those inside. When the time is up, they are cut off. Only after that does `Close` say that the app is quiet, so nothing is saved behind the back of an update. The door is in the database, so it stays closed when `acasad` restarts in the middle. The health check goes to the app directly, not through the gateway.

### What an app receives

| Header | Value |
| --- | --- |
| `Host` | As the visitor typed it, with the port of the app |
| `X-Forwarded-For` | The address of the visitor, always exactly one. Missing when a remote access provider passes the request on |
| `X-Forwarded-Host` | The same as `Host` |
| `X-Forwarded-Proto` | `http` or `https`, as the visitor's connection to the gateway |
| `Authorization`, `Cookie` | Those of the app. acasa's own session is taken out |

The gateway takes out `Forwarded`, `X-Real-IP`, any other `X-Forwarded-*`, and the headers with which well-known proxies name a person, such as `Remote-User`. The list is in `internal/gateway/headers.go`.

**An app must never use sign-in by a header,** unless acasa itself sets that header, and today it sets none. The list above can't be complete, because an app can choose any name for such a header. A visitor who writes a name that isn't in the list would be whoever they want in that app. The review of an app for the catalogue has to check this.

**Trusted proxy:** an app that asks how many proxies it is behind gets one, the gateway. Its address comes from the app's own container network, because `acasad` reaches the app through `127.0.0.1` on the server. An app that wants a list of addresses gets only that one, or as long as acasa doesn't know it, the range that Docker uses first. Never all private networks: then every device at home counts as a proxy, and all visitors look the same. The [note about the address](../design/2026-12-25-app-address.md) shows this with Nextcloud. The app reads the visitor from `X-Forwarded-For`.

### Cookies

Browsers keep cookies by host name and path, never by port, also with HTTPS. All apps on `acasa.local` therefore share one set of cookies with each other and with acasa. The gateway protects only acasa's session.

| What an app could try | acasa's session | Cookies of another app |
| --- | --- | --- |
| Receive it in a request | **Protected.** The gateway takes it out | **Not protected.** The app receives all of them, also `HttpOnly` ones, when the path fits |
| Replace it with `Set-Cookie` | **Protected.** The gateway takes out acasa's names and cookies without a name | **Not protected,** also for `HttpOnly` ones |
| Read it in a script | **Protected.** It is `HttpOnly` | Only `HttpOnly` ones are protected |
| Replace it in a script | **Protected** while it is there: browsers keep scripts away from `HttpOnly` cookies. A script can push it out with many others | Only `HttpOnly` ones are protected, in the same way |
| Add another one with the same name, for a longer path or a whole domain | acasa never guesses between two people, see the known limit below | **Not protected.** Most apps take the first one |

- **So a bad app can take over what its visitors do in other apps.** It receives their sessions there. To use one, somebody also needs acasa's permission for that other app, because the gateway asks for acasa's session first. A member who has it could work there as the visitor. Until this is solved, the review for the catalogue is the only protection between apps.
- **`Domain` passes unchanged.** On `acasa.home.example`, an app can set cookies for all of `home.example`, also for servers that aren't acasa.
- Two apps that use the same cookie name, such as `session`, sign people out of each other, also without bad intent.
- **The person before stays signed in inside an app.** Ana signs out of acasa, and Ion signs in with the same browser. When Ion opens an app that Ana used, the app still receives her session.
- **A page of one app can send requests to another** in the visitor's name. acasa itself refuses them, but many apps don't.

**All four gateway prerequisites are now built in `internal/gateway`** ([2026-12-25-app-names-and-cookies.md](../design/2026-12-25-app-names-and-cookies.md), [2026-12-25-app-address.md](../design/2026-12-25-app-address.md)):

1. Sealed cookies (`internal/gateway/cookies.go`), encrypted with AES-256-GCM per `(app, account, name)` using `gateway-seal.key` (`0600`), stripping `Domain` on all cookies and dropping forged plain cookies colliding with sealed names.
2. Browser storage clearing on account switch (`internal/gateway/switch.go`), using a per-app sealed `acasa_app_<app>__acct` marker cookie, `Clear-Site-Data: "cache", "storage"` on HTTPS, a clearing handoff page on document navigation, and `409 account_switched` for background requests until cleared.
3. Cross-app `Origin` rejection (`internal/gateway/origin.go`) on state-changing HTTP methods and WebSockets, including `Origin: null`, with per-app `AllowedOrigins` exceptions.
4. Unknown-`Host` refusal (`internal/gateway/hosts.go`) returning `421 Misdirected Request` (link-free HTML explanation page for browsers, JSON `unknown_host` for non-browsers), scoping provider URLs strictly to traffic arriving through that provider (`ThroughProvider`).

Some limits remain even with these four: apps still share cookies that scripts may read (`ReadableCookies`), and a tab that the previous person left open in memory isn't stopped by the clearing page.

**What a remote access provider must do** when it publishes several apps:

- Give each app a host name or address of its own, never acasa's, and never different ports of one name. They share the cookies as above.
- Never publish apps as paths of one name. They would share everything, not only cookies.
- Names below one parent, such as `photos.example.org` and `notes.example.org`, keep apps from receiving each other's cookies, as long as those have no `Domain`. An app can still set cookies for the whole parent.

Nothing checks this yet: `Through` doesn't know the published name.

### Where the rest connects

| Who | Calls |
| --- | --- |
| Install, in `acasad` | `Add` with the address on `127.0.0.1` that `acasa-hostd` chose. Refuses 8100–8999 and acasa's own port. After health check, `Open`. On uninstall, `Remove` |
| Update | `Close`, stopping the app only after it returns no error. After the check or rollback, `Open` |
| [Remote access](remote-access.md) | `Through` is the way in for one provider over its Unix socket |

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
- **An app can't be opened:** the gateway returns `401 signed_out` (or redirects browsers to sign-in), `403 app_not_allowed`, `503 app_closed`, `502 app_unreachable`, or `504 app_too_slow`.
- **Another program holds an app's port:** `GET /api/v1/apps` reports `no_port`, `acasad` retries every 30s, and sign-in does not redirect to it.
- **`acasad` restarts:** in-flight app connections have 5 seconds to finish before closing.

**Known limits:** browsers treat ports of one host as one site; over plain HTTP a bad app can still sign users out or place them in another account if the real session is gone (see [accounts and sign-in](../design/2026-12-24-accounts-and-sign-in.md)); the gateway does not yet filter unknown `Host` headers; and phone/TV apps, public pages and webhooks without an acasa session are refused until [apps without a browser](../design/2026-12-25-apps-without-a-browser.md) is decided.

## Why this way

Curated apps are what make the root boundary strong, because a Compose file can take over the host. If custom files are added later, they require step-up verification.

Moby, `compose-go` and the Compose binary keep processes apart and add few dependencies. DDEV and Portainer use them too. The alternative, the Compose v5 Go SDK, was rejected: it nearly triples the number of modules and would run Compose inside the root program.

## Tests

- `internal/gateway`: `attack_test.go`, `gateway_test.go`, `isolation_test.go`, `service_test.go` (forged headers, WebSockets, sealed cookies, account-switch storage clearing, cross-app `Origin` and `Origin: null`, unknown `Host` `421` and provider-scoped hosts, draining, restarts, taken ports, remote access `Through`/`ThroughProvider`), `cmd/acasad/main_test.go`, `web/e2e/screens.spec.ts`, and `test/vm/gateway_test.go`.
- `internal/apps/check_test.go`: every file in `cases.yaml`, which include the bad ones of spike 1, and the first apps of the catalogue.
- `internal/apps/written_test.go`: the whole written file, secrets outside of `environment`, and random files (`FuzzCheck`).
- `internal/apps/limits_test.go`: a small file that would take hours, and the largest file that passes.
- `internal/apps/net_test.go`: rules that lie behind another rule, called directly.
- `internal/apps/folders_test.go`: links, missing folders, wrong owners and rights on a real disk.

Nothing has been tried with Docker except in spike 1.

## Not yet

Wiring `internal/catalogue` and `internal/apps` into `acasa-hostd`, making app folders, installing via the Compose binary and Moby client, gateway maintenance pages, and the web app store screens. What the ten apps still need is in [issue 57](https://github.com/acasaorg/acasa/issues/57). `tools/check.ts` in the catalogue doesn't use the shared list yet, and is less strict.
