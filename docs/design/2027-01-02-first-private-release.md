# The first private release, with real keys

Status: proposed, waits for the owner · 2 January 2027 · Red · [Roadmap Task 6](../../ROADMAP.md)

## Goal

The owner types one command on a spare PC that stays on. It installs acasa and Uptime Kuma from `https://orga.casa`. Later versions of both arrive there as updates, signed with keys that only the owner has.

## Out of scope

- Announcing it, and a page for visitors. The address is not secret, but nobody is told.
- `stable`. The first versions are `beta`.
- Publishing from another computer than the owner's, and updates without a press of a button.
- Apps other than Uptime Kuma (Task 8).

## Who does what

Agents never touch a real key. So an agent writes and tests the program with test keys, and **the owner alone** makes the keys, types the passphrase, signs, uploads, and tags.

## Options and decision

### 1. The keys

There are three, as in [releases.md](../architecture/releases.md):

| Key | Signs | Used |
| --- | --- | --- |
| Offline | Which release key and which catalogue key count, for 90 days | About four times a year |
| Release | The list of versions | At each release, and once a month |
| Catalogue | The list of apps | At each new version of an app, and once a month |

- **Proposed for the offline key: a file with a passphrase, on two USB sticks in two places,** used on a computer that was started from a USB stick and has no network. It needs nothing to buy, and the second stick is the copy.
- **A hardware key:** the secret can't be copied out. It needs two devices, and support for Ed25519, which has to be checked for the exact model before buying.
- **Everything on the computer that builds:** whoever takes over that computer could update every server for ever. Refused.

The release and catalogue keys are files with a passphrase on the owner's computer. When the release key is stolen, a new one with a higher number ends it.

**The catalogue key has no such way today, and that has to change before a real one exists.** Its public half is built into acasa. Whoever steals it can sign the highest number there is, and then every server refuses all later lists for ever. An app that is installed is also checked against that one key at each start. So the offline key signs the catalogue key too, lists are counted for each key as in `release.json`, and an installed app keeps the proof of the key that it came with.

**A list that nobody renews must end,** or an attacker could hide a security fix for ever. Today a list of apps may last 14 days, and for the list of versions there is no limit in the code. Proposed: 35 days for both, and one command each month that signs both again. That is the work this design costs the owner.

### 2. The program that signs

- **Proposed: `tools/sign`, a small Go program in this repository.** It uses the types of `internal/channel` and `internal/catalogue`, and checks each result with the same code as a server before it writes it. It is never part of a release. It also keeps the numbers: it reads the published ones, compares them with a record on the sticks, and refuses an equal or a lower one. Only one computer signs.
- `internal/channel/testsite` already signs lists of both kinds with test keys, and writes the files of an app where the website has them. The new program shares that code.
- **The files of an app** are `manifest.json` and `compose.yaml`. They are made from the `app.yaml` and `compose.yaml` of Uptime Kuma in `acasa-apps`. Only signed apps are in the list, so the wrong version number of Jellyfin in the starter list doesn't matter now.
- **An existing tool such as minisign:** signs other bytes than the format that servers already check.

### 3. Where the files are

An archive has about 60 MB. Static files of a Cloudflare Worker, which the website uses, may have [25 MiB](https://developers.cloudflare.com/workers/platform/limits/).

- **Proposed: a bucket in Cloudflare R2 with its own address, such as `https://dl.orga.casa`.** acasa asks only there. It needs no program of ours. `https://orga.casa/install.sh` stays the address that people type, and answers with a redirect, which `curl -L` follows. Whether the bucket answers `Range` at its own address isn't in Cloudflare's documentation, so it is tried first. If it doesn't, a small Worker in front does it, because [R2 supports one range there](https://developers.cloudflare.com/r2/api/workers/workers-api-reference/).
- **Lists and `install.sh` are never cached,** and the archive of a version is never replaced. With an old list from a cache, a server would say that it isn't from acasa.
- **Releases on GitHub:** they answer with a redirect, which acasa refuses on purpose.
- **Archives in pieces below 25 MiB:** changes the format and the download for a limit of one provider.

### 4. Is the computer that builds clean?

- **Proposed: build twice, on two computers, and compare.** The owner has two. Both build the same tag from a fresh clone, and the checksums must be equal before anything is signed. For that, the archive needs a fixed order, and fixed times and rights inside. The files that were compared are the ones that get signed, without another build.
- **A virtual machine only for building:** protects against leftovers, but not against a computer that is taken over.

This finds a changed program, but it doesn't help when the computer with the release key is taken over: a thief there waits for the passphrase and signs what they like. For a private server the owner can accept that. Before a public release, signing moves to a computer that does nothing else.

## Thinnest version

1. The catalogue key is signed by the offline key, and both lists must end in time.
2. The archive is the same when it is built twice.
3. `tools/sign` with test keys, and a test that a server accepts what it writes.
4. The bucket, tried with a test version.
5. The owner makes the keys. Their public half and the address go into the code in a commit of their own, and `make release` stops when one is missing or is the test key.
6. `v0.1.0-beta.1` and Uptime Kuma are signed, uploaded, and installed on the spare PC. Only for amd64: acasa has never run on a real arm64 computer.
7. `v0.1.0-beta.2` arrives there as an update.

## How it fails

| What | What happens |
| --- | --- |
| The upload stops in the middle | Archives and the files of apps go first, then the lists, then `install.sh`. So servers still see the old list |
| A list ends because nobody signed a new one | Everything that is installed goes on. Nothing new is offered, and the store installs and updates nothing until there is a new list |
| The offline key is lost | While the release key counts, an update brings a new offline key. Afterwards the owner gives each server an archive by hand with `sudo acasa update <file>`. The numbers go on from the old ones, because servers remember them |
| The offline key is stolen | The thief can update every server. A server that took nothing from the thief is saved by hand with a new key, and must forget the numbers that it saw, which needs a command that doesn't exist yet |
| The owner's computer is taken over | The thief signs with the release key. A new key ends that only for servers that haven't installed the thief's version |
| The website is taken over | Updates are safe. A first installation isn't, because it trusts the website |
| A bad version of acasa is out | It is withdrawn in a new list, a higher version follows, and `install.sh` is replaced. Servers that have it show a warning and wait for the higher one. They don't go back by themselves |
| A bad version of an app is out | The list blocks it. A server hears of it at its next install or update, and from then on doesn't start it again |
| The wrong key is used | The program checks its own result with the public key that is in the code, and refuses |

Nothing here changes data on a server. An update does, and has its own way back.

## Done when

- On the spare PC, the command from the website installs acasa, and `acasa doctor` is green.
- Uptime Kuma is installed from the store there, and is open at its address after a restart of the PC.
- The next version arrives as an update from the web page, and accounts and the app are still there.
- A backup to a USB disk comes back in a virtual machine, with only the recovery key.
- A file that was changed by one byte on the website is refused.

## What changes in the docs

[releases.md](../architecture/releases.md) says that the offline key is on hardware and that GoReleaser builds the files. `make release` builds them today, and stays. Both lines change when the owner agrees, and so does [rollout and signing](https://github.com/acasaorg/acasa-apps/blob/main/docs/rollout-and-signing.md).

## Questions for the owner

1. Is a file on two USB sticks right for the offline key, or do you want hardware keys?
2. May a Cloudflare R2 bucket hold the files? That needs your Cloudflare account.
3. Is signing once a month all right? With 90 days instead, a hidden security fix stays hidden for three months.
4. Which computer is the spare PC, and which disk takes its backups?
