# The address of an app

Status: goes ahead as recommended, see the [decisions of 27 December](2026-12-27-decisions-for-the-next-steps.md) · 25 December 2026 · Red · [Issue 57](https://github.com/acasaorg/acasa/issues/57), change 2

## Problem

Some apps need to know their own address, for links in emails. The app format can't express it.

An app also has several addresses at once: a name at home, IP addresses, one or more for each remote access provider. And some apps write whatever the browser sends as `Host` into their links. Somebody could then have a password link sent out that leads to their own server.

**Two parts:** one variable with the main address, and a gateway that refuses a `Host` it doesn't know. The second comes first, because the examples below are safe only behind it.

## One main address

**`${APP_URL}`,** such as `http://acasa.local:8103` or `https://photos.example.org`. No `/` at the end, and the port only when it isn't the usual one. Where it may stand is in [the note about secrets](2026-12-25-app-secrets.md).

All addresses of an app work. The main one is for links that the app writes when nobody is asking.

- **It never comes from a request.**
- **While the server has no name at home, it is the server's IP address,** and follows it when it changes. That is the normal case until [network identity](../architecture/network-identity.md) is built. When the name appears, it replaces the IP address once. From then on, only an admin changes the main address, because a change can break links and passkeys.
- When the main address stops working, for example because a provider is disconnected, it stays, and acasa says so.
- **After a change, only containers restart in which a value changed.** The door is closed meanwhile, and if the health check fails, the old address comes back. During an update or rollback, the change waits.

**Who sends it:** `acasad` knows the addresses, and sends scheme, host and port as separate fields. This is a new request to `acasa-hostd`, which accepts `http` or `https`, a plain host name or IP address and a port number, and builds the text itself. So it can't contain a `$`, a quote or a line break.

**`acasa-hostd` keeps the last address it accepted** for each app, in its own folder and flushed to disk. So it can finish a rollback after a power cut without `acasad`. The address isn't part of the app's folder: it belongs to this server, not to the data. After a restore on another server, the app waits for an address from there.

**Known limit:** an `acasad` that was taken over could send a wrong address, and put false links into emails. Every change is in the audit log of `acasa-hostd`.

## The gateway refuses an unknown `Host`

The gateway isn't on `main` yet. On its branch, it passes `Host` on unchecked. With this note, it compares each request with the addresses of that app, before the app sees it:

| Where a name comes from | Which |
| --- | --- |
| The server | Its host name, alone and with `.local`, and the name that Avahi really uses, such as `acasa-2.local` |
| The network | The present IP addresses of the server, read again when they change |
| Each remote access provider | Its whole list, `urls` in the [contract](2026-12-24-remote-access-contract.md): short and full names, and IP addresses. They count only for requests through that provider |
| An admin | Any other: `server.fritz.box`, `nas.lan`, an own domain, or the address of an own reverse proxy |

- **Compared** without regard to capital letters, a dot at the end and the default port. A name counts at the app's own port. For a reverse proxy, the admin enters the whole address of one app, with its port.
- **An admin adds a name in the settings.** When an admin signs in to acasa at a name that isn't on the list, acasa offers to add it. It never does so by itself: the name came from a request. acasa's own port accepts every name, so there is always a way in to do this.
- **A refusal is `421`, with a page** that names the address and says what to do: "acasa doesn't know this address yet. An admin can add it in the settings." It links to nothing, since the address isn't trusted. Programs get a code.
- The health check doesn't pass the gateway. It sends the main address as `Host`.

**Rejected:**

- **A second variable with all addresses.** An app would restart whenever the router gives out a new IP address. Apps want the list in different forms, and Nextcloud's image reads its list only during an automatic installation.
- **Letting each app check.** Then there is one list for each app, and those that check nothing stay open.
- **Learning names from visitors.** That is the attack itself.

## Worked examples

Read in the documentation and source of the versions of 25 December 2026. **Nothing was started.** Their secrets are in the other note.

| App | Variables | What is special |
| --- | --- | --- |
| Immich 4.0.1 | `IMMICH_CONFIG_SERVER_EXTERNAL_DOMAIN: ${APP_URL}` | Every setting of Immich can be [set this way](https://docs.immich.app/install/environment-variables). Its own settings page then shows it as locked. Without it, links in emails lead to `my.immich.app` |
| Paperless-ngx 3.6.3 | `PAPERLESS_URL: ${APP_URL}`, `PAPERLESS_ALLOWED_HOSTS: "*"`, `PAPERLESS_PROXY_SSL_HEADER: '["HTTP_X_FORWARDED_PROTO", "https"]'` | [`PAPERLESS_URL`](https://docs.paperless-ngx.com/configuration/) alone refuses all other addresses, so `"*"` opens them again. The last one lets it accept forms over HTTPS at any address |
| Nextcloud 35.0.4 | `OVERWRITECLIURL: ${APP_URL}`, `OVERWRITEHOST: unused.invalid`, `OVERWRITECONDADDR: never`, `APACHE_DISABLE_REWRITE_IP: "1"`, `TRUSTED_PROXIES: 172.16.0.0/12` | See below |

Vaultwarden is the opposite case: its `DOMAIN` is one address, and passkeys inside it work only there.

**Nextcloud** trusts only the address of the first visit after its normal setup, and nothing outside can keep that list up to date. When `OVERWRITEHOST` is set, it trusts every host. `OVERWRITECONDADDR` is a condition that never holds, so its links still get the visitor's own address. **This follows from its source and isn't documented,** so any version may change it.

**`TRUSTED_PROXIES` has to be narrow.** Nextcloud skips every trusted address when it looks for the visitor's. With the usual home networks in the list, everybody at home would look like the gateway, and one person's wrong passwords would slow down all. The right value is the gateway's address in the app's own network, which is change 3 of the issue. Until then it is the range that Docker uses first.

- A home network inside that range has the problem described above.
- When Docker has used up the range, it takes `192.168.…`. Nextcloud then doesn't trust the gateway: all visitors look the same, and it doesn't notice HTTPS.

## For the owner to decide

1. **Does the gateway refuse unknown `Host` names?** Recommended: yes, with names that an admin can add. People with a name from their router or an own domain see the page once.
2. **Does Nextcloud ship on this undocumented effect?** Decide only after the test below. If it passes, the test becomes part of every Nextcloud update. If not, Nextcloud waits for starting configuration files, which are part of change 3.

## How do we know it works?

| Rule | Test |
| --- | --- |
| Only known names reach an app | A forged `Host` and `X-Forwarded-Host`, for each row of the table of names. A provider's name on the home network, and another provider's name |
| Nobody is locked out | Capital letters, a dot at the end, the default port, IPv6, a changed IP address, `acasa-2.local`, and a name just added by an admin |
| The address is only text | `acasa-hostd` refuses a `$`, a quote, a line break, a path and another scheme |
| Only the right apps restart | Change the main address, then another one, and compare the start times of all containers |
| It survives a power cut | **VM:** the plug during a change and during a rollback, with `acasad` stopped afterwards. The app has the old or the new address, never none |
| The examples | Each app at two addresses and over HTTPS: sign in, upload, and a password link in an email that leads to an address of this app. Nextcloud also with two visitors, who must count as two |

## When it is built

[apps.md](../architecture/apps.md) gets the variable and the gateway's check. [root-boundary.md](../architecture/root-boundary.md) gets the new request. The screens to add a name and to choose the main address come with the settings of apps.
