# An app opens, and goes without leaving anything

Status: planned · 2 January 2027 · Red · [Roadmap Task 3](../../ROADMAP.md)

## Goal

After "Install", Uptime Kuma has an "Open" button that leads to it through the gateway, on its own port and only for people who may use it. An admin lets members in. Who uninstalls an app can also delete its data, with their password, and then nothing of it is left on the disk.

## Out of scope

- Updating and going back (Task 4). The gateway can already hold a door closed for that.
- Saving the data before it is deleted (Task 5). Until then the page says that it can't come back.
- HTTPS for apps (Task 11), names of their own instead of ports, and apps without a browser.
- Cookies that an app's own scripts must read. Uptime Kuma has none, and `app.yaml` can't name them yet. Task 8 adds that with the first app that needs it.
- Apps that publish through a remote access provider (Task 7).

## Options and decision

### 1. Who tells the gateway

- **Chosen: the jobs of the store do it, as their last or first step.** Install and start end with `Add`, with the port that `acasa-hostd` chose on `127.0.0.1`, and `Open`. Stop and uninstall begin with the gateway: `Close` waits at most 10 seconds for the people inside, then cuts them off, so that the app isn't stopped while it still saves something for them. If stopping fails and the app still runs, the door opens again. All of these can run twice.
- **The gateway asks `acasa-hostd` for each request:** always right, but every picture of a page would wait for root's program, and its failure would close every app.

`acasad` also compares once when it starts: an app that runs, but that the gateway doesn't know or knows at another port, is added and opened. That repairs an `acasa.db` that came back from an older version, and apps installed before this change. A door that is only closed stays closed, because an update may have closed it. This and the jobs never touch the same app at once, because both hold a lock for it.

### 2. What uninstalling keeps

| | Uninstall | Delete the data too |
| --- | --- | --- |
| Containers and the network of the app | Gone | Gone |
| Its door, and who may open it | Gone | Gone |
| Its data, and the files that start it again | Kept | Gone |
| Its images | Kept | Gone, unless another container uses them |
| The number of its port | Kept, because browsers still hold what the app stored there | Kept |
| Password | No | Yes |

The images stay after the plain uninstall, because the data belongs to exactly that version. Without the image, an app whose version has left the signed list could never come back. Compose itself deletes the images with `down --rmi all`, and leaves one that is in use.

### 3. How the password protects the data

- **Chosen: a plan of `acasa-hostd`, like all steps with a password.** A new action `DeleteAppData` names the app. `ConfirmPlan` with the admin's password approves it for 15 minutes, in memory, for one deletion. `RemoveApp` with `delete_data` needs this approval, and is refused with `NOT_APPROVED` without it. So a taken-over `acasad` can no longer delete data by itself. The approval ends when it was used, when the app is installed or started again, when the admin who gave it loses their rights, and when `acasa-hostd` restarts.
- **Delete inside `ConfirmPlan`:** one step less, but stopping containers and deleting many files takes minutes, and `acasa-hostd` answers nobody else while it confirms a plan.
- **`acasad` checks the password alone:** protects from a lost phone, but not from a taken-over `acasad`, which is why the root boundary exists.

The job `delete-app` deletes. If it can't go on after a restart because the approval is gone, it ends with `app_delete_again`, and the admin presses again. Nothing is half deleted: `acasa-hostd` first renames the folder, and a renamed folder is cleaned up at its next start.

## How it looks

- **The page of an app:** "Open" is the main button while it runs. "Stop" moves into the menu, next to "Uninstall" and "Delete with all data…". Below is who may open it, which exists already.
- **An uninstalled app with data:** "Install" brings it back. The menu has only "Delete its data…".
- **Uninstall** keeps its question: the app goes, its data stays.
- **Delete** opens a dialog: what is deleted, that it can't come back, and the password. The button says "Delete", in the color of dangerous things.
- **Members** see an app only after an admin has given it to them, and then "Open". The home page does the same.

## Thinnest version

| Layer | Change |
| --- | --- |
| `acasa-hostd` | `DeleteAppData` as a plan, the approval in `RemoveApp`, and images that go with the data |
| `internal/appstore` | Tells the gateway, compares once at the start, and has the job `delete-app` |
| API | `POST /api/v1/store/apps/{id}/delete-data` with the password answers `202` with the job. Only admins |
| Web | "Open", the menu and the dialog |

## How it fails

| When | Then | Lost data |
| --- | --- | --- |
| **Power cut between the start of the app and `Open`** | The job runs again and ends with `Open` | No |
| **Power cut while deleting, before the folder is renamed** | The approval is gone. The app and its data are still there, perhaps without containers. `app_delete_again` | No |
| **Power cut after the folder is renamed** | `acasa-hostd` deletes the rest when it starts. The job finds nothing and is done | As asked |
| **No port is free, or another program took the app's port** | The app runs and its page says that the port is taken. `acasad` tries again every 30 seconds | No |
| **The gateway fails after the app started** | The job fails with a clear text, and "Start" does the missing step | No |
| **Somebody is inside while the app stops** | They have 10 seconds | What they hadn't saved |
| **Wrong password** | Nothing happens. Wrong ones are slowed down, as for signing in | No |
| **Two admins at once** | The second gets `app_busy`. An unused approval ends after 15 minutes | No |
| **An image is used by another container** | It stays | No |

## Done when

In a virtual machine with Docker, and with `--fake` in `make e2e`:

1. After installing Uptime Kuma, "Open" leads to its page on a port from 8100. Without signing in, there is only the way to acasa's sign-in page.
2. A member gets `403` until an admin gives them the app, and `403` again after uninstalling and installing.
3. A WebSocket of Uptime Kuma works through the gateway, and acasa's session never reaches the app.
4. After a stop the port answers `app_closed`, and after a start and a restart of the server the app opens again.
5. `RemoveApp` with `delete_data`, sent directly to `acasa-hostd` without a plan, is refused, and the data is still there.
6. Deleting with a wrong password changes nothing. With the right one, no container, network, image, folder or record of the app is left.
7. Uninstalling without deleting keeps the data and the image, and the app comes back without the internet.
