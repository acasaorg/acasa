# Finding and starting an update of acasa

Status: built, except updates at night · 25 December 2026 · Red

The result is in [self-update.md](../architecture/self-update.md), and the format of the list in [releases.md](../architecture/releases.md).

## Problem

The [self-update](2026-12-24-self-update.md) replaces acasa and goes back by itself, but only root can start it, with a file. How does somebody who never opens a terminal learn about a new version, install it from the web interface, and see how it ended?

## What a person sees

| Moment | An admin | A member |
| --- | --- | --- |
| There is a new version | A quiet line on the home page and a page "Updates": what is new, how large it is, and that acasa can't be reached for about 15 seconds. A security fix says so, and why it matters | Nothing |
| They press "Update" | The question for their password, then the download with its progress | Nothing |
| It is being replaced | The open page says "acasa is updating, this page comes back by itself" | The same |
| It worked | The page loads again, and says once which version is running now | The page loads again |
| It didn't work | "The update didn't work. The version from before is back with all its data", the reason, and a button to try again | The page loads again |

The result also goes to Activity & Health, and later to the [notifications](../architecture/notifications.md). The page "Updates" always shows the installed version, when acasa last looked, and why it couldn't, if so.

**An open page notices the end by itself.** The live connection breaks. The page asks `/api/v1/health` every second, for at most 10 minutes, and loads again when it answers. After that it says that somebody has to look at the server. Before the server goes away, it sends an event with the new version, so the page knows that this is no failure.

## Finding a new version

- `acasad` loads one small signed file, `release.json`, for its channel, once a day at a random time, and when an admin presses "Look now". It can be switched off.
- **The request says nothing about the server:** no ID, no version. The website sees only an address that asks, like for any other file.
- The file is signed with the release key, which the offline key has signed. It holds:

| Field | Why |
| --- | --- |
| A number that only grows, and an end date | Somebody could otherwise show a server an old list for ever, and hide a security fix. After the end date, the page says that acasa can't find out about updates |
| Channel, version and date | An archive of `beta` is never offered to `stable` |
| Size and SHA-256 for each processor | The archive itself needs no other signature |
| The oldest version that can update directly | Older ones are offered a version in between |
| Security fix, and withdrawn versions | A withdrawn version is no longer offered. Whoever has it is told |
| What is new, in English and Romanian | It is plain text. acasa shows it as text, never as HTML |

- **Not everybody at once.** A server waits until its turn: the first 5%, then 25%, then all. It finds its place from a hash of its own random ID and the version, so nobody has to know the ID. A security fix goes to all at once, and "Look now" skips the wait.
- A version that went back on this server isn't announced again. The page still offers to try again.

## Starting it

One password, and everything else follows by itself:

1. The page asks for a plan. `acasad` hands `release.json` to `acasa-hostd` with `MakePlan`. **`acasa-hostd` checks the signature, the number, the end date and the version itself.** It trusts only the key inside its own release.
2. The admin gives the password, as for every [plan](../architecture/root-boundary.md). The proof counts for exactly this version and checksum, for one hour.
3. `acasad` downloads the archive as a job, with progress, and can go on where it stopped. It sends the bytes to `acasa-hostd`, which writes them to its own folder, up to the signed size, and compares the checksum. `acasa-hostd` never opens a file in the folder of `acasad`.
4. `acasa-hostd` starts `acasa-get-update.service`. It runs `acasa update` with that file: the same way as in the terminal, with the same checks for space and for an open update.
5. From here on, everything is as in the design of the self-update. The new version is on trial, and goes back if it fails.

Until step 4, the admin can stop it, and nothing has changed. A plan is lost when `acasa-hostd` restarts, and then the page asks for the password again.

**In the terminal,** `sudo acasa update` without a file does the same, for whoever can't reach the web interface. An archive that somebody passes by hand is still accepted without a signature, because root may do that anyway.

## By itself, at night

Off by default. An admin can turn it on, with their password, because it lets `acasa-hostd` act later without one:

- `acasa-hostd` keeps the choice, not `acasad`. Turning it off needs no password.
- Only for signed versions of the same channel, and never for one that went back on this server.
- Between 3 and 5 in the morning, by the clock of the server, and not while a backup, a restore, a change of a disk or an app update is running.
- The admin reads in the morning what happened.

## How it can fail

| Failure | What happens |
| --- | --- |
| No internet, or the website is down | Nothing changes. The page says when it last worked, after a week also on the home page |
| The signature is wrong, or the file has a lower number than the last one | Refused, and in the audit log. The page says that the update can't be trusted |
| The download stops | It goes on later. After an hour, the page asks for the password again |
| Too little space | The page says how much is missing, before the download |
| `acasad` was taken over | It can hide a new version, but not install one of its own or an older one |
| The website was taken over | The same. The end date makes the silence visible |
| The release key was stolen | The offline key signs a new one, and a list of keys that no longer count. The first release has to test this |
| The clock of the server is wrong | A signed file seems to have ended. The page then also shows the time of the server |
| The browser was closed | The update goes on. The result is on the home page until an admin has seen it |

## What was rejected

- **Installing by itself from the start.** A server that goes away at night without being asked frightens people. Once the rollback has proved itself with many versions, the setup can ask.
- **Letting `acasad` start the update without a password.** It faces the network. Whoever takes it over could choose the moment, and in the worst case a withdrawn version.
- **Giving `acasa-hostd` the internet.** It has root rights and no network. That stays so.
- **The package manager.** See [self-update.md](../architecture/self-update.md).
- **A signature on the archive only.** It doesn't say which version is the newest, so nobody would notice an old one.

## What comes first

1. The format of `release.json`, its check, and a program that signs with a **test key**. Everything can be built and tested with it.
2. The plan in `acasa-hostd`, the download, and `sudo acasa update` without a file.
3. The page, the line on the home page, and what an open page does during the update.
4. Updates at night.

The real keys, the website and the first release need the owner, see [releases.md](../architecture/releases.md). Until then, a server says "acasa doesn't look for updates yet" instead of pretending that it is up to date.

## How do we know it works?

- Unit tests for every wrong file: another key, one byte changed, an old number, past its end, another channel, a withdrawn version, an archive that is longer than signed.
- In a VM on every supported system, with a website of the test: an update from the web interface, one that goes back, a download that is cut off, a power cut during the download, and an `acasad` that sends another archive than the one in the plan.
- In the browser: the page comes back by itself in both cases, and says the right thing.
