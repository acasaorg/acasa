# Accounts

Status: Planned · Step 1 · Risk: Red · Code: internal/accounts

Who can sign in to acasa, how they prove who they are, and what they may see.

## Rules

- Passwords are hashed with Argon2id. Authenticator codes are optional. Passkeys work where HTTPS is valid.
- Sessions are random tokens stored as hashes. No JWTs.
- Two roles: admin and member. Members see only the apps and folders they were given.
- An admin credential changes only with proof of an existing one, checked by `acasa-hostd`. See [root-boundary.md](root-boundary.md).
- The setup code works once, and is compared with constant-time equality.
- The interface always keeps the password as a second way in.

## How it works

**Tables:** `accounts`, `identities (provider, subject)`, `sessions`, `devices`, `api_tokens`. Password, passkey, network identity and later OpenID Connect are all rows in `identities`. That is how the account model supports single sign-on for apps from the first migration. The `devices` table arrives in step 6, with [device pairing](device-pairing.md).

**Linux users.** An account with file access gets a matching Linux user with no login shell in a reserved ID range, and `acasa-hostd` enables `acasa-filed@<user>.socket`. See [files.md](files.md).

**First sign-in.** The installer prints a one-time setup code, so nobody else on the network can claim a fresh server.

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

- [Spike 4](../design/2026-12-24-files-and-proof.md) tried to replace the admin credential from `acasad` without proof. It was refused.
- Changes here are red. See [pull-requests.md](pull-requests.md).

## Not yet

Everything. There are no accounts today.
