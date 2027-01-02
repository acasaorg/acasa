# Releases

Status: Partial · Step 1 · Risk: Red · Code: internal/channel, internal/publish

How a version of acasa gets from `main` to a server, and why a server can trust it.

Working today: the format of the list, and servers that check it and download from it, and the commands for the owner. There is no release yet.

## Rules

- **What is in the GitHub organisation `acasaorg` is trusted, and nothing else.** There are no signing keys. The owner decided this on 2 January 2027, see the [design note](../design/2027-01-02-first-private-release.md).
- So every member of the organisation uses a passkey or a hardware key, only the owner can change `main` and the releases, and no token may publish.
- Publishing needs the owner's approval, on the owner's own computer. Agents never publish.
- The files are built on the owner's computer, never by GitHub Actions. Each one says which commit built it (`go version -m`).

## How it works

| Channel | When |
| --- | --- |
| `edge` | Built from `main`, for the owner's test server |
| `beta` | A tag creates a release here first |
| `stable` | After a week in `beta` without a `P0` or `P1` |

How a server installs a version is in [self-update.md](self-update.md). Each release also opens a pull request in both phone repositories with the new `openapi.json`.

**Where everything is.** The addresses are built into acasa (`internal/channel/source.go`), and no setting changes them:

| What | Where on GitHub |
| --- | --- |
| `install.sh`, `scripts/<version>.sh`, and `<channel>/release.json` | Branch `releases` of `acasa` |
| `index.json`, and `<app>/<version>/` with `manifest.json` and `compose.yaml` | Branch `releases` of `acasa-apps` |
| `acasa-<version>-linux-<processor>.tar.gz` | The files of the release `<version>` of `acasa` |

- The lists have the checksum of everything else, so it doesn't matter who carries the large files. GitHub sends a server to another address for an archive. acasa follows only for archives and only to HTTPS, and begins each part of a download (`Range`) at the address on GitHub again.
- **GitHub limits how often one address may ask.** When it refuses, `acasa-hostd` waits two minutes before it looks again, and each time twice as long, up to an hour.

**How the owner publishes.** In a terminal, on the owner's own computer, signed in with `gh`:

| Command | What it does |
| --- | --- |
| `make publish FROM=v0.1.0` | Publishes the version of the tag that is checked out. `FROM` is the oldest version that can become it, and may be missing |
| `make publish-apps APPS="uptime-kuma"` | Publishes these apps as `main` of `acasa-apps` on GitHub has them, if the list doesn't have that version yet |
| `make withdraw VERSION=v0.2.0` | Nobody is offered this version any more |
| `make block-app APP=uptime-kuma VERSION=2.5.13 REASON="…"` | No server installs this version of the app any more |

1. The texts in [docs/news](../news/README.md) are on `main`, every test has passed, and the tag is pushed.
2. `make publish` builds the archives and `install.sh`. A folder with changes, or a commit without a tag, has no version that can be published.
3. It shows what will change on the branch `releases`, and waits until the owner types the version. Without a terminal it stops.
4. It makes the release on GitHub, and compares the checksums that GitHub shows with its own. **The list goes last,** so it never names a file that isn't there.

If it is interrupted, the same command goes on with the release that is there, as long as it has the same files. **`install.sh` is the script of the newest version that isn't withdrawn,** stable before beta. So a beta never becomes the normal installation once there is a stable version. When none is left, it says so and installs nothing. The number of a list is one more than the one before, and the branch is never overwritten by force. Only amd64 is published, because acasa has never run on a real arm64 computer.

**`release.json`** is the list of a channel:

| Part | Fields |
| --- | --- |
| List | `number`, `channel`, `made`, `secure_from`, `withdrawn`, `releases` |
| Each release | `version`, `from`, `date`, `share`, `archives` (size and SHA-256 by processor), `news` (by language) |

- **`number` grows with every list.** A server never goes back to a lower one in the same channel, so nobody can show it an old list again. GitHub keeps files for some minutes, so an older list only means that there is no news.
- `secure_from` is the oldest version without a known hole. An older one doesn't wait for its turn.
- `share` is how many servers of a hundred may know about the version already.
- The file has at most 48 KB.
- **The version says the channel:** `v1.2.0` is `stable`, `v1.2.0-beta.1` is `beta`. One that somebody built belongs to none, and never looks. The stable version that ends a beta is offered to `beta` too, and the server is in `stable` from then on.
- **A list has no end date.** Instead, `acasa-hostd` installs nothing when GitHub hasn't answered for a week.

`internal/channel` checks all of this. `make programs TEST_VERSION=v99.0.0 TEST_SITE=<address>` makes programs that look at another address, or nowhere without `TEST_SITE`, for the tests in the browser and in virtual machines. They need a version for tests and stay in `.dev`, so they never look like a real release.

## When it fails

- **A bad version is out:** it is withdrawn the same day, and a higher one follows.
- **A wrong or half file arrives:** its checksum isn't the one in the list, and it is thrown away.
- **The GitHub organisation is taken over:** the attacker can update every server whose admin presses the button. After that, only a new installation helps.

## Why this way

Keys that are never on a computer with internet would protect servers even from somebody who has taken over the organisation. They also ask for work every month, and for two sticks that may never be lost. The owner decided that this is too much for one person, and that the sign-in on GitHub has to be strong instead.

The first plan built releases with GitHub Actions. The owner decided on 24 December 2026 that nothing relies on it. So how the computer that builds is kept clean must be decided before the first release.

## Tests

`internal/channel/channel_test.go`: every wrong file, such as half of it, an older number, a version like a path, and another channel. Also a withdrawn version. `address_test.go`: only real releases look on GitHub, and nothing follows to an address without HTTPS. `internal/lists` and `internal/hostd/lists_test.go`: what happens when GitHub refuses. `internal/publish`: what servers make of the lists, and that nothing goes out without a yes or before its archives, with a repository in a folder.

## Not yet

- The first release.
- Taking old versions out of a list. `make publish` stops when the list has more than 48 KB, which is after some dozens of versions.
- Publishing to a part of the servers first (`share`). It makes sense once there are more than a few.
