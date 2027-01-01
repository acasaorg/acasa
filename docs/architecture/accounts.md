# Accounts

Status: Partial · Step 1 · Risk: Red · Code: internal/accounts, internal/accounts/access, internal/accounts/mfa, internal/accounts/passkey, internal/password, web/src/features/accounts

Who can sign in to acasa, how they prove who they are, and what they may see.

## Rules

- Passwords are hashed with Argon2id. Planned: optional authenticator codes, and passkeys where HTTPS is valid.
- Sessions are random tokens stored as hashes. No JWTs. A session ends after 30 days without use, and after a year in any case.
- A new session is saved only if the password is still the one that was checked.
- After 5 wrong passwords, an address waits for that name. Nobody can lock out somebody else.
- A member's first password works for 7 days, and only for choosing a new one.
- Two roles: admin and member. Members see only the apps and folders they were given.
- An admin credential changes only with proof of an existing one, checked by `acasa-hostd`. See [root-boundary.md](root-boundary.md).
- The setup code works once, and is compared with constant-time equality.
- The interface always keeps the password as a second way in. Only a member who came through a [remote access provider](network-identity.md) may have none.

## How it works

The decisions and their reasons are in the [design note](../design/2026-12-24-accounts-and-sign-in.md).

**Tables:** `accounts`, `identities (provider, subject)`, `sessions`, and `devices` for [paired phones](device-pairing.md). Later also `api_tokens`. Password, passkey, network identity and later OpenID Connect are all rows in `identities`. That is how the account model supports single sign-on for apps from the first migration.

**Linux users (planned).** An account with file access will get a Linux user with no login shell, and `acasa-hostd` will enable `acasa-filed@<user>.socket`. `internal/hostd/linuxusers.go` already chooses the IDs, and never gives one twice. Nothing makes the users yet. The rules are in [root-boundary.md](root-boundary.md), and [files.md](files.md) explains the worker.

**First sign-in.** The installer prints a one-time setup code, so nobody else on the network can claim a fresh server. Claiming it is the first of [three steps](../design/2026-12-30-onboarding-flow.md).

**Browsers and apps.** A browser gets a cookie that scripts can't read. An app asks for the token itself with `want_token` and sends it as `Authorization: Bearer`. `internal/api/routes.go` checks who asks before it reads the rest of a request.

**The pages.** Everybody has `/settings/account`: the devices where they are signed in, each with a button to sign it out, and their password. Admins have `/people` for members. `web/src/features/accounts/door.tsx` is what a stranger sees.

**Admin credential changes** go to `acasa-hostd` first, with proof of an existing credential. `acasad` updates its own copy only after `acasa-hostd` confirms.

**Passkeys belong to one address (planned).** A passkey made on the Tailscale address does not work on the home network address, so the interface will say where each one works.

Sign-in through a remote access provider is in [network-identity.md](network-identity.md).

## When it fails

| Failure | What happens |
| --- | --- |
| A crash separates the two copies of an admin credential | `acasa-hostd` is right, and `acasad` repairs itself on start |
| The admin password is lost | It is reset only with `sudo acasa admin reset` on the server |
| A passkey doesn't work on this address (planned) | The interface says where it works. The password still does |

## Why this way

One `identities` table for every way to sign in means that a new way is a new row, not a new account system. Random session tokens were chosen over JWTs. No reason was recorded, but a stored session can be ended at once.

## Tests

- The tests in `internal/accounts` run against a real `acasa-hostd` with files of its own. They stop the setup in the middle, reset the server, and let strangers try at the same time.
- `internal/accounts/access`: a grant covers a folder and everything below it, but not a folder whose name only begins the same. Rights are still only in memory.
- `internal/hostd/linuxusers_test.go`: the IDs lie outside every range of systemd, and none is given twice after a list was lost, damaged or restored from an older copy.
- `internal/accounts/mfa/mfa_test.go` verifies RFC 6238 TOTP vectors, two-step enrollment, monotonic replay rejection, 5-failure rate limiting, single-use hashed recovery codes, scoped API token hashing/expiry/revocation, and JSON/slog secret redaction.
- `internal/accounts/passkey/passkey_test.go` verifies HTTPS-only canonical RP-ID/origin rules, canonical Ed25519/P-256 public key validation (rejecting all 8 small-order Ed25519 torsion points), per-address passkey availability reporting, isolated sign-in vs step-up challenge pools, typed `VerifySignIn`/`VerifyStepUpPlan` cross-ceremony/cross-plan protection, strict `clientDataJSON` and `authenticatorData` (`UP`/`UV`/`AT`/`ED`/`BE`/`BS`) checks, `signCount` rollback detection across restarts, last-auth-method protection, and `-race` concurrency.
- [Spike 4](../design/2026-12-24-files-and-proof.md) tried to replace the admin credential from `acasad` without proof. It was refused.
- Changes here are red. See [pull-requests.md](pull-requests.md).

## Not yet

Three packages are written and tested, and no program uses them:

- `internal/accounts/passkey` checks passkeys. Registering one, and the way through `acasad` and `acasa-hostd`, are missing.
- `internal/accounts/mfa` has authenticator codes and API tokens. Tables, API and pages are missing.
- `internal/accounts/access` has the rights to folders. Saving and enforcing them is missing, and so are the Linux users.

Who may open an app is in [apps.md](apps.md).
