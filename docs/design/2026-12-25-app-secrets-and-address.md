# Secrets and the address of an app

Status: proposed · 25 December 2026 · Red · [Issue 57](https://github.com/acasaorg/acasa/issues/57), changes 1 and 2

## Problem

Immich, Paperless-ngx and Nextcloud need a password or key that nobody else has. Some apps also need to know their own address, for links in emails. The app format can express neither.

The secret is the dangerous half. **A database keeps the password it was created with.** Postgres reads `POSTGRES_PASSWORD` only while its data folder is empty. So a lost or newly made secret locks people out of data that is still there.

**In this note:** secrets made by the server, and one address per app. **Not here:** how the user's `settings` reach a container, starting configuration files, and passwords that a person has to see.

## In the catalogue

`app.yaml` declares, `compose.yaml` uses:

```yaml
# app.yaml
secrets:
  - name: SECRET_DATABASE
    purpose: Between Immich and its database
```

```yaml
# compose.yaml, under a service
environment:
  DB_PASSWORD: ${SECRET_DATABASE}
```

| Name | Who gives the value | Where it may stand |
| --- | --- | --- |
| `${APP_DATA}` | `acasa-hostd` | At the start of a volume's source, as today |
| `${SECRET_…}` | `acasa-hostd`, declared under `secrets` | In values of `environment`, also inside a longer text such as a database URL |
| `${APP_URL}` | `acasa-hostd`, from the address that `acasad` sends | In values of `environment` |

The prefix is part of the name, so a secret, an address and a later setting can never be mixed up.

**The rule for every `$`,** in `tools/check.ts` and in `acasa-hostd`, for the whole file as YAML reads it, comments aside:

1. No name of a field contains a `$`.
2. In a value, `$$` is a plain `$`. Any other `$` must begin exactly `${NAME}`, with a name from the table, in its place. So `$NAME`, `${NAME:-default}`, `${NAME:?text}` and an unknown name are refused.
3. Each declared secret is used, and each used one is declared.

- **A secret isn't allowed in `command`, `entrypoint`, `healthcheck` or `labels`.** Every user of the server can see the arguments of a running program.
- **Both checks run on the same list of good and bad files.** It lives in `acasa-apps`. `acasa` keeps a copy and tests that both agree.

**In `acasa-hostd`,** rule 2 runs before `compose-go`, which would only warn about an unknown name and leave it empty. `compose-go` then gets exactly these values and no environment. The result is written with every `$` in values doubled, read again and compared, as [decided](2026-12-24-one-binary-and-compose.md). Neither a secret nor an address can contain a `$`, so nothing is replaced twice.

**Rejected:**

- **Files instead of environment variables,** with Compose `secrets` or `DB_PASSWORD_FILE`. All three apps can read them, and `docker inspect` wouldn't show the value. But the file has to be readable by each container's own user, it can't be part of a URL, and Compose `secrets` are refused today. Whoever can use `docker inspect` is root anyway. It can be added later without new secrets.

## Making and keeping a secret

**`acasa-hostd` makes it.** `acasad` faces the network and never learns the value, only that the app has one.

**The value** is Go's `crypto/rand.Text()` twice: today 52 characters, only `A` to `Z` and `2` to `7`, at least 256 bits. Nothing in it needs escaping in a URL, YAML or a shell. Immich asks for letters and digits only, and Silo for at least 32 characters. It is always written to YAML in quotes.

**It lives with the data that it opens:**

```
<folder of the app>/            root, 0700
  .acasa/secrets.json           root, folder 0700, file 0600
  database/  library/  …        what the containers mount
```

- `.acasa` can't be mounted, because the name of a data folder has no dot. A container never sees the folder above its own.
- **The file is written and flushed before the first container starts.** So there is never data without its secret, also after a power cut.
- **Every app gets the file, also with no secrets in it.** Then a missing file always means that something is wrong.
- It holds a format number, the app's ID, and the names with their values. `acasa-hostd` reads it as strictly as input from outside, because it may come from a backup: the right app, known names, 32 to 128 letters and digits, and no links.

**Rejected:**

- **A folder of `acasa-hostd`, such as `hostd/state`.** Then the secret and the data travel separately. A rollback, a restored disk or a new server would bring back one without the other. The proposed restore of acasa itself may also start with an empty `state`.
- **Calculating it from one main key of the server.** Nothing to store for each app, but a lost main key locks every app, and a backup of one app isn't complete.
- **Encrypting the file.** The key would lie next to it. Whoever reads the disk can read the photos too. Backups are encrypted.

## Where else it shows up

| Place | Who can read it |
| --- | --- |
| The resolved Compose file | Root. The folder is `0700`, the file `0600` |
| `docker inspect`, and Docker's own files | Root, and members of the group `docker`, who are as good as root |
| The environment of the running program | Root, the app itself, and **possibly a Linux user of the server with the same user number as the container's** |
| The app's own data, such as `config.php` of Nextcloud | Whoever may read that folder |

The third row can't be avoided with environment variables. The first person on a server usually has number 1000, and so does Paperless-ngx in its container.

**It never reaches `acasad`, a log or the support bundle:**

- Answers of `acasa-hostd` hold names, never values. There is no request that returns one.
- Compose can repeat a part of the file in an error. So `acasa-hostd` sends a code and its own details, never Compose's text.
- When it passes on the log of an app, it replaces every known secret of that app. This is a second net: an app can print its secret in another form.
- The [bundle](../architecture/diagnostics.md) takes only listed fields. Neither file is on the list.

## The life of a secret

**The one rule: `acasa-hostd` never replaces a value, and never makes a missing one for data that exists.** The only exception is a name that a new version adds.

| Event | What happens |
| --- | --- |
| Install, no data | Make the file, flush it, start |
| Install over kept data | Use the kept file. If it is missing or damaged, refuse, and say that the data is unchanged and which backup may help |
| Start, restart, new address | Use the file. A missing name is an error |
| Update | Values stay. **A new name gets its value after the rollback point and before the new version starts** |
| A name disappears from `app.yaml` | It isn't given to the app any more, but stays in the file. A later version may need it |
| Rollback | Data and file come back together, because the rollback point holds the whole folder of the app. The Compose file isn't brought back but made again, from the old version, these secrets and **today's** address |
| Uninstall, keep the data | The file stays with it |
| Uninstall, delete the data | The file goes with it. Rollback points and backups still hold both, for as long as they exist |
| Restore to a new server | An app's backup is its whole folder, so the old secret arrives with the data. The address is the new server's |

- **Renaming a secret is a new secret,** and locks people out. The [upgrade test](https://github.com/acasaorg/acasa-apps/blob/main/docs/testing-an-update.md) of the catalogue finds that, because it updates an app with data in it.

**A secret can't be changed in this version.** For a database, the change must happen inside the database and in the file at the same moment. For Paperless-ngx it ends sessions, and for Silo it makes saved credentials unreadable. A button that is right for one app destroys another. It needs a hook for each app, and a rollback point first.

## The address

**One variable: `${APP_URL}`, the main address,** such as `http://acasa.local:8083` or `https://photos.example.org`. No `/` at the end, and the port only when it isn't the usual one.

An app has several addresses at the same time: the name at home, an IP address, one for each remote access provider. **All of them work. The main one is only for links that the app writes when nobody is asking,** as in an email.

- **At first it is the name at home with the app's port.** An admin can choose another one that the gateway already serves. acasa suggests one with HTTPS when it appears, and never switches by itself: that would restart apps, and break passkeys and links.
- **When the main address stops working,** for example because a provider is disconnected, it stays, and acasa says so.
- `acasad` knows the addresses, and sends scheme, host and port as separate fields. `acasa-hostd` accepts `http` or `https`, a plain host name or IP address, and a port number, and builds the text itself.
- **Known limit:** an `acasad` that was taken over could send a wrong address, and so put false links into emails. Every change is in the audit log of `acasa-hostd`.

| What changes | What happens |
| --- | --- |
| The main address: another choice, port, name or HTTPS | Only apps that use `${APP_URL}` restart, and only their containers in which a value changed. The interface names them first |
| Any other address, also a new IP address | Nothing restarts |
| During an update or rollback | The change waits until it is finished |

A restart for a new address closes the door of the app, as in an update, and runs the health check. If that fails, the old address comes back. It needs no rollback point, because the version stays the same.

### A visitor's `Host` is never the source

Some apps write whatever the browser sends as `Host` into their links. Somebody could then have a password link sent out that leads to their own server. So:

- `${APP_URL}` never comes from a request.
- **The gateway refuses a `Host` that isn't an address of this app,** with `421`, before the app sees it. It knows its names, the server's present IP addresses and what each provider has published. A request through a provider must carry the name published there. This is new: today the gateway passes `Host` on unchecked.
- The health check doesn't pass the gateway. It sends the main address as `Host`.

**Rejected: a second variable with all addresses, `${APP_HOSTS}`.** An app would restart whenever the router gives out a new IP address, and refuse people until then. Apps want the list in different forms, and Nextcloud's image reads it only at the first installation. With the check in the gateway, the apps can accept every host, and there is one list instead of one for each app.

## Worked examples

Only the parts that matter here, with the versions of 25 December 2026. Compared with each project's documentation and source. **Nothing was started.**

### Immich 4.0.1

```yaml
immich-server:
  environment:
    DB_PASSWORD: ${SECRET_DATABASE}
database:
  environment:
    POSTGRES_PASSWORD: ${SECRET_DATABASE}
    POSTGRES_USER: postgres
    POSTGRES_DB: immich
```

- The server takes `postgres` and `immich` as its own defaults, and finds the database under the name `database`. [Its variables](https://docs.immich.app/install/environment-variables)
- **`${APP_URL}` doesn't help it.** The address for its emails is "External domain" in its own settings, and no environment variable sets that one alone. Until an admin fills it in, links in emails lead to `my.immich.app`, a page of the Immich project. acasa can only show the address to copy.

### Paperless-ngx 3.6.3

```yaml
webserver:
  environment:
    PAPERLESS_SECRET_KEY: ${SECRET_KEY}
    PAPERLESS_DBENGINE: postgresql
    PAPERLESS_DBHOST: db
    PAPERLESS_DBPASS: ${SECRET_DATABASE}
    PAPERLESS_URL: ${APP_URL}
    PAPERLESS_ALLOWED_HOSTS: "*"
    PAPERLESS_PROXY_SSL_HEADER: '["HTTP_X_FORWARDED_PROTO", "https"]'
db:
  environment:
    POSTGRES_USER: paperless
    POSTGRES_DB: paperless
    POSTGRES_PASSWORD: ${SECRET_DATABASE}
```

- It refuses to start without `PAPERLESS_SECRET_KEY`. [Its settings](https://docs.paperless-ngx.com/configuration/)
- **`PAPERLESS_URL` alone would close every other address,** because it also limits the allowed hosts to that one. `"*"` opens them again, and is safe only behind the check in the gateway.
- The last line lets it accept forms over HTTPS at an address that isn't the main one.

### Nextcloud 35.0.4

```yaml
app:
  environment:
    POSTGRES_HOST: db
    POSTGRES_DB: nextcloud
    POSTGRES_USER: nextcloud
    POSTGRES_PASSWORD: ${SECRET_DATABASE}
    OVERWRITECLIURL: ${APP_URL}
    OVERWRITEHOST: unused.invalid
    OVERWRITECONDADDR: never
    APACHE_DISABLE_REWRITE_IP: "1"
    TRUSTED_PROXIES: 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16
db:
  environment:
    POSTGRES_DB: nextcloud
    POSTGRES_USER: nextcloud
    POSTGRES_PASSWORD: ${SECRET_DATABASE}
```

- With the database set, the first visitor only chooses the admin's name and password. [Its image](https://github.com/nextcloud/docker#readme)
- **During this setup, Nextcloud makes a database user and a password of its own** and keeps them in `config.php`, together with a key for its data. Our secret then only opens the database for its administrator. `config.php` lies in the app's folder, so it travels along.
- **Its list of trusted addresses can't be kept up to date from outside.** The image reads `NEXTCLOUD_TRUSTED_DOMAINS` only during an automatic installation, which needs an admin password that somebody has to be shown. After the normal setup, only the address of the first visit is trusted.
- The two lines with `unused` and `never` solve that. A set `overwritehost` makes Nextcloud trust every host, and the condition never holds, so its links keep the visitor's own address. **This follows from its source and isn't documented.** If the test below fails, Nextcloud waits for starting configuration files (change 3 of the issue).

Vaultwarden is the opposite case. Its `DOMAIN` is one address, and passkeys inside it work only there.

## How do we know it works?

| Rule | Test |
| --- | --- |
| Every `$` is known | The shared list: unknown, undeclared, unused, `$NAME`, `:-`, `:?`, a secret in `command` and `labels`, `$` in a name, `$$` that must stay. Both checks give the same answer |
| Nothing is replaced twice | Values with `$$` next to a secret, written, read again and compared, and seen inside a real container |
| The value fits everywhere | 10,000 values through a URL, YAML and a shell come back unchanged. A real Postgres accepts one inside a URL |
| No data without its secret | **VM:** power cut at every step of an installation. Afterwards the app starts, or there is no data |
| A secret is never replaced | Delete, empty and damage the file, with data there: install, start and update refuse, and the data is unchanged |
| It travels with the data | **VM,** with Immich: update and rollback on Btrfs and ext4, uninstall and reinstall, restore to an empty server. The photo is there each time |
| A new version adds one | Update, let the check fail, update again: the old version works in between, and no value is left over |
| A file from outside, and closed files | Links, another app's ID, a `$`, a line break and 10 MB in `secrets.json` are refused. The user `acasa` can read neither the file nor the resolved Compose file |
| It stays secret | Install, break and update an app, then search all answers to `acasad`, its database, every log and the bundle for the value. Compose errors and an app that prints it are included |
| The address is only ours | A forged `Host` and `X-Forwarded-Host` never reach an app, for each kind of address. A `Host` with a `$`, a quote or a line break is refused by `acasa-hostd` too |
| Only the right apps restart | Change the main address, then the IP address, and compare the start times of all containers |
| The examples | Each app at two addresses and over HTTPS: sign in, upload, and a link in an email that leads to the main address |

## When it is built

[apps.md](../architecture/apps.md), [app-updates.md](../architecture/app-updates.md), [root-boundary.md](../architecture/root-boundary.md) and [backups.md](../architecture/backups.md) get the rules. In `acasa-apps`, the schema, `tools/check.ts` and `app-format.md` change together. The check of `Host` in the gateway comes first, because `"*"` in an app is safe only behind it.

## Still open

- Where the folders of apps are, and whether each is a Btrfs subvolume of its own. This note only needs one folder that is saved and restored as a whole.
- Whether an owner should be able to see a secret, for example to repair a database by hand. Root can read the file today.
- What the main address is on a server without a name at home. An IP address works, but changes.
