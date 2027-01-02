# Decisions for the next steps

Status: goes ahead, unless the owner changes a line · 27 December 2026 · Red

On 27 December 2026 the owner asked to write down all design decisions, so that the rest can be built from them. Many notes ended in questions. **Each line is the recommendation of its note or review. A line with \* had none, so the simplest safe way was chosen. The owner hasn't confirmed them one by one, and a word from them changes any line.** Where a note still says "proposed" or "for the owner to decide", this note answers it. The reasons stay in the linked notes.

Nothing here allows skipping a check. A red part still needs its tests in a virtual machine and an independent review before the running program uses it.

## Apps and the gateway

**No app may be installed before the first four lines are built.**

| Question | Decision |
| --- | --- |
| [Cookies of apps](2026-12-25-app-names-and-cookies.md) | Sealed for one app and one account. `app.yaml` gets the lists `sealed` and `readable`, and the test of an app fails for a cookie in neither |
| Another person opens an app | The gateway empties the browser's storage for that app first, and asks to close its other tabs. An open tab can't be stopped, and the page says so |
| Requests from one app to another | Refused by `Origin`, also `null`. An app lists its exceptions in `app.yaml` |
| [Unknown `Host` names](2026-12-25-app-address.md) | Refused, with a page that explains it. An admin can add names |
| [Secrets of an app](2026-12-25-app-secrets.md) | Made by `acasa-hostd`, given in `environment` |
| Settings of an app | The same way, as `${SETTING_…}` |
| A name for each app | Later, for homes with a domain, in addition to sealing. No key for a DNS provider until the owner agrees |
| [Phones and computers](2026-12-25-apps-without-a-browser.md) | A device that is linked to an account opens the apps of that account, only through the provider's own way in |
| TVs | An admin may open one app to the home network, only if it has a sign-in of its own. Off by default, never for the internet, and not before sealed cookies |
| Until both are built | The store shows such an app with the note that only the browser works |
| [All rights, Docker socket, network of the server](2026-12-25-app-safety-check.md) | Refused for every app in the first release |
| Folders that the user chooses | Only shared folders, chosen by an admin from a list. Mounted as a whole, never a folder inside one |
| GPU | `acasa-hostd` adds it for the one service that `app.yaml` names, after the user agrees. Never `devices` in a Compose file |
| `hostname` | Allowed: letters, digits and `-` |
| Health check | Follows no redirects. `app.yaml` names the path that counts before the first setup |
| Several web ports, configuration files | Not in the first release |
| Nextcloud, Home Assistant | Wait, until a test shows that they start without a configuration file from acasa |

## App updates and the catalogue

| Question | Decision |
| --- | --- |
| Which program leads an update? | `acasa-hostd`. It holds the journal and tells `acasad` when to close and open the door |
| What is an update tied to? | To the signed entry of the catalogue and the Compose file that the safety check returned. The caller passes only the app and the version. The journal keeps the old file |
| The new version asks for more | It waits until an admin agrees |
| No rollback point | No update, also not by hand |
| Older or same version | Never as an update. Going back is its own action, and needs the proof of an admin |
| A version that was marked bad | Can't be installed or gone back to. The way to its data is a backup |
| Version numbers | What the app itself uses, such as `12.4`. The signed catalogue says the order, nobody calculates it. A bad entry takes out only its own app |
| The highest catalogue number seen | Stored, so that an older catalogue is refused also after a restart |
| Time | Every step has a limit, also in the rollback |
| A rollback that failed | Never runs by itself later. A person decides again |

## Signing in

| Question | Decision |
| --- | --- |
| [Passkeys](2026-12-24-passkeys-and-plan-signing.md): library or our own? | go-webauthn, as [stack.md](../architecture/stack.md) says. Its note chose the opposite and is replaced here. The strict tests of our own code stay, as cases for the library |
| A passkey that confirms an admin's plan | The challenge is part of the plan in `acasa-hostd`. One attempt, five minutes |
| Where sign-in data lives | In `acasa.db`. What may be used once is used up in one transaction, before the answer goes out |
| Secrets for codes | Encrypted, with a key in its own file outside the database. If the key is missing, signing in is refused, and the second step is never skipped |
| Backups \* | Hold the encrypted secrets, and not the key. After a restore, people set up their codes again |
| The way back in | An admin removes a member's second step after proving who they are. For admins, `acasa admin reset` |
| New authenticator, passkey or phone | Asks for the password or a passkey first, checked inside the function |
| Wrong codes | Counted per address and account. Recovery codes are never locked, and a code sent twice isn't a wrong one |
| Phones | Trust the key of the server, not its certificate, so the certificate can be renewed. A phone never proves a plan |
| Password changed, person deleted or no longer admin \* | Ends sessions, phones, tokens, share links and open approvals of that person |
| [Linux users](2026-12-24-access-and-linux-users.md) | IDs 60706 to 61183, chosen only by `acasa-hostd`, never twice |
| Rights to folders | `acasa-hostd` turns them into groups or access lists on the disk. No second list in `acasad` |
| Share links | `acasa-filed` opens the shared folder once, and everything below it with `os.Root` |
| `acasa admin reset` \* | Asks to type `reset` first |

## Files

| Question | Decision |
| --- | --- |
| Home of the shared folders \* | `/srv/acasa`, or the disk that an admin chose. It belongs to root, and each shared folder below it to its group |
| Pictures | A hard limit for memory and time, whatever the header says |
| Trash | A clock that is wrong never deletes anything new. When in doubt, it stays |
| USB sticks without Linux rights | Refused for now. Later allowed after a warning that the rights are lost |

## Alerts

| Question | Decision |
| --- | --- |
| Channels that start at "warning" \* | Also say when a problem that they reported is over |
| Personal alerts of members \* | Admins don't see them |
| Btrfs disk that is read-only on purpose | One alert, as now |
| Passwords of channels | Stay as they are: plain text in a file that only `acasad` and root can read |

## Backups

The strict way in the [note](2026-12-25-backup-and-restore.md) stays: admins link their remote access again after a restore, the folder must belong to root, an unknown table is refused, 128 MB stay free. `acasa backup` and `acasa restore` come next, and only then does a release get restic.

## Remote access

| Question | Decision |
| --- | --- |
| Household apps through Tailscale | Only as a Service. Without Services, acasa refuses and says what to do |
| Household apps through Headscale | Refused for now. A node for each app needs a measurement of its memory first, and then the owner's word |
| One host name for several apps | Never |
| Stopped | Means that nobody can reach the app any more. Otherwise it stays "failed" |
| Who is calling | Asked at that moment, never answered from memory |

## Storage

| Question | Decision |
| --- | --- |
| Order | First SMART and [one disk](2026-12-25-disk-health-and-formatting.md) with Btrfs or ext4, then Btrfs pools, then [mergerfs and SnapRAID](2026-12-26-storage-ext4-mergerfs-snapraid.md) |
| Disks with files, or wiped ones that aren't empty | Changed on 2 January 2027: a disk with one known file system that nothing uses may be erased, with proof. All others never. See [the storage design](2027-01-02-seamless-storage.md) |
| `smartmontools` missing | The page says so. The installer adds nothing by itself |
| SMART | Read once a day, and when somebody opens the page |

Nothing of this formats a real disk before its test with a power cut has passed in a virtual machine.

## Only the owner

These aren't decided by anything above:

- keys for signing, releases, repository settings and the licence
- a key for somebody's DNS provider
- an app with all rights, the Docker socket or the network of the server
- a node for each household app, or one node for all
- the Romanian texts, which an AI wrote and nobody has read yet
