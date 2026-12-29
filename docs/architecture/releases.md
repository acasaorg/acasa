# Releases

Status: Partial · Step 1 · Risk: Red · Code: internal/channel

How a version of acasa gets from `main` to a server, and why a server can trust it.

Working today: the format of the signed list, and servers that check it and download from it, all with a test key. There is no real key and no release, and the website `https://orga.casa` is empty.

## Rules

- Publishing needs the owner's approval, on the owner's own computer.
- The files are built on the owner's computer, never by GitHub Actions. Each one carries proof of which commit built it.
- **For updates, servers trust only the offline key.** The first installation brings that key, and trusts the website that it comes from. See the [design note](../design/2026-12-24-installation.md).
- Agents never touch signing keys or releases.
- Every member of the organisation uses a passkey or a hardware key.

## How it works

| Channel | When |
| --- | --- |
| `edge` | Built from `main`, for the owner's test server |
| `beta` | A tag creates a release here first |
| `stable` | After a week in `beta` without a `P0` or `P1` |

**Signing keys.** An offline key on hardware signs a short-lived release key. The catalogue has its own separate key. See [rollout and signing](https://github.com/acasaorg/acasa-apps/blob/main/docs/rollout-and-signing.md).

GoReleaser builds the files. How a server installs them is in [self-update.md](self-update.md). Each release also opens a pull request in both phone repositories with the new `openapi.json`.

**`release.json`** is the signed list of a channel. It has two parts, `key` and `list`. Each has a `content`, the exact bytes that were signed, and a `signature` (Ed25519). The offline key signs the first, which names the release key. The release key signs the second. In front of the content, the signature covers a text that says what it is for, so it counts for nothing else.

| Part | Fields |
| --- | --- |
| Release key | `number`, `key`, `channels`, `ends` |
| List | `number`, `channel`, `made`, `ends`, `secure_from`, `withdrawn`, `releases` |
| Each release | `version`, `from`, `date`, `share`, `archives` (size and SHA-256 by processor), `news` (by language) |

- **The number of the key counts before the number of the list.** A new release key therefore also ends a stolen one, even when the thief signed the highest number there is. A server that has seen the new key refuses all others, so there is no separate list of keys that no longer count.
- `secure_from` is the oldest version without a known hole. An older one doesn't wait for its turn.
- The website has `<channel>/release.json` and `<version>/acasa-<version>-linux-<processor>.tar.gz`. It must answer without a redirect, and allow a download to go on in the middle (`Range`).
- `share` is how many servers of a hundred may know about the version already.
- The file has at most 48 KB, so that it fits into one request to `acasa-hostd`.
- **The version says the channel:** `v1.2.0` is `stable`, `v1.2.0-beta.1` is `beta`. One that somebody built belongs to none, and never looks. The stable version that ends a beta is offered to `beta` too, and the server is in `stable` from then on.

`internal/channel` checks all of this. `internal/channel/testsign` signs with a **test key** that everybody can calculate. No normal build trusts it. `make programs TEST_VERSION=v99.0.0 TEST_SITE=<address>` makes one that does, for the tests in the browser and in virtual machines. It needs a version for tests and stays in `.dev`, and `make release` stops when a program of a real release has the test key.

## When it fails

- **A bad version is out:** it is withdrawn the same day.
- **The GitHub organisation is taken over:** the attacker's key expires or is revoked, and servers refuse it.

## Why this way

If GitHub held the only key, whoever took over the organisation could update every server. The offline key costs the owner some work for each new release key, and removes that risk.

The first plan built releases with GitHub Actions. The owner decided on 24 December 2026 that nothing relies on it. The computer that builds is now as important as the keys, so how it is kept clean must be decided before the first release.

## Tests

`internal/channel/channel_test.go`: every wrong file, such as another key, a changed byte, an old number, one past its end, and another channel. Also a stolen key, a withdrawn version, and that this build doesn't trust the test key.

## Not yet

The real keys, the website, and the build.
