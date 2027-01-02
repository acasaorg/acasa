# The store really runs an app

Status: agreed · 2 January 2027 · Red · [Roadmap Task 2](../../ROADMAP.md)

## Goal

An admin presses "Install" on Uptime Kuma in the store, sees that it is being installed, and then sees it running. They can stop it, start it and uninstall it. Today these buttons only save a setup in `acasa.db`, and nothing runs.

Members see which apps are installed and whether they run. They can't change anything.

## Out of scope

- Opening the app (Task 3). Until the gateway knows an app, there is no "Open" button.
- Deleting an app's data (Task 3). Uninstalling keeps the data, and says so. `acasa-hostd` still deletes data when `acasad` asks with `delete_data`, without a password. `acasad` never asks for it, and Task 3 brings the password.
- Updating and going back (Task 4). An installed app shows its own version, and no promise of an update.
- Settings, secrets and apps with several containers (Task 8), and custom Compose (v1.1).
- The real signing key and where the real list is published (Task 6).

## Options and decision

### 1. How `acasad` gets the signed files

`acasa-hostd` wants the signed list, `manifest.json` and `compose.yaml` of an app, byte for byte.

- **Chosen: `acasad` loads them from the website with the releases, when it needs them.** `channel.Built().Site` is that address, and `--releases` sets another for tests. The files are `apps/index.json` (the signed list), `apps/<id>/<version>/manifest.json` and `apps/<id>/<version>/compose.yaml`. The list is loaded when an admin opens the store, at most every ten minutes, and stays in memory. An answer waits at most 0.3 seconds for it, because the home page needs it too, and the page asks again every 2 seconds while it is on its way. The other two files are loaded when somebody installs. It uses the client of `internal/channel`, which follows no redirects and says nothing about this server. Each file has the size limit of `acasa-hostd`.
- **Inside the program, like today's starter list:** no download, but a signed list is valid for at most 14 days, and the rules want updates of apps without a release of acasa. It would be thrown away in Task 6.

`acasad` checks the signature and the digests too, only to give a clear error early. What counts is the check in `acasa-hostd`.

The starter list stays what the store **shows**: names, pictures and texts. It isn't signed, so nothing of it is ever run. The version comes from the signed list: the newest one that isn't blocked and that is released to everybody. It is saved in the job, so a job that runs again never takes another one.

"Install" is there only for an app that this signed list offers. Most apps of the starter list aren't in it yet, and say so.

A build without a key or a website, which is every real one until Task 6, shows no "Install" button, but one sentence: apps can't be installed with this version yet.

### 2. What is true about an app

- **Chosen: only `acasa-hostd` knows what is installed and what runs.** A new request `ListApps` answers for all apps at once, like `GetApp`, and says in addition whether an app was removed, which `GetApp` can't say while Docker is down. One damaged app doesn't spoil the answer for the others. `acasad` saves nothing about an installed app, because names and pictures come from the starter list.
- **A row in `app_stacks`, kept in step:** every power cut between the two writes needs a repair, and the old rows of saved setups look the same as new ones.
- **`GetApp` for each app:** asks Docker twice for each app on each look at the store, and misses an app that the store no longer lists.

When `acasa-hostd` can't be reached, the store still opens, and the state of every app is `unknown`.

### 3. How long work runs

Installing takes minutes, so it is a job of `internal/jobs`, like an update of acasa. All four are: `install-app`, `start-app`, `stop-app`, `remove-app`, with the subject `app:<id>`. So two people can't change one app at once, a page that is loaded again still shows it, and it is in Activity.

All four run again after a restart of `acasad`. Each first asks how the app is, and does only what is missing:

| Job | The app is | Then |
| --- | --- | --- |
| Install | Healthy once, and runs | Nothing |
| | Healthy once, stopped or removed | `StartApp` with the files that are still there. So the version of its data stays, also when the list has a newer one. Only if that fails to start, perhaps because its image is gone: `InstallApp` with the same version |
| | Never healthy, also when it runs, or not there | `InstallApp` |
| Start | Removed or not there | `app_not_installed`. A page that is still open can't bring an app back |
| Stop, remove | Already so | Nothing |

`acasa-hostd` says `BUSY` while it still ends the work of an `acasad` that stopped, which can take two minutes, and `UPDATE_OPEN` while acasa itself is updated. The job waits up to ten minutes for both.

A job needs a little space in `acasa.db`. When the disk is completely full, nobody can press a button until some space is free. That is the same for all jobs.

No progress bar in this version: the page says what happens, without a number that would be a guess.

### 4. What happens with the editors

- **Chosen: remove the screens for custom apps, `.env`, Compose, export, import and going back, and refuse what they called.** The routes stay in the description of the API, marked as deprecated, because `make check-contracts` lets nothing disappear without a new version. Whoever calls one that changes something gets `501 app_setup_unavailable`. This also ends that the store saves apps which ask for full rights, and that errors repeat what somebody typed. Reading the export still works. The functions in `internal/appstore` stay for v1.1, as the roadmap says, and the screens are in git's history.
- **Hide them behind a switch:** they would still be loaded, translated and tested, for something that nobody can use.

Export and import go too, although `design-system.md` kept them: no app has a setup that could be exported before Task 8.

The remote access page saves a setup for Headscale with `InstallFromCatalogue` and `SaveConfig`. That stays as it is until Task 11. But the store doesn't call it "Installed" any more, because it never ran.

## Thinnest version

| Layer | Change |
| --- | --- |
| `acasa-hostd` | `ListApps`, which only reads |
| `internal/channel`, `internal/catalogue` | Load a small file, and name the newest version of an app |
| `internal/appstore` | Loads the signed files, has the four jobs, and joins the store with `ListApps` |
| API | `POST /api/v1/store/apps/{id}/jobs` with `install`, `start`, `stop` or `remove` answers `202` with the job. Only admins. Both reading routes get `state`, `can_install`, and for admins the newest job of the app. The list says how the signed list is |
| Web | "Install", then "Installing…", then "Running" with "Stop", or "Stopped" with "Start". "Uninstall" in the menu. The page follows the live events of the job |
| Tests | `testsite` signs Uptime Kuma, and Jellyfin with full rights, which must be refused. With the test key, for `make e2e` and the virtual machine |

`state` is one of `not_installed`, `removed` (its data is kept), `unfinished`, `damaged`, `running`, `stopped`, `docker_unavailable` and `unknown`. An app treats another value like `unknown`.

Errors are codes, never text from Docker, from Compose or from the request: `docker_unavailable`, `app_busy`, `app_not_installed`, `no_space`, `app_untrusted`, `app_blocked`, `app_unsafe`, `app_not_supported`, `app_not_available`, `app_download_failed`, `app_start_failed`, `app_unhealthy`, `app_damaged`, `app_list_unreachable`, `app_list_untrusted`, `app_other_version`, `audit_log_broken`, `updating`, `host_unavailable`. The reason of `acasa-hostd` is in its audit log.

## How it fails

| When | Then | Lost data |
| --- | --- | --- |
| **Power cut while installing** | The job runs again. `InstallApp` empties the folders of an app that was never healthy, and continues with one that was | No, the app never ran |
| **Power cut after `acasa-hostd` is done, before `acasad` knows** | The job runs again and finds the app running | No |
| **`acasa-hostd` still works on the app when `acasad` is back** | It answers `BUSY`, and the job waits | No |
| **No internet** | `app_list_unreachable`, or `app_download_failed` for the image. Starting and stopping still work | No |
| **Disk full** | `acasa-hostd` refuses before it starts. | No |
| **Docker is down** | `docker_unavailable`. The store opens, and says it | No |
| **Two admins at once** | The second gets `app_busy` | No |
| **The list is wrong, old or for an unsafe app** | Nothing starts. `acasa-hostd` refuses and writes it down | No |
| **`acasad` was taken over** | It can start and stop signed apps and remove their containers, and until Task 3 also their data | Possible until Task 3 |

## Done when

In a virtual machine with Docker, and with `--fake` in `make e2e`:

1. An admin installs Uptime Kuma from the store and sees it running. `curl` on the server gets its page.
2. They load the page again in the middle, and it still says "Installing…".
3. Stop, start and a restart of the server keep the account of Uptime Kuma.
4. Uninstalling removes the container and keeps the data. Installing again finds it.
5. An app with full rights, correctly signed, is refused with a clear text.
6. Jellyfin, which the signed list of the test offers with full rights, is such an app. An app that it doesn't offer has no button.
7. No screen offers custom Compose, `.env`, export, import or going back.
8. A member sees "Running" but no buttons, and gets `403`.
9. A build without the test key shows no "Install" button.

## What the checks found

Three agents of two models read the first version. They agreed on the way, and found what is corrected above: installing again after a newer release would have been refused, "running" isn't the same as "healthy once", a removed app looked installed while Docker was down, a job that ran again could have taken another version, and the row in `app_stacks` wasn't needed. One wanted `delete_data` refused at once. Task 1 promises and tests it, and Task 3 follows directly, so it waits for the password there.
