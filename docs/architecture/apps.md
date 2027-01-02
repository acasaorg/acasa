# Apps

Status: Partial · Step 3 · Risk: Red · Code: internal/catalogue, internal/apps, internal/appstore, internal/gateway, web/src/features/apps

Installs apps from the catalogue and opens them through one door, the gateway. Updating and rolling back is in [app-updates.md](app-updates.md).

Working today, in parts that are now being joined:

- **Running curated apps in `acasa-hostd`:** `InstallApp`, `StartApp`, `StopApp`, `RemoveApp`, `GetApp` and `ListApps` in `internal/hostd/apps.go` check the list of apps (`internal/catalogue`), check and rewrite Compose files (`internal/apps.Check`), verify `/var/lib/acasa/apps/<id>` (`internal/apps.CheckFolders`), run bundled `acasa-compose` v5.8.1 via `internal/platform`, query Docker over `/var/run/docker.sock`, and run loopback HTTP health checks.
- **The store,** `internal/appstore` with the pages "Apps" and `/api/v1/store`. It installs, starts, stops and removes curated apps through `acasa-hostd`, and shows how each app is.
- **The gateway,** `internal/gateway`, runs in `acasad` and is the only way to an app. The store opens and closes it.

The catalogue is its own repository, [`acasa-apps`](https://github.com/acasaorg/acasa-apps), from day one, because outsiders contribute there. Its docs own the [app format](https://github.com/acasaorg/acasa-apps/blob/main/docs/app-format.md), the review policy, and how a tested update is rolled out.

## Rules

- Only `internal/apps` talks to Docker, inside `acasa-hostd`.
- **The Compose project of an app is called `acasa-<app>`,** see `Project` in `internal/apps`. With the plain name, Compose would delete the containers of somebody's own project called `uptime-kuma`.
- **Nothing but an app itself changes the owner of its data.** So the service of `acasa-hostd` never uses `StateDirectory=` for `/var/lib/acasa/apps`.
- acasa installs curated, versioned Docker Compose apps from our catalogue (showing upstream GitHub release changelogs and release notes before install and update, with tested rollback). The interface has no custom Compose editing; opt-in admin Compose overrides with step-up verification come before v1.0 with Task 8b (customized apps pause curated automatic updates and rollback until reset). See [ROADMAP.md](../../ROADMAP.md) and [2026-12-30-feature-map.md](../design/2026-12-30-feature-map.md).
- `acasad` sends app IDs, versions, settings, and (because `acasa-hostd` has no internet access) the files of an app. The list of apps never comes from `acasad`: `acasa-lists.service` loads it, as [self-update.md](self-update.md) describes. `acasa-hostd` compares the files with the checksums in the list itself, validates the Compose file with `compose-go`, and gives Compose only the resolved file. See [root-boundary.md](root-boundary.md).
- `acasa-hostd` accepts only Compose fields on a fixed list. A new field is a change to the [root boundary](root-boundary.md), and a red one.
- **No privileged containers, host networking or Docker socket.** `acasa-hostd` refuses them, also when `app.yaml` has an exception. None may have one in the first release, see the [design note](../design/2026-12-25-app-safety-check.md). If so, each needs the other AI tool and the owner, and a visible warning.
- **All state lives under the app's own data folder.** A container gets only folders directly in it, which `app.yaml` lists. No volumes of Docker. The folder itself belongs to root, so that no app can swap one of its folders for a link.
- **An image has a version and a digest.** Otherwise the checksum of the Compose file says nothing about what runs.
- **No variable from the server.** `acasa-hostd` gives each value itself, and it may stand only in values of `environment`.
- Secrets are generated on the user's server.
- **Apps are reachable only through the gateway.** Containers listen on the server's internal address, and the gateway gives each app its port.
- **An app never shares an address with acasa,** such as `/apps/photos`. A script in a page may do everything that the visitor may do on the same address, so one bad app could act as the admin.
- `compose-go` always matches the version inside the bundled Compose, so both read files the same way.

## How it works

1. `acasad` asks `acasa-hostd` for the list of apps (`GetLists`) when an admin opens the store, at most every ten minutes, and keeps it in memory. Only the newest version that everybody may have and that isn't blocked can be installed. A build that looks for no versions offers nothing.
2. An admin presses "Install". That starts a job (`internal/jobs`) with the subject `app:<id>`, so nobody else can change the same app at once. It loads the files of that version, compares them with the list, and passes all of it to `acasa-hostd`.
3. `acasa-hostd` checks everything again itself, writes the resolved file, and reads it again to confirm that it still means the same.
4. The Compose binary pulls the images and starts them. The interface says what happens, without a number.
5. The gateway gives the app its port and lets people in. At first only admins may open it, until they give it to a member.

**Only `acasa-hostd` knows how an app is.** The store asks `ListApps` each time and saves nothing, so it can't be wrong after a crash. When `acasa-hostd` doesn't answer, the state is `unknown`, and nothing can be installed. The jobs `install-app`, `start-app`, `stop-app`, `remove-app` and `delete-app` look first at how the app is, and run again when `acasad` stopped in the middle. While `acasa-hostd` is busy, they wait up to ten minutes. In the first two minutes after `acasad` starts, they also wait for Docker.

**Members see only the apps that they were given,** in the store too. For all others it answers `404`.

**An installed app needs no list.** `acasa-hostd` keeps the checksums of every version that it accepted in `hostd/app-checksums.json`, and compares the files of the app with them at each start. Only the newest version that isn't blocked can be installed or updated to. Older ones stay in the list for restores.

**Uninstalling keeps the data.** Installing the app again starts the version that the data belongs to, also when a newer one is out and without the internet. So its images stay too. Who may open it ends, and its port stays reserved.

**Deleting an app with its data needs the password of an admin,** which `acasa-hostd` checks itself. See [root-boundary.md](root-boundary.md). It removes the containers, the network and the volumes of Docker, gives the folder another name, and deletes the images that no other folder of an app names, the record and the folder. If Docker stops in between, only the list of the images stays, until Docker is there again. What a power cut leaves of it, `CleanUp` in `internal/hostd/apps_delete.go` finishes after the next start, while `acasa-hostd` already answers. `acasa-hostd` keeps the approval only in memory, so after a restart the job ends with `app_delete_again`.

**When containers don't start, their network goes and they are made again,** once per try. After a power cut, Docker can hold the port of a container that it never finished, and lets go only then. The data is in folders, so nothing is lost.

**Docker can list a container that it doesn't know.** When the power goes just after a container was removed, its files can come back without its layer. Docker 29 then shows it in the list, but can neither start nor remove it, also after a restart, and Compose fails on it each time. So `internal/apps/ghosts.go` asks for each container that doesn't run whether Docker knows it. If not, the app goes on in another Compose project, `acasa-<id>_2` after `acasa-<id>`, and what else is in the old one is stopped and removed, with its network if nobody else uses it. It looks into all projects of an app each time, and uses the newest one that has containers, so two never run on the same data. The dead entry stays in `docker ps --all` and does nothing.

**An app that goes into a backup stops for some seconds.** `PackApp`, only for root, writes its folder into `hostd/packed/<id>.tar` and starts the same containers again, without a new check. Until they run, `hostd/app-holds/<id>` says that only the backup stopped them, so the next start of `acasa-hostd` starts them after a power cut. When an admin starts, stops or removes the app, that counts more. It refuses an app that is busy or unfinished, has files that can't come back, or doesn't fit on the disk, before it stops anything.

**An app that comes out of a backup is `RESTORING` first.** The command unpacks it into `apps/.acasa-restore-<id>`, and `ExpectApp`, only for root, checks it: the checksums of its files, and that the data folders of its manifest are real folders. Other folders stay, because an update leaves the ones of the version before. Files, links and hidden folders beside them are left out, and everything in `.acasa` is made anew. Then `hostd/app-restores/<id>.json` says that it comes back. When the restore of acasa's own data has worked, `acasa-hostd` registers the app, loads its images and starts it if it ran. Without Docker or the internet, it tries again with growing pauses. A new server has no list of apps yet, so nobody knows whether the files of the app are right. Then the data is back already, and nothing of the app runs until the list from GitHub has the same checksums. Until then, every request for the app gets `APP_RESTORING`, except for deleting it with its data. If the restore went back, the folder is deleted.

**Nothing changes the setup of an app in v1.0.** The older routes for that answer `501` with `app_setup_unavailable`. What they saved earlier is still in the table `app_stacks` and can be exported, and Headscale's setup is still written there.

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

Browsers keep cookies by host name and path, never by port, also with HTTPS. All apps on `acasa.local` would therefore share one set of cookies with each other and with acasa.

The [note](../design/2026-12-25-app-names-and-cookies.md) explains what an app could do with that. So the gateway keeps them apart:

1. **Sealed cookies** (`cookies.go`): each cookie of an app is encrypted with AES-256-GCM for this app, this account and this name, with the key in `gateway-seal.key` (`0600`). An app never receives acasa's session or the cookies of another app, and can't set them. `Domain` is taken out of every cookie, and a plain cookie with the name of a sealed one is dropped.
2. **Another person in the same browser** (`switch.go`): before the next person's first page of an app, the browser clears what the app stored. Over HTTPS `Clear-Site-Data` does it, otherwise a page in between. Requests in the background get `409 account_switched` until then.
3. **Requests from one app to another** (`origin.go`): refused by `Origin`, also `null`, for everything that changes something and for WebSockets.
4. **Unknown `Host` names** (`hosts.go`): refused with `421`, with a page that explains it, or `unknown_host` for programs. An address of a remote access provider counts only for requests that come through it.

Some limits remain: an app's cookies that its own scripts must read (`ReadableCookies`) stay unsealed, so other apps see them, and a tab that the previous person left open in memory isn't stopped by the clearing page.

**What a remote access provider must do** when it publishes several apps:

- For the household, one name with a port for each app is enough, as at home, because the cookies are sealed. An app that is shared outside gets a name of its own.
- Never publish apps as paths of one name. They would share everything, not only cookies.
- Names below one parent, such as `photos.example.org` and `notes.example.org`, keep apps from receiving each other's cookies. The gateway takes out `Domain`, but a script in an app can still set cookies for the whole parent.

### Where the rest connects

| Who | Calls |
| --- | --- |
| The jobs of the store, in `acasad` | `settle` in `internal/appstore/settle.go` at the end of every job, also one that failed. For an app that runs: `Add` with the address on `127.0.0.1` that `acasa-hostd` chose, and `Open`. For one that is gone: `Remove`. Before an app stops: `Close`, for at most 10 seconds |
| The start of `acasad` | `settle` for every app that `acasa-hostd` or the gateway knows, until `acasa-hostd` and Docker have answered |
| A step of the store that fails after `Close` | `Open` again, if the door was open before |
| Update | `Close`, stopping the app only after it returns no error. After the check or rollback, `Open` |
| [Remote access](remote-access.md) | `Through` is the way in for a visitor whom a provider has named. `internal/remoteaccess/front.go` checks the token, the device and the name first |

The Moby client reads state, events and logs. The Compose binary does `pull`, `up` and `stop`.

**Other kinds of ports,** such as AdGuard Home's DNS, are declared in `app.yaml`. They can't be held closed during an update, so such an app isn't offered an update yet.

**The check** is `Check` in `internal/apps`. It gets the Compose file, the parts of `app.yaml` it needs, the app's folder, a port on `127.0.0.1`, and the ports that acasa and SSH really use on this server. No app gets one of those, and without them nothing passes. It returns a new file, or a `Refusal` with a code. The text of a refusal can repeat a part of the file.

1. Read the file as YAML. Refuse unknown fields, aliases, a second document, and every `$` that isn't expected. Count what could keep `compose-go` busy, because nothing can stop it once it runs.
2. Let `compose-go` read it, without the environment of the server, and check the values of what it understood.
3. Turn off that Docker makes missing folders, and add the ports of `app.yaml`. A Compose file can't have ports.
4. Write the file, read it again and compare.

`CheckFolders` looks at the folders on the disk. It has to pass before every start, because Docker follows links and looks a folder up each time. Every folder from `/` down to the app's own has to be a real one that belongs to root and that nobody else can change. Only root can open the app's own (`0700`).

What is allowed is in `internal/apps/testdata/cases.yaml`, as good and bad files that the catalogue's check can use too. Why is in the [design note](../design/2026-12-25-app-safety-check.md).

**Launch with 10 apps, not 30:** Immich, Jellyfin, Silo, Vaultwarden, Nextcloud, Home Assistant, Paperless-ngx, AdGuard Home, Syncthing and Uptime Kuma (plus the curated Headscale/Headplane stack once public HTTPS lands in Task 11). Add more only when each has a maintainer.

## When it fails

- **Docker is down:** acasa itself still starts and says so.
- **The list or a file doesn't pass:** nothing is installed.
- **GitHub hasn't answered for a week:** nothing is installed or updated, because somebody may be hiding a fix. What is installed goes on.
- **GitHub shows an older list for some minutes:** nothing is installed meanwhile, and it isn't in the audit log.
- **An app can't be opened:** the gateway returns `401 signed_out` (or redirects browsers to sign-in), `403 app_not_allowed`, `503 app_closed`, `502 app_unreachable`, or `504 app_too_slow`.
- **Another program has the port of an app:** the page says so. The gateway tries again every 30 seconds, and at once when somebody presses "Start".
- **Another program holds an app's port:** `GET /api/v1/apps` reports `no_port`, `acasad` retries every 30s, and sign-in does not redirect to it.
- **`acasad` restarts:** in-flight app connections have 5 seconds to finish before closing.

**Known limits:** browsers treat ports of one host as one site; over plain HTTP a bad app can still sign users out or place them in another account if the real session is gone (see [accounts and sign-in](../design/2026-12-24-accounts-and-sign-in.md)); and phone/TV apps, public pages and webhooks without an acasa session are refused until [apps without a browser](../design/2026-12-25-apps-without-a-browser.md) is built.

## Why this way

Curated apps are what make the root boundary strong, because a Compose file can take over the host. So a Compose file that an admin adds or changes requires step-up verification.

Moby, `compose-go` and the Compose binary keep processes apart and add few dependencies. DDEV and Portainer use them too. The alternative, the Compose v5 Go SDK, was rejected: it nearly triples the number of modules and would run Compose inside the root program.

## Tests

- `internal/gateway`: `attack_test.go`, `gateway_test.go`, `isolation_test.go`, `service_test.go` (forged headers, WebSockets, sealed cookies, account-switch storage clearing, cross-app `Origin` and `Origin: null`, unknown `Host` `421` and provider-scoped hosts, draining, restarts, taken ports, remote access `Through`), `cmd/acasad/main_test.go`, `web/e2e/screens.spec.ts`, and `test/vm/gateway_test.go`.
- `internal/apps/check_test.go`: every file in `cases.yaml`, which include the bad ones of spike 1, and the first apps of the catalogue.
- `internal/apps/written_test.go`: the whole written file, secrets outside of `environment`, and random files (`FuzzCheck`).
- `internal/apps/limits_test.go`: a small file that would take hours, and the largest file that passes.
- `internal/apps/net_test.go`: rules that lie behind another rule, called directly.
- `internal/apps/folders_test.go`: links, missing folders, wrong owners and rights on a real disk.
- `internal/apps/runtime_test.go`, `internal/platform/compose_test.go`, `internal/hostd/apps_test.go`: Unix-socket Docker queries, no-redirect loopback health checks, sanitized Compose invocation, full lifecycle, refusals, offline restarts, blocklist persistence, disk-full handling, unfinished retry, and concurrency.
- `test/vm/app_neighbours_test.go`: the owners of an app's files after `acasa-hostd` starts again, and a project of somebody else with the name of an app.
- `internal/appstore/settle_test.go`, `web/e2e/apps-store.spec.ts` and `test/vm/app_store_test.go`: the store and the gateway together, from "Install" to "Delete with its data", the last one with real Docker.
- `test/vm/app_lifecycle_test.go`: real Docker + bundled `acasa-compose` lifecycle with Uptime Kuma on Debian 13 and Ubuntu 26.04.

## Not yet

- Progress of a download with a number, and the log of an app.
- A list of apps on GitHub (Task 6). Until then the store shows a starter list (`internal/catalogue/starter_bundle.json`), and only tests have a list of their own.
- **Custom Compose overrides and step-up proof (Task 8b).** The interface has no editor for them; step-up verification for admin-edited Compose files will be wired then.
- Looking for newer images of an app of one's own. `CheckImageDigest` in `internal/appstore` can do it, and nothing calls it.
- The page that the gateway shows during an update.

What the ten apps still need is in [issue 57](https://github.com/acasaorg/acasa/issues/57). `tools/check.ts` in the catalogue doesn't use the shared list yet, and is less strict.
