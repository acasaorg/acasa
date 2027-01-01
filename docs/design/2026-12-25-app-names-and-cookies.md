# Names and cookies of apps

Status: goes ahead as recommended, see the [decisions of 27 December](2026-12-27-decisions-for-the-next-steps.md) · 26 December 2026 · Red · Built in `internal/gateway`, see [apps.md](../architecture/apps.md). The lists in `app.yaml` are missing

## Recommendation

1. **Before the first app: sealed cookies.** The gateway encrypts each `HttpOnly` cookie of an app and ties it to that app and that account. It works at every address, also at an IP address, which is all that a new server has today.
2. **Also before the first app,** because sealing doesn't cover them: emptying the browser's storage when another person opens an app, refusing requests from one app to another, and refusing unknown names.
3. **Later, a name of its own for each app,** where a name is possible. It closes what sealing leaves open, so it is an addition and not a replacement.
4. **Never before sealed cookies: apps that sign people in themselves,** which is option 2 in [apps without a browser](2026-12-25-apps-without-a-browser.md). Today a stolen session is useful only to somebody who also has acasa's permission for that app. With option 2, it is enough for everybody who reaches the port.

An earlier version of this note recommended only renaming cookies. That leaves three holes, and sealing contains it anyway.

## Problem

Browsers keep cookies by host name, not by port, so all apps on one address share them. Seen in Firefox and Chromium with two apps behind the real gateway:

- **A bad app receives the sessions of the others,** also `HttpOnly` ones, and can replace them. An app with a security hole is enough.
- **Good apps get in each other's way.** Two that both use the name `session` sign people out of each other.
- **The person before stays signed in.** Ana opens an app and signs out of acasa. Ion signs in to acasa in the same browser and opens the app. The app receives Ana's session and shows her photos. On a family computer this needs no attack, only the right to the same app.

acasa's own session is taken out before a request reaches an app. What is protected today is in [apps.md](../architecture/apps.md#cookies).

## The three ways compared

| | Renamed | **Sealed** | A name for each app |
| --- | --- | --- | --- |
| A bad app receives another one's `HttpOnly` cookie | No | **No** | No |
| Its script adds a false one | **Yes** | **No** | No with `.local`. **Yes** below one parent, such as `home.example` |
| The person before stays signed in | **Yes** | **No** for `HttpOnly` cookies | **Yes** |
| Cookies that scripts may read | Shared | **Shared** | Separate |
| A script sets so many cookies that the browser drops the others | Possible | **Possible** | Probably not with `.local`. Possible below one parent |
| Its page sends requests to another app | Possible | **Possible,** so the gateway checks `Origin` | Possible, so the check stays |
| Works at an IP address | Yes | **Yes** | No |
| What it needs | About 40 lines | About 100 lines in the trial, more when finished. A key, and a list for each app | Names, certificates, and a new way to sign in |

**The price of sealing.** The gateway changes something that belongs to the app, so a mistake there signs people out of every app at once. It protects only what an app marks as `HttpOnly`, or what our list names. And it was tried only as a small trial, with one host name and invented apps.

**The price of names.** acasa's session belongs to acasa's name, so the browser doesn't send it to `acasa-photos.local`. acasa has to send the visitor on with a code that works once, for one app and one browser. That is new code that security depends on, and most new servers would still be opened by IP address.

## How sealing works

`session` of the app Photos is stored in the browser under a name like `acasa_app_photos_session`, with an encrypted value. App, account and name are part of the seal. On the way back, the gateway opens what fits and takes out the rest: seals of other apps, of other accounts, and false ones. The app sees its own name and value.

| Question | Proposal |
| --- | --- |
| **Which cookies?** | All that an app sends with `HttpOnly`, and those in the list `sealed` of its `app.yaml` |
| **A script writes the plain name** | The gateway drops a plain cookie when that name is sealed for this app. It must know the name beforehand, or a false one gets in before the first real one |
| **What `app.yaml` needs** | Two lists of names: `sealed`, and `readable` for cookies that scripts need. Both may contain the start of a name, for apps that choose a part of it at installation. An app may also list a cookie that it forgot to mark, if its page never reads it: the gateway then adds `HttpOnly` |
| **Names missing in the list** | The gateway remembers for each app which names came with `HttpOnly`, also after a restart. The test of an app fails for **every** cookie that is in neither list, also without `HttpOnly` and from a script. Otherwise a session that the app forgot to mark, as in Syncthing, would stay unsealed and nobody would notice |
| **Cookies for scripts** | Pass unchanged, and stay shared. If one of them is a session, the app waits for names, or for a fix by its authors |
| **Deleting** | An app may delete a cookie without saying `HttpOnly`. The name decides, so signing out of the app works |
| **`Domain`, `__Host-`, `__Secure-`** | `Domain` is taken out. The beginnings stay at the front of the new name, because browsers give them a meaning. Newer browsers may know more of them, such as `__Http-`, so check this when it is built |
| **Size** | Browsers allow about 4 KB. Sealing adds a third and some 40 characters. A cookie that becomes too large is an error in the log and in the test of the app, never a silent sign-out |

**The key** is made by the server and kept in the private state of `acasad`.

- **Lost:** everybody signs in to their apps once more. Nothing else is lost. For the same reason it needn't be in a backup.
- **Changed:** only after it may have been stolen. Then the same happens on purpose. There is no regular change, so no second key has to be kept.
- **Stolen:** the thief can open and make seals, but still needs the cookie itself or a session of their own, and acasa's permission. So it brings back the state of today, and nothing worse.

## What has to come with it

**Another person opens the app.** Some apps keep their sign-in in the browser's storage instead of a cookie. So when the account isn't the one that used this app last in this browser, the gateway first shows a small page of its own at the app's port. It empties the storage and goes on.

- Until that has happened, the gateway refuses everything else from this browser for that app.
- **It can't stop a tab that Ana left open.** Its page still has her sign-in in memory. Once the storage is empty, that tab goes on with Ion's permission in acasa and Ana's account in the app, and it can write her sign-in back into the storage. The gateway can't tell the two tabs apart. So the small page asks the person to close all other tabs of this app before it goes on, and nothing can check that they did.
- **The gateway remembers who used the app last** in a sealed cookie of its own, one for each app. No app ever receives it. When it is missing, false or there twice, the gateway can't tell, and empties the storage.
- With HTTPS, the header `Clear-Site-Data: "cache", "storage"` does it, also for stored answers and service workers. An old service worker could keep the page of the gateway from being shown, so the header goes with every refusal, not only with the page.
- Without HTTPS, browsers ignore the header, and a script in the page has to do it. It can't reach stored answers, or what another tab keeps for itself (`sessionStorage`). Browsers run no service workers there. All of this is from the standards, and wasn't tried.
- **A sign-in in the browser's own window** (HTTP `Basic`) stays until the browser closes. The review of an app has to look for it.
- **This can lose data:** what an app kept only in the browser, such as something written offline, is gone. Push messages of the app on this computer end too, without a word. The page can't know. It therefore comes only at a real change of person, or when the gateway can't tell. A script that makes the browser drop cookies can cause the second.

**Requests between apps.** The gateway refuses changes and WebSockets when `Origin` is another address than the app's own, as acasa's API does already. Programs that send no `Origin` pass. An app that needs an exception, for example to sign in through another website, lists that address in `app.yaml`.

- **`Origin: null` is refused.** Pages that hide where they come from send it.
- **Reading isn't covered.** Browsers send no `Origin` when a page only loads something, such as a picture. An app that changes something that way stays open to other apps: AdGuard Home signs people out with a `GET`. The review of an app has to look for this.
- **Programs that aren't websites** may send an `Origin` of their own, such as `file://` from some apps of Bitwarden, and extensions of Firefox a different one on each computer. No list of addresses can name those. They can't get in today. Before a linked device or option 2 lets them in, this needs a rule of its own.

**Unknown names in `Host`** are refused, as [proposed](2026-12-25-app-address.md). Without that, a website that points its own name at the server passes the check of `Origin`.

**Passkeys belong to a name without its port.** An app's page could ask for the passkey of acasa. Before acasa offers passkeys, it has to compare the whole address, with the port.

## What five apps really do

Read in their source, at the versions in the catalogue: Jellyfin 12.4, Vaultwarden 1.38.0 with Bitwarden's web page 2026.11.5, AdGuard Home 1.0.3, Syncthing 2.2.0 and Uptime Kuma 2.5.13. **None was started.**

| | Jellyfin | Vaultwarden | AdGuard Home | Syncthing | Uptime Kuma |
| --- | --- | --- | --- | --- | --- |
| **Cookies with `HttpOnly`** | None | `VW_ADMIN` for the admin page, `VW_SSO_BINDING` while signing in through another service | `agh_session` | None | None |
| **Cookies without it** | None | `ssoHandOffMessage`, a text to show | None | **`sessionid-…`, the session.** `CSRF-Token-…` and `firstVisit` | None |
| **Where the sign-in is** | `localStorage` | `sessionStorage` | The cookie | The cookie | `localStorage`, or `sessionStorage` without "Remember me" |
| **`sealed` in `app.yaml`** | – | `VW_ADMIN`, `VW_SSO_BINDING` | `agh_session` | What starts with `sessionid-` | – |
| **`readable` in `app.yaml`** | – | `ssoHandOffMessage` | – | What starts with `CSRF-Token-`, and `firstVisit` | – |
| **Does sealing break it?** | No, but it does nothing | No | No | Not with these lists. Sealing `CSRF-Token-…` would break its page | No, but it does nothing |
| **Lost by emptying** | Settings of the player and the display, the name of this device | "Remember me" for the second step, trust in this device, display settings. Passwords are on the server | Theme, language | Language, a display setting | Theme, language, time zone, push messages on this computer |
| **Uses WebSockets** | Yes | Yes | No | No | Yes, for everything |
| **Checks `Origin` or `Host` itself** | No, but it needs its token | `Origin` only decides which websites may read | Changes need JSON, so a plain form of another page fails | Changes need the CSRF token | WebSocket: `Origin` has to equal `Host`. The gateway passes `Host` on, so it fits |

- **Sealing breaks none of them, and helps only some:** AdGuard Home, Syncthing, and the admin page and the sign-in through another service of Vaultwarden.
- **Jellyfin and Uptime Kuma need the emptying.** The port already keeps their storage apart from other apps, but not from the next person. So emptying has to come together with sealing.
- **Emptying loses no written work in these five.**
- **Still to be looked at:** Immich, Silo, Nextcloud, Home Assistant and Paperless-ngx. Also what a running app does, how large its cookies are, plugins, and the apps for phones and TVs.

## Names, in each home

| Home | Name | Certificate | What to know |
| --- | --- | --- | --- |
| **No domain** | `acasa-photos.local`. Not `photos.acasa.local`: many Linux computers [refuse more than two parts](https://github.com/avahi/nss-mdns#readme) | None that browsers trust | Not every TV or older phone finds such names, so the address with a port has to stay. There, only sealing protects. Others on the network can read along, as today |
| **Own domain** | `photos.home.example`, next to `acasa.home.example` | One for `*.home.example`, without opening the server to the internet. It needs [proof through DNS](https://letsencrypt.org/docs/challenge-types/), so acasa keeps a key for the user's DNS provider | The best place to start with names. A certificate for each app needs no such name with `*`, but shows the names of the apps in public lists. Some routers block public names that lead to a home address |
| **Tailscale** | Only with a Service or a node for each app | From Tailscale, for each name. To be tried | See below |
| **Headscale** | Only with a node for each app | None. The tunnel encrypts | It has no Services. Needs the change of the rule below |

WireGuard gives each app an address of its own, and Pangolin a name below the user's domain, with its certificate. NetBird is planned with one peer for each app.

**Tailscale today:** without Services, the provider puts household apps on acasa's own node, with other ports. Our own rule forbids that. **Recommended:** a Service or a node for each app. **A node for each household app needs a change of another rule, and only the owner can make it.** [remote-access.md](../architecture/remote-access.md) allows a node for an app only when the app is shared with someone outside the household. A Service is allowed today, but only as a choice of the household, off by default. So without a change, homes with Tailscale and no Services can't publish household apps, and homes with Headscale can't at all. A Service needs a tag and an approval in Tailscale's console. A node costs memory, and nobody has measured how much. If that is too much for a household, sealed cookies make one shared node acceptable, with the open points of the table above. Then the other rule has to change, that each app has a host name or address of its own, and the interface has to say it.

**All names below one parent count as one website,** with a domain and with Tailscale. Their pages can set cookies for each other. So sealing is still needed there.

## Phone apps, later

- **They can live with sealed cookies.** To them, it is a cookie like any other. Those that send their own token in a header aren't touched.
- **Option 4, a linked device,** has an account, so everything here counts for it too.
- **Option 2, the app signs people in itself,** has no account to tie a cookie to. The seal then knows only the app: others still can't read the cookie, but a script can add one of its author. The storage can't be emptied at a change of person either. So option 2 comes after sealing, and is weaker even then.

## Before the first app can be installed

1. The owner's answer to this note.
2. `app.yaml` gets the two lists of names and the exceptions for `Origin`. Later, every app in the catalogue would have to change.
3. Sealed cookies, emptying the storage, the check of `Origin`, and the check of `Host` are built and tested.
4. Somebody looks at the first ten apps: which cookies are sessions, which are `HttpOnly`, how large they are, and what else they keep in the browser. **Five are [read](#what-five-apps-really-do), and none was tried.** The other five can still change the plan for single apps.

Before the first app is published through a provider: the decision about Tailscale, and `acasad` refuses the same host for two apps, or acasa's own, unless the owner allows the shared node.

**Names can wait.** An app keeps its [main address](2026-12-25-app-address.md) with a port until an admin changes it. Such a change breaks links and passkeys inside the app, and everybody signs in to it once more.

## Rejected

- **Only renaming.** A script can write the new and the old name, and the person before stays signed in.
- **Only names.** Nothing would protect homes that use an IP address, and the person before stays signed in here too.
- **Keeping all cookies of apps on the server.** The strongest form of sealing, without a limit for the size. But the server would have to store and clean up a set of cookies for every browser and app. Sealing gives nearly the same without that.
- **Only the review of each app.** It doesn't find a hole that somebody discovers next year.
- **Paths, such as `acasa.local/photos`.** Apps would share everything, not only cookies.
- **Sealing all cookies.** Pages that read their own would stop working.

## For the owner to decide

1. **Sealed cookies and the three things with them before the first app?** Recommended: yes. It delays the first app, but later it would sign everybody out and change every `app.yaml`.
2. **May the storage of the browser be emptied at a change of person,** although something kept only there is lost? Recommended: yes. Otherwise the next person sees the photos of the one before. **The limit:** a tab that is still open isn't stopped. The page can only ask to close it. If that isn't enough on a shared computer, each person needs a profile of their own in the browser.
3. **Tailscale and Headscale: a Service or a node for each household app, or one shared node with sealed cookies?** Recommended: the first, after measuring the memory of a node. **Only Services fit the rules in [remote-access.md](../architecture/remote-access.md) as they are.** A node for each household app changes the rule that an app gets a node only when it is shared outside the household. One shared node changes the rule that apps never share a host name. Until the owner decides, both rules stay. Then only a Service can publish a household app through Tailscale, and nothing can through Headscale.
4. **Names for homes with a domain, as the next step after the first apps?** Recommended: yes. For `.local`, only when somebody has tried them on real devices.
5. **May acasa keep a key for the user's DNS provider?** Needed only for the fourth.

## How do we know it works?

**Tried, with invented apps, in Firefox and Chromium:** the sharing of cookies, the person before, and a trial of sealed cookies that stopped each of the attacks on `HttpOnly` cookies. **Not tried:** emptying the storage, a real app, HTTPS, Safari, phones, `.local` names in a real network, and any provider.

| Rule | Test, in real browsers |
| --- | --- |
| No app receives or replaces another one's sealed cookie | Two apps with the same cookie name, at an IP address, at two names, and over HTTPS |
| Nothing false reaches an app | A script writes the plain name before the first real one, a longer path, a changed seal, and the seal of another app, another account and another name |
| The person before is gone | Ana, then Ion, with a cookie and with storage, over HTTP and HTTPS. Then Ana again. With Ana's tab still open, in Jellyfin: write down what it can still do |
| Apps notice nothing | Each of the ten: sign in, restart, upload, sign out, and its largest cookie |
| Requests between apps are refused | A form, `fetch` and a WebSocket from one app to another, and each listed exception |
| A lost key does no harm | Delete it. Everybody signs in to their apps again, and nothing else changes |
