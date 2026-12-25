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

**An app must never use sign-in by a header,** unless acasa itself sets that header, and today it sets none. The list can't be complete, because an app can choose any name for such a header. A visitor who writes a name that isn't in the list would be whoever they want in that app. The review of an app for the catalogue has to check this.

**Trusted proxy:** one proxy, and its address comes from the container's own network, because `acasad` reaches the app through `127.0.0.1` on the server. An app that needs a list gets the private ranges of Docker, or only the gateway address of its own network. It reads the visitor from `X-Forwarded-For`.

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

**What a remote access provider must do** when it publishes several apps:

- Give each app a host name or an address of its own, and never the one of acasa. Different ports of one name share the cookies as above, so it must refuse that.
- Never publish apps as paths of one name. They would share everything, not only cookies.
- Names below one parent, such as `photos.example.org` and `notes.example.org`, keep apps from reading each other's cookies, as long as those have no `Domain`. An app can still set cookies for the whole parent. Only a parent that browsers know as a public suffix, or a separate domain, stops that.

Nothing checks this yet: `Through` doesn't know the published name, and the contract doesn't ask for it.

### Where the rest connects

| Who | Calls |
| --- | --- |
| Install, in `acasad` | `Add` with the address on `127.0.0.1` that `acasa-hostd` chose. It refuses a port between 8100 and 8999, and acasa's own. After the health check, `Open`. To uninstall, `Remove` |
| Update | `Close`. It stops the app only when that returned no error. After the check or the rollback, `Open` |
| [Remote access](remote-access.md) | `Through` is the way in for one provider, for a Unix socket that only the provider reaches. The caller passes a function that checks the gateway token and asks `IdentifyPeer`. The ports of apps never believe a provider's headers |

The Moby client reads state, events and logs. The Compose binary does `pull`, `up` and `stop`.

**Other kinds of ports,** such as AdGuard Home's DNS, are declared in `app.yaml`. They can't be held closed during an update, so the app's data is marked as at risk while the update is checked.

**Launch with 10 apps, not 30:** Immich, Jellyfin, Silo, Vaultwarden, Nextcloud, Home Assistant, Paperless-ngx, AdGuard Home, Syncthing and Uptime Kuma. Add more only when each has a maintainer.

## When it fails

- **Docker is down:** acasa itself still starts and says so.
- **The signature or the file doesn't pass:** nothing is installed.
- **An app can't be opened:** the gateway says why.

| Code | Status | Meaning |
| --- | --- | --- |
| `signed_out` | 401 | Nobody is signed in, or a first password has to be changed. Browsers are sent to the sign-in page |
| `app_not_allowed` | 403 | An admin didn't give this person the app |
| `app_closed` | 503 | The door is closed, for example during an update |
| `app_unreachable` | 502 | The app doesn't run, or ended the connection |
| `app_too_slow` | 504 | The app didn't begin an answer within 10 minutes |

- **Another program has the port of an app:** the list of apps says `no_port`, and `acasad` tries again every 30 seconds. The sign-in page doesn't lead people on to such a port, because browsers would send the session to that program.
- **`acasad` restarts:** nobody new gets in to an app from that moment. Who is inside has 5 seconds to finish, and is cut off then. The ports are closed until it is back. Only acasa's own port is held by systemd.

**Known limit:** browsers treat all ports of an address as one site. A page of one app can therefore send requests to another app in the name of the visitor, unless that other app checks where requests come from, as most do. acasa itself refuses them. Only a separate name for each app solves this.

**Known limit:** over plain HTTP, a script in an app's page can set a cookie with the name of acasa's session. acasa refuses a request with the sessions of two people and removes the added one. But it can't notice an added one when the real session is gone, so a bad app can sign people out, or put them into the account of its author. See [accounts and sign-in](../design/2026-12-24-accounts-and-sign-in.md).

**Known limit:** the gateway passes on every `Host`, because it has no list of its own names. A website that points its name at the server gets no session, so it doesn't reach an app. But whoever is signed in can send any name, so an app must not build links for others from it, and must not accept every host yet.

**Known limit:** phone and TV apps, public pages of an app and calls from other services have no session of acasa, so the gateway refuses them. The options are in a [design note](../design/2026-12-25-apps-without-a-browser.md).

## Why this way

Curated apps are what make the root boundary strong, because a Compose file can take over the host. If custom files are added later, they require step-up verification.

Moby, `compose-go` and the Compose binary keep processes apart and add few dependencies. DDEV and Portainer use them too. The alternative, the Compose v5 Go SDK, was rejected: it nearly triples the number of modules and would run Compose inside the root program.

## Tests

The tests in `internal/gateway` use real connections and a small web server in place of an app:

- `attack_test.go`: forged headers, another protocol, and visitors who stop reading or uploading while the door closes.
- `gateway_test.go`: sessions, cookies, WebSockets, live answers and closing the door.
- `service_test.go`: the life of an app, a restart with a closed door, a port that is taken, taking an app away, and a remote access provider.

`cmd/acasad/main_test.go` opens such an app through the running program. `web/e2e` goes the whole way in a browser, from the app to the sign-in page and back, and `test/vm/gateway_test.go` tries it on an installed server.

Spike 1 confirmed that Compose runs our resolved file unchanged. Its test files, one good and seventeen bad, become the first tests of the real check. The catalogue checks its own format, and `acasa-hostd` checks the same rules again.

## Not yet

- Installing and updating. Nothing calls `Add` yet, so there are no apps.
- The page that a person sees while an app is updating or doesn't answer. They see the code as JSON.
- Screens for the list of apps and for giving one to a member. The requests work.
- Sign-in at the address that a remote access provider gives an app, and whether that address has HTTPS. The contract doesn't tell the gateway yet.
- An app that can't have `X-Forwarded-For`.
- Refusing an unknown `Host`. The check belongs at the start of `Handler` in `gateway.go`, before `Allow`, and needs a list of the server's names. In `Through`, only the name that the provider published counts.

The catalogue holds one example app that proves its checks.
