# Accounts

Status: Partial · Step 1 · Risk: Red · Code: internal/accounts, internal/accounts/access, internal/accounts/mfa, internal/accounts/passkey, internal/password, web/src/features/accounts

Who can sign in to acasa, how they prove who they are, and what they may see.

## Rules

- Passwords are hashed with Argon2id. Authenticator codes are optional. Passkeys work where HTTPS is valid.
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

**Tables:** `accounts`, `identities (provider, subject)` and `sessions`, later also `devices` and `api_tokens`. Password, passkey, network identity and later OpenID Connect are all rows in `identities`. That is how the account model supports single sign-on for apps from the first migration. The `devices` table arrives in step 6, with [device pairing](device-pairing.md).

**Linux users.** An account with file access gets a matching Linux user with no login shell in a reserved ID range, and `acasa-hostd` enables `acasa-filed@<user>.socket`. See [files.md](files.md).

**First sign-in.** The installer prints a one-time setup code, so nobody else on the network can claim a fresh server.

**Browsers and apps.** A browser gets a cookie that scripts can't read. An app asks for the token itself with `want_token` and sends it as `Authorization: Bearer`. `internal/api/routes.go` checks who asks before it reads the rest of a request.

**Admin credential changes** go to `acasa-hostd` first, with proof of an existing credential. `acasad` updates its own copy only after `acasa-hostd` confirms.

**Passkeys belong to one address.** A passkey made on the Tailscale address does not work on the home network address, so the interface says where each one works.

Sign-in through a remote access provider is in [network-identity.md](network-identity.md).

## When it fails

| Failure | What happens |
| --- | --- |
| A crash separates the two copies of an admin credential | `acasa-hostd` is right, and `acasad` repairs itself on start |
| The admin password is lost | It is reset only with `sudo acasa admin reset` on the server |
| A passkey doesn't work on this address | The interface says where it works. The password still does |

## Why this way

One `identities` table for every way to sign in means that a new way is a new row, not a new account system. Random session tokens were chosen over JWTs. No reason was recorded, but a stored session can be ended at once.

## Tests

- The tests in `internal/accounts` run against a real `acasa-hostd` with files of its own. They stop the setup in the middle, reset the server, and let strangers try at the same time.
- `internal/accounts/access/access_test.go` verifies reserved Linux UID/GID allocation (systemd-safe `60514..61183` bounds, fail-closed `/etc/passwd` and `/etc/group` collision checks, persisted `HighWaterUID` monotonic non-reuse across restarts, `--`-terminated `useradd`/`groupadd` args, `/usr/sbin/nologin` shell, `acasa-filed@<user>.socket` naming), deny-by-default app and folder ACLs (segment-boundary matching preventing sibling-prefix leaks, longest-prefix specificity for overlapping read/write grants, NFC and `.acasa*` folder denial, `MustChangePassword` blocking), bound expiring step-up admin promotion/demotion rules (including self-demotion and zombie-admin guards), and `-race` concurrency.
- `internal/accounts/mfa/mfa_test.go` verifies RFC 6238 TOTP vectors, two-step enrollment, monotonic replay rejection, 5-failure rate limiting, single-use hashed recovery codes, scoped API token hashing/expiry/revocation, and JSON/slog secret redaction.
- `internal/accounts/passkey/passkey_test.go` verifies HTTPS-only canonical RP-ID/origin rules, canonical Ed25519/P-256 public key validation (rejecting all 8 small-order Ed25519 torsion points), per-address passkey availability reporting, isolated sign-in vs step-up challenge pools, typed `VerifySignIn`/`VerifyStepUpPlan` cross-ceremony/cross-plan protection, strict `clientDataJSON` and `authenticatorData` (`UP`/`UV`/`AT`/`ED`/`BE`/`BS`) checks, `signCount` rollback detection across restarts, last-auth-method protection, and `-race` concurrency.
- [Spike 4](../design/2026-12-24-files-and-proof.md) tried to replace the admin credential from `acasad` without proof. It was refused.
- Changes here are red. See [pull-requests.md](pull-requests.md).

## Not yet

- The screens. The requests work, and `api/openapi.json` lists them.
- The rules for apps on the same address, which come with the gateway.
- Passkey WebAuthn registration/CBOR attestation & HTTP/gRPC wiring into `acasad`/`acasa-hostd` (the core assertion & plan-signing verifier is in `internal/accounts/passkey`), SQLite/API wiring for `internal/accounts/mfa` (TOTP & API tokens), and SQLite/API/`acasa-hostd` wiring for `internal/accounts/access` (Linux user creation, role promotion, and per-app/folder grant persistence).
