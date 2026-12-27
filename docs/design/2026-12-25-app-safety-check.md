# The safety check of apps

Status: check built, questions answered in the [decisions of 27 December](2026-12-27-decisions-for-the-next-steps.md) · 25 December 2026 · Red · [Issue 57](https://github.com/acasaorg/acasa/issues/57)

## Problem

[Spike 1](2026-12-24-one-binary-and-compose.md) decided that `acasa-hostd` accepts only fields on a list, and left open which values are allowed. Issue 57 lists nine changes that ten real apps need. Which of them does the check accept?

**Nothing here was started with Docker.** What Docker does with a file comes from its documentation and from spike 1.

## What was decided for the values

- **Folders are exactly `${APP_DATA}/<name>`, listed under `data`.** The folder above belongs to root, so no app can swap its own for a link. A folder in a folder could be swapped by an app that has both. The name has no dot, so `.acasa`, where the note about secrets keeps them, can't be reached.
- **The check changes one thing:** Docker would make a missing folder, also when a disk isn't there, and the short form of a folder asks for that. Refusing it would refuse every app of the catalogue. So the check turns it off, and `acasa-hostd` makes the folders.
- **The file is checked twice, and the folders before every start.** Docker looks a folder up again after each restart, also when it starts an app by itself after a reboot. `CheckFolders` can't run then. That is safe only as long as an app can't change the folder above its own. So `CheckFolders` asks for root as the owner of every folder up to `/`, and refuses an app folder that anybody else can open: an app could leave a program there that runs with the rights of root.
- **App folders can't be in a folder of the system,** except in `/var/lib/acasa/apps`. This is a net: `acasa-hostd` chooses the place, and no doc has decided it yet.
- **Volumes of Docker are refused,** because they lie outside the folder that a rollback and a backup hold.
- **`$` is only `$$`, `${APP_DATA}` at the start of a folder, or a name that `acasa-hostd` gives, in a value of `environment`.** `environment` is always a map. This fits the proposed secrets, and today `acasa-hostd` gives no names.
- **Ports come only from `app.yaml`.** The web page listens on `127.0.0.1`. The others are open for the network under the same number, never 22, 80, 443 or 8100 to 8999. Acasa and SSH can use other ports, so `acasa-hostd` passes the real ones, and they are refused too.
- **Everything is counted before `compose-go` reads the file.** It walks every way through `depends_on` and ignores a time limit: 41 services in 5.5 KB took 7 seconds, and 61 would take hours.
- **Nothing lies over `/proc`, `/sys`, `/dev` or the whole container,** neither a folder nor `tmpfs`. No app needs it, and containers have escaped that way. The check sees only the text and can't look into an image: when an image has a link, such as `/x` to `/proc`, a folder at `/x` is accepted, and only Docker itself protects against it.
- **Limits that no other doc has:** 32 KiB for the file, 16 services, 32 entries of `depends_on`, 256 variables, 256 MiB for each `tmpfs`, which needs a size, 512 MiB of shared memory for each service, 1 GiB for both kinds together, up to 10 minutes to stop, and up to 1 hour for each time of a health check. They are easy to raise when an app shows that it needs more.

**Rejected:** settling folders by following links and comparing. The result is right only for that moment.

## One list for both checks

`internal/apps/testdata/cases.yaml` holds good and bad files, each with the reason for a refusal. The header explains the format.

- **`acasa` owns the list,** because its check protects the server. `acasa-apps` keeps a copy as `tools/cases.yaml`. A target `make cases` there copies it from the `acasa` next to it, as `make texts` does for translations.
- A test in `acasa-apps` reads each case with its YAML library, puts it into the example that `tools/tools.test.ts` has already, and calls `check()`. It compares only accepted or refused. A file that can't be read is refused.
- **Today the check there accepts 52 of the 111 files that have to be refused,** and refuses none that should pass: anchors, aliases and types of YAML (7), `$` (10), folders over the container or the kernel (6), labels (2), memory (12), times (6), ports (4), the number of services and dependencies (2), and exceptions (3). It needs the text of the file for aliases, because its library has already replaced them.

## Issue 57, for the owner to decide

Everything in this table is refused until it is decided.

| Change | Recommendation |
| --- | --- |
| 1. Secrets | Its own note. The check is ready for the names |
| 2. The app's address | Its own note. The same |
| 3. The gateway's address, and a starting configuration file | Give the address as a name in `environment`, fixed for each app's network. Write no configuration files: they would be a second, unchecked way into an app. Look at Home Assistant alone |
| 4. Folders that the user chooses | Yes, but only shared folders, chosen by an admin from a list. See below |
| 5. GPU | Never `devices` in a Compose file. `gpu` in `app.yaml` already says that an app wants one. `acasa-hostd` adds `/dev/dri/renderD*` itself when the user agrees, for one service that `app.yaml` names |
| 6. Settings | The same way as secrets: the names of the JSON Schema with a prefix, `${SETTING_TIMEZONE}`, only in values of `environment` |
| 7. `hostname` | Yes, as plain text of letters, digits and `-`. It has no power over the server |
| 8. Health check | Follow no redirects. Say in `app.yaml` which path counts before the first setup |
| 9. More than one web port | Yes, when Silo is added. Each needs a port of the gateway, so it changes the gateway more than the check |

**Shared folders** need these rules, and storage has to decide first which folder holds everybody's files:

- `app.yaml` names what it wants, such as `media`, and whether it may write. The Compose file uses that name and never a path.
- `acasa-hostd` accepts only a real folder below that one folder, never the folder itself, `/`, a folder of the system or of another app.
- **People can swap folders there, unlike in an app's own folder.** So checking a path isn't enough. Mount the shared folder itself, which only root can swap, and no folder inside it.
- They are never part of a rollback.

## Exceptions, for the owner to decide

The format of the catalogue lets `app.yaml` ask for an exception: all rights (`privileged`), the Docker socket, or the network of the server. The author of the app writes that file, so only the review and the signature of the catalogue would stand between an app and the server. **The check refuses all three, whatever `app.yaml` says.** No app of the catalogue asks for one today.

The owner decides for each kind:

- **All rights and the Docker socket: may an app ever have them?** Such an app can do what root can, and nothing else in this note protects against it. Recommendation: none in the first release.
- **The network of the server: may an app have it?** Its page is then open for the whole network and not behind the gateway, against the rule in [apps.md](../architecture/apps.md). Recommendation: decide with Home Assistant, and never for an app without its own sign-in.
- **If yes, where is it written down?** Recommendation: as a list of app, service and kind in `acasa-hostd`, not only in `app.yaml`. Then each new one is a change to the root boundary, with its review.

**One more question:**

- **Two apps can get the same container name:** `home` with a service `assistant-db`, and `home-assistant` with `db`. The second one wouldn't start. Recommendation: `tools/check.ts` compares all apps of the catalogue.

## How do we know it works?

The tests are listed in [apps.md](../architecture/apps.md). When apps can be installed, a virtual machine has to show with real Docker: a missing folder stops the start, a folder swapped for a link is found, the web page can't be reached from the network, and a container sees exactly the values that were checked.
