# Secrets of an app

Status: goes ahead as recommended, see the [decisions of 27 December](2026-12-27-decisions-for-the-next-steps.md) · 25 December 2026 · Red · [Issue 57](https://github.com/acasaorg/acasa/issues/57), change 1

## Problem

Immich, Paperless-ngx, Nextcloud and Silo need a password or key that nobody else has. The app format can't express one.

**A database keeps the password it was created with.** Postgres reads `POSTGRES_PASSWORD` only while its data folder is empty. A lost or newly made secret locks people out of data that is still there.

## In the catalogue

```yaml
# app.yaml
secrets: [SECRET_DATABASE]

# compose.yaml, under a service
environment:
  DB_PASSWORD: ${SECRET_DATABASE}
```

| Name | Where it may stand |
| --- | --- |
| `${APP_DATA}` | At the start of a volume's source, as today |
| `${SECRET_…}`, listed under `secrets` | In values of `environment`, also inside a longer text such as a database URL |
| `${APP_URL}`, in [a note of its own](2026-12-25-app-address.md) | In values of `environment` |

**The rule for every `$`,** in `tools/check.ts` and in `acasa-hostd`, for the whole file except comments:

1. In a value, `$$` is a plain `$`. Any other `$` must begin exactly `${NAME}`, with a name from the table, in its place. So a secret never stands in `command`, where every user of the server could see it.
2. No field name contains a `$`. `environment` is always a map: in a list, `- DB_${SECRET_A}=1` would put the secret into a name.
3. Each listed secret is used, and each used one is listed.

Both checks are tested with the same good and bad files. In `acasa-hostd` the rule runs before `compose-go`, which would leave an unknown name empty. No secret contains a `$`, so nothing is replaced twice.

## Making and keeping it

**`acasa-hostd` makes it.** `acasad` faces the network, and learns only the names.

**The value** is Go's `crypto/rand.Text()` twice: today 52 characters, only `A` to `Z` and `2` to `7`. Nothing needs escaping, Immich asks for letters and digits only, and Silo for at least 32 characters.

**It lives with the data that it opens:**

```
<folder of the app>/     root, 0700
  .acasa/app.json        root, 0600: app, version, secrets, unfinished, checksum
  .acasa/catalogue/      the signed files, one folder per version
  database/  library/    what the containers mount
```

- **The folder is made under a temporary name,** filled, flushed and then renamed. So a missing `app.json` is always damage.
- **Containers can't reach `.acasa`.** A data folder has no dot in its name, and is **never a link.** Otherwise a prepared backup could point `database` at `.acasa`.
- Both parts may come from a backup, so they are checked like input from outside: the right app, 32 to 128 letters and digits, a size limit, and the catalogue's signature.

**Rejected:**

- **A folder of `acasa-hostd`.** A rollback or a new server would bring back the data without its secret.
- **Calculating it from one main key.** Losing that key locks every app.
- **Encrypting the file.** The key would lie next to it.

## The first start

Postgres takes its folder as ready once one file exists, and that is before it has made the app's database. After a power cut in between, it skips the rest at every later start, and the app never works.

**So a new installation is marked `unfinished` until the first health check passes.** The mark is taken away, and flushed, before the door opens. When `acasa-hostd` continues or repeats an unfinished installation, it stops the containers, empties the data folders, and starts again with the same secrets.

**Data that existed before is never emptied:**

- Only making a new folder sets the mark, never when a folder of this app exists.
- A restore removes the mark before anything starts.
- An app with the mark gets no backups or updates.
- Emptying touches only the data folders listed in the kept catalogue files, and follows no links.

The gateway let nobody in yet. An app's own ports are open, but nobody has set it up. So the health check must pass before a person has done that. AdGuard Home's can't yet (change 8 of the issue).

## The life of a secret

**An existing value is never replaced.** When a name is missing, the version in `app.json` and its kept catalogue files decide:

| The missing name | What happens |
| --- | --- |
| The kept version already lists it | Damage. Refuse, and say that the data is unchanged and which backup may help |
| Only the newer version lists it | It is new. Make it, after the rollback point |

A damaged `app.json` is refused, and so is starting an older version, except in a rollback.

| Event | What happens |
| --- | --- |
| Update | Rollback point first. Then the new catalogue files are written, then `app.json` with the new version and names. Then the new version starts |
| Reinstall over kept data, or restore, with a newer version | **It is an update,** with a rollback point first |
| A name disappears from the catalogue | It stays in `app.json`. A later version may need it |
| Uninstall | Data and secrets are kept or deleted together |

**A rollback needs no help from `acasad` or the internet,** also after a power cut in the middle. The whole folder comes back, with data, secrets, version and catalogue files, and `acasa-hostd` keeps the [last accepted address](2026-12-25-app-address.md). It makes the Compose file again from both. The old images stay as long as the rollback point. The signature has to cover one version of one app by itself.

**Renaming a secret makes a new one,** and locks people out. The catalogue's upgrade test finds that.

**A secret can't be changed in this version.** A database must change it inside and in the file at the same moment, which needs a hook for each app. acasa doesn't show it either.

## Where else it shows up

| Place | Who can read it |
| --- | --- |
| The resolved Compose file | Root. The folder is `0700`, the file `0600` |
| `docker inspect`, and Docker's own files | Root and the group `docker` |
| The environment of the running program | Root, the app, and **a Linux user with the same user and group number as the container's**. 1000 is usual for both |
| The app's own data, such as `config.php` of Nextcloud | Whoever may read that folder |

It never reaches `acasad`, a log or the support bundle:

- No request returns a value.
- **`acasa-hostd` answers with codes, never with Compose's text,** which can repeat a part of the file.
- As a second net, it replaces the app's known secrets in the app's log.
- The [bundle](../architecture/diagnostics.md) takes only listed fields, and none of these is listed.

## For the owner to decide

**Are secrets in environment variables acceptable?** Recommended: yes. The price is the third row above. The alternative is a file for each secret, which all three apps below can read. But each container's own user must be able to open it, and it can't be part of a URL. Changing later needs no new secrets.

## Worked examples

Read in documentation and source. **Nothing was started.**

| App | Variables | What is special |
| --- | --- | --- |
| Immich 4.0.1 | `DB_PASSWORD` for the server, `POSTGRES_PASSWORD` for the database: one secret | [Its docs](https://docs.immich.app/install/environment-variables) |
| Paperless-ngx 3.6.3 | `PAPERLESS_DBPASS` and `POSTGRES_PASSWORD`: one secret. `PAPERLESS_SECRET_KEY`: another | It refuses to start without the key. [Its docs](https://docs.paperless-ngx.com/configuration/) |
| Nextcloud 35.0.4 | `POSTGRES_PASSWORD` for both: one secret | At setup it makes a database user of its own, and keeps the password in `config.php`. [Its image](https://github.com/nextcloud/docker#readme) |

## How do we know it works?

| Rule | Test |
| --- | --- |
| A power cut leaves no broken app | **VM,** with Immich: pull the plug at many moments of an installation, also between Postgres' own steps. The app starts afterwards |
| Existing data is never emptied | The same over kept and restored data, and with a backup that contains the mark: every file is still there |
| A secret is never replaced | Delete, empty and damage `app.json`, and take one name out: nothing starts, and the data is unchanged |
| It travels with the data | **VM:** update and rollback on Btrfs and ext4, with the plug pulled during the rollback and no internet. Reinstall and restore, each with a version that has one more secret |
| It stays secret | Install, break and update an app that prints its secret. Search `acasad`'s database, every log and the bundle |

## When it is built

[apps.md](../architecture/apps.md), [app-updates.md](../architecture/app-updates.md), [root-boundary.md](../architecture/root-boundary.md) and [backups.md](../architecture/backups.md) get the rules. In `acasa-apps`, the schema, `tools/check.ts` and `app-format.md` change together.
