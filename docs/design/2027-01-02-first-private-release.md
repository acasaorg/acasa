# The first private release, trusted because it is on our GitHub

Status: the owner decided how releases are trusted on 2 January 2027, and the rest is proposed · Red · [Roadmap Task 6](../../ROADMAP.md)

## Goal

The owner types one command on a spare PC that stays on. It installs acasa, and Uptime Kuma from the store. Later versions of both arrive there as updates.

## The owner's decision

**There are no signing keys. What is in the GitHub organisation `acasaorg` is trusted, and nothing else.** Earlier designs had an offline key, a release key and a key for the list of apps. They asked for work every month, and for two sticks that may never be lost.

The price: whoever takes over the organisation can update every server. So every member signs in there with a passkey or a hardware key, `main` and the releases can be changed only by the owner, and there are no tokens that may publish.

## Out of scope

- Announcing it, and `stable`. The first versions are `beta`.
- GitHub Actions. The owner's computer builds and uploads.
- Apps other than Uptime Kuma (Task 8).

## Options and decision

### 1. What a server loads

| What | From |
| --- | --- |
| The list of versions, `release.json` | `raw.githubusercontent.com/acasaorg/acasa/refs/heads/releases/…` |
| The list of apps and their files | The same, from `acasaorg/acasa-apps` |
| The archive of a version | The files of the release on GitHub |
| `install.sh` | The same branch as the list of versions. It brings the checksums of its archive |

- Both lists hold the SHA-256 of everything else, so it doesn't matter who carries the large files.
- **The command for a first installation names GitHub too,** not `https://orga.casa`. Otherwise whoever holds that domain could bring any program to new servers.
- GitHub answers for the files of a release with a redirect to an address that ends after some time. acasa follows it only for archives and only to `https`. When a download breaks, it goes on from the address on github.com.
- **GitHub keeps files of a branch for five minutes, and limits how often one address may ask.** So an older list than the one that is known means "no news" and not an attack, and after a refusal the server waits longer each time.
- The address is built into acasa and can't be changed in the settings.

### 2. How root knows that a list is from GitHub

Today `acasad` loads the lists and hands them to `acasa-hostd`, which believes nothing but the signature. Without it, somebody who has taken over `acasad`, the part that faces the network, could invent a list and get root. `acasa-hostd` may not talk to the internet itself, and that stays.

- **Proposed: a small program that only loads the two lists,** started by `acasa-lists.service`. `acasa-hostd` asks for it when `acasad` wants to look, which is once a day at a random time unless an admin has switched that off, and by itself before it installs something with a list that is older than an hour. It can't start units, so it writes a file that systemd watches, as for an update. The program is `acasa fetch-lists` in a unit with `DynamicUser=`: a Linux user that nothing else has, no rights and no parameters. It asks only GitHub over HTTPS, and writes into a folder of its own. `acasa-hostd` reads from there only plain files with a limit on their size, because whoever takes over that program could also put a link there.
- `acasad` gets both lists from `acasa-hostd`. So what the page shows is what counts.
- **`acasa-hostd` loads them:** one part less, but then the program with root rights talks to the internet. `acasa-get-update` can't do it either, because it runs as root and may write units.
- **Believe `acasad`:** the least work, and it gives up the border that protects root.

### 3. What goes away, and what stays

- **Goes:** the three keys, the test keys, the end dates of the lists, and with them signing every month.
- **Instead of the end dates:** `acasa-hostd` remembers when GitHub was last asked with success. After seven days without, it installs and updates nothing, and `acasa doctor` says why. Otherwise somebody in between could hide a fix for ever. What is installed goes on.
- **Stays:** the number of each list, so that a server never goes back to an older one. The checksums, `withdrawn`, blocked versions of apps, and the safety check of every Compose file, also for an app from a backup.
- **An installed app** was checked against its signature at each start. Now `acasa-hostd` keeps the checksums of its files, by app and version, in its own folder.
- **A new app is always the newest version that isn't blocked.** Older ones stay in the list only for restores, and `acasa-hostd` refuses to install them.
- **An app from a backup** brings no proof. Its files must have the checksums that the list from GitHub has for that version. Until `acasa-hostd` has a list, the app waits with its data beside, as it does for Docker. When its version is blocked, the data comes back and the app stays stopped until it is updated.
- `sudo acasa update` in the terminal already loads the list itself, as root and without `acasad`. That stays.

### 4. How the owner publishes

One command on the owner's computer, `make publish`. It builds the archives from a tag, tries them, and shows what it will upload. After a yes, it uploads the archives first and the list last. It uses the owner's own sign-in on GitHub. Agents never run it.

## Thinnest version

1. `acasa-lists.service` and its folder. `acasa-hostd` believes only what is there, and gives `acasad` the lists.
2. The checksums of installed apps, and the restore that waits for a list.
3. The signatures go away, and so do the test keys. Tests use a website of their own on `http://127.0.0.1`, which only a build with a test version can have.
4. `make publish`, tried with a test repository.
5. The owner publishes `v0.1.0-beta.1` and Uptime Kuma, and installs them on the spare PC. Only for amd64: acasa has never run on a real arm64 computer.
6. `v0.1.0-beta.2` arrives there as an update.

## How it fails

| What | What happens |
| --- | --- |
| GitHub can't be reached | Everything that is installed goes on. Nothing new is offered or installed |
| The upload stops in the middle | The list goes last, so servers still see the old one |
| GitHub's cache still has the old list | The new version is offered some minutes later |
| A wrong or half file arrives | Its checksum is wrong, and it is thrown away |
| `acasad` is taken over | It can't invent an update or an app, and an admin has to prove each update. It can't keep the server from asking GitHub either |
| The organisation is taken over | The thief can update every server that looks for updates and whose admin presses the button. After that, only a new installation helps |
| A bad version of acasa is out | It is withdrawn in the list, and a higher version follows. Servers that have it show a warning and wait for the higher one |
| A bad version of an app is out | The list blocks it, and a server that knows that doesn't start it again |

Nothing here changes data on a server. An update does, and has its own way back.

## Done when

- On the spare PC, the command installs acasa, and `acasa doctor` is green.
- Uptime Kuma is installed from the store there, and is open at its address after a restart of the PC.
- The next version arrives as an update from the web page, and accounts and the app are still there.
- A backup to a USB disk comes back in a virtual machine, with only the recovery key.
- In a virtual machine, nothing that `acasad` invents is installed, and neither is a file with one changed byte.

## Question for the owner

Which computer is the spare PC, and which disk takes its backups?
