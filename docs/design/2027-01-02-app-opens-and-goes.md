# An app opens, and goes without leaving anything

Status: agreed · 2 January 2027 · Red · [Roadmap Task 3](../../ROADMAP.md)

## Goal

After "Install", Uptime Kuma has an "Open" button that leads to it through the gateway, on its own port and only for people who may use it. An admin lets members in. An admin can also delete an app with its data, with their password, and then nothing of it is left on the disk.

## Out of scope

- Updating and going back (Task 4). The gateway can already hold a door closed for that.
- Saving the data before it is deleted (Task 5). Until then the page says that it can't come back.
- HTTPS for apps (Task 11), names of their own instead of ports, and apps without a browser.
- Cookies that an app's own scripts must read. Uptime Kuma has none, and `app.yaml` can't name them yet. Task 8 adds that with the first app that needs it.
- Apps that publish through a remote access provider (Task 7).

## Options and decision

### 1. Who tells the gateway

- **Chosen: one function in `internal/appstore`, `settle`, makes the gateway match what `acasa-hostd` says about one app.** It can run as often as it likes:

  | `acasa-hostd` says | Then the gateway |
  | --- | --- |
  | Runs, was healthy once and isn't removed | `Add` with the port that `acasa-hostd` chose on `127.0.0.1`, and `Open` |
  | Removed, or not there | `Remove`, which also takes the app away from all members |
  | Anything else, such as stopped, damaged or Docker is down | Nothing. A door that is open stays open, and the visitor reads that the app doesn't answer |

  Every job ends with it, also one that failed or that had nothing to do. So "Start" on an app that runs but can't be opened does the missing step.
- **The gateway asks `acasa-hostd` for each request:** always right, but every picture of a page would wait for root's program, and its failure would close every app.

Stopping, uninstalling and deleting begin with `Close`, which waits at most 10 seconds for the people inside, so that the app isn't stopped while it saves something for them. They go on also when somebody is still inside after that, or when the gateway doesn't know the app. Only an update (Task 4) may not.

When `acasad` starts, it settles every app in the background, and repeats that until `acasa-hostd` and Docker have answered. That opens an app after a power cut in the wrong moment, and repairs an `acasa.db` that came back from an older version. Jobs and this use a lock for each app, which `internal/appstore` keeps. It skips an app that has a job, and asks `acasa-hostd` only once it has the lock. In the first two minutes after `acasad` starts, a job also waits for Docker, because after a power cut both start at the same time.

### 2. What uninstalling keeps

| | Uninstall | Delete with its data |
| --- | --- | --- |
| Containers and the network of the app | Gone | Gone |
| Its door, and who may open it | Gone | Gone |
| Its data, and the files that start it again | Kept | Gone |
| Its images | Kept | Gone, unless a container or the files of another app use them |
| The number of its port at the gateway | Kept, because browsers still hold what the app stored there | Kept |
| Password | No | Yes |

The images stay after the plain uninstall, because the data belongs to exactly that version. Without the image, an app whose version has left the signed list could never come back.

`acasa-hostd` deletes in this order: containers (`down --volumes`), then it renames the folder, then the images that the renamed folder names and no other app, then the folder, then its own record. An image that can't be deleted stops nothing. What a power cut leaves, it finishes after its next start: in the background, once it answers others, because deleting many files can take longer than systemd waits for a start. Until then the app counts as busy.

**Compose's own `down --rmi all`** would be shorter. But it deletes images before the folder is renamed, so a power cut could leave data without its program, and it takes an image that another uninstalled app still needs.

### 3. How the password protects the data

- **Chosen: a plan of `acasa-hostd`, like all steps with a password.** A new action `DeleteApp` names the app. `ConfirmPlan` with the admin's password approves it for 15 minutes, in memory. `RemoveApp` with `delete_data` needs this approval, and is refused with `NOT_APPROVED` without it. So a taken-over `acasad` can't delete data without the password of an admin, which it only sees when somebody types it. The approval is used up right before the folder is renamed, so a job that is repeated doesn't need another one. It also ends when the app is installed or started again, when the admin who gave it loses their rights, when all admins are reset, and when `acasa-hostd` restarts.
- **Delete inside `ConfirmPlan`:** one step less, but stopping containers and deleting many files takes minutes, and `acasa-hostd` answers nobody else while it confirms a plan.
- **The password inside `RemoveApp`:** then the job would have to save it.
- **`acasad` checks the password alone:** protects from a lost phone, but not from a taken-over `acasad`, which is why the root boundary exists.

The job `delete-app` deletes. `acasad` checks that the app has no other job before it asks for the approval. If the job can't go on after a restart because the approval is gone, it ends with `app_delete_again`, and the admin presses again.

### 4. What members see

A member sees only the apps that they were given: in the store, on the home page and in the API. The store told everybody which apps are installed, against the rule in [design-system.md](../architecture/design-system.md).

## How it looks

- **The page of an app:** "Open" is the main button, and "Stop" is in the menu. Both exist, and appear as soon as the gateway knows the app. An app that runs but can't be opened says so, with the reason, and offers "Start".
- **Uninstall** keeps its question: the app goes, its data stays. New: the people who could open it need to be given it again.
- **"Delete with its data…"** is in the menu of every app that left something here: installed, uninstalled, unfinished or damaged. It opens a dialog: what is deleted, that it can't come back, and the password. Its button says "Delete data", in the color of dangerous things.

## Thinnest version

| Layer | Change |
| --- | --- |
| `acasa-hostd` | `DeleteApp` as a plan, the approval in `RemoveApp`, images that go with the data, and the cleanup in the background |
| `internal/appstore` | `settle`, the lock, and the job `delete-app` |
| API | `POST /api/v1/store/apps/{id}/delete` with the password answers `202` with the job. Only admins. Members get only their apps |
| Web | The dialog, and the reason why a running app can't be opened |

## How it fails

| When | Then | Lost data |
| --- | --- | --- |
| **Power cut between the start of the app and `Open`** | `acasad` settles the app when it starts | No |
| **Docker starts later than acasa** | Jobs wait up to two minutes, and the comparison repeats | No |
| **Power cut while deleting, before the folder is renamed** | The approval is gone. The data and the images are still there, perhaps without containers. `app_delete_again` | No |
| **Power cut after the folder is renamed** | `acasa-hostd` deletes the rest after its next start | As asked |
| **Another program took the app's port** | The app runs, and its page says so. `acasad` tries again every 30 seconds | No |
| **No port from 8100 to 8999 is free** | The job fails with `app_no_port`. The app runs, and "Start" tries again | No |
| **Stopping fails, and the app still runs** | The job settles the app, which opens the door again. If `acasa-hostd` is gone too, it does so at the next job or start | No |
| **Somebody is inside while the app stops** | They have 10 seconds | What they hadn't saved |
| **Wrong password** | Nothing happens. Wrong ones are slowed down, as for signing in | No |
| **Two admins at once** | The second gets `app_busy` | No |
| **The image keeps data in a folder that `app.yaml` doesn't name** | Docker keeps it in a volume without a name, and uninstalling leaves that behind. The check of the catalogue has to refuse such an app (Task 6) | The app's own fault |

## Done when

In a virtual machine with Docker, and with `--fake` in `make e2e`:

1. After installing Uptime Kuma, "Open" leads to its page on a port from 8100. Without signing in, there is only the way to acasa's sign-in page.
2. A member gets `403`, and doesn't see the app in the store, until an admin gives it to them. After uninstalling and installing it's the same again.
3. A WebSocket of Uptime Kuma works through the gateway, and acasa's session never reaches the app.
4. After a stop the port answers `app_closed`, and after a start and a restart of the server the app opens again.
5. `RemoveApp` with `delete_data`, sent directly to `acasa-hostd` without a plan, is refused, and the data is still there.
6. Deleting with a wrong password changes nothing. With the right one, no container, network, volume, image, folder or record of the app is left in `acasa-hostd` and Docker.
7. Uninstalling without deleting keeps the data and the image, and the app comes back without the internet.

## What the checks found

Two agents of two models read the first version. Both agreed on the way. They found what is corrected above: steps that couldn't run twice, a door that stayed closed when Docker started late, members who kept their right, images of other apps that would have gone, a cleanup that could have kept `acasa-hostd` from starting, and that members see all installed apps.
