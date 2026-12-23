# Admin proof and audit log in acasa-hostd

Status: proposed · 24 December 2026 · [Issue 17](https://github.com/acasaorg/acasa/issues/17)

## Problem

`acasa-hostd` may do important things only when the admin has proved that they want them. [root-boundary.md](../architecture/root-boundary.md) has the rules and [spike 4](2026-12-24-files-and-proof.md) tried them. This note decides the details for the first real version: requests, files on disk, and what happens after a crash.

**In this version:** the first admin password with the setup code, changing it, more admins, and the audit log. **Not yet:** passkeys, which need a valid address first, apps, disks, and `sudo acasa admin reset`.

## Requests

gRPC over the Unix socket, defined in `proto/acasa/hostd/v1/hostd.proto`.

| Request | Needs proof | About |
| --- | --- | --- |
| `GetStatus` | No | Version, and whether the server still waits for its first admin |
| `ListAdmins` | No | Account IDs and password hashes, so that `acasad` can repair its own copy |
| `MakePlan` | No | Takes one action from a fixed list. Changes nothing. Returns an ID and when it expires |
| `ConfirmPlan` | Yes | Takes the ID and one proof. Runs the plan |
| `ListAuditEntries` | No | Reads the audit log, a page at a time |

The actions are a `oneof` in the contract: `SetPassword` for an account, and `RemoveAdmin`. A new action is a new entry in that list, and so a red change. There is no text field that `acasa-hostd` interprets.

`SetPassword` for an unknown account makes it an admin. The last admin can't be removed.

`acasad` already holds a copy of the hashes, so `ListAdmins` gives a taken-over `acasad` nothing new.

## Plans

- A plan lives only in the memory of `acasa-hostd`, for 5 minutes. A restart forgets it, and the admin asks again.
- It gets one attempt. A wrong proof ends it.
- At most 16 are open. More are refused until one expires.
- A new password is hashed when the plan is made. The plan keeps only the hash.
- Plans run one after the other, never two at the same time.

## Proofs

**Setup code.** Valid only while there is no admin, and only for `SetPassword`. It has 12 characters from an alphabet without `0`, `O`, `1`, `I`, `L` and `U`, which is about 58 bits. That is too much to guess, so wrong codes don't lock anything. Otherwise anybody on the network could keep the owner out.

**Password.** Of any admin. After 5 wrong ones in a row for an account, that account's password isn't checked for a minute, also when it is right. Only one password is checked at a time, because each check takes 64 MB of memory.

**New passwords have at least 12 characters,** and no rule about digits or symbols. `acasa-hostd` checks the length itself.

Passwords are hashed with Argon2id: 64 MiB, 3 passes, 4 lanes. This is the second recommended setting of RFC 9106. The hash is stored in the usual text form with its settings, so they can become stricter later. `acasad` uses the same code, in `internal/password`.

## Files

All in `/var/lib/acasa/hostd`, which only root can open.

| File | Content |
| --- | --- |
| `setup.json` | A SHA-256 hash of the setup code. The installer creates it with a command of `acasa-hostd`. It is deleted once there is an admin |
| `admin-credentials.json` | A format version, and for each admin the account ID and the password hash |
| `audit.jsonl` | One line of JSON for each entry |

What the files mean together:

| `setup.json` | `admin-credentials.json` | Meaning |
| --- | --- | --- |
| Yes | No | A fresh server. The setup code works |
| No | Yes | Normal |
| Yes | Yes | A crash during setup, after the password was saved. The credentials count, and `setup.json` is deleted at the start |
| No | No | **Damaged. Every plan is refused.** It never means "not set up yet", or deleting one file would hand the server to whoever comes first |

A file that can't be read, or has a newer format version, also refuses every plan. `acasa-hostd` still starts, answers `GetStatus` with the problem, and shows the audit log.

`admin-credentials.json` is replaced as a whole: write a new file, flush it, move it over the old one, flush the folder. So after a power cut, either the old or the new password works, never none.

## Audit log

- An entry has a number, a time, the acasa version, an action, the account that gave the proof, a result and details.
- **Two entries for each plan that runs:** one before it starts and one with its result. If the first can't be written, for example on a full disk, the plan doesn't run. A start without a result means that the power went in between.
- Refused proofs are recorded too. While a password is locked, further attempts are not, so nobody can fill the disk with them.
- Passwords, codes and hashes are never recorded.
- Each entry is flushed to disk before the next step.
- **A damaged line is skipped and reported,** and the rest stays readable. When the file ends in half a line, the next entry starts on a new one.
- **Unknown actions are passed on as they are,** because an older version must be able to show what a newer one wrote.

A separate signature or chain of hashes was rejected. Whoever can change this file is root, and could change the check as well.

## How it can fail

| Failure | What happens |
| --- | --- |
| A taken-over `acasad` makes plans | Nothing runs without a proof. It can fill the 16 places, but it could also simply stop passing requests on |
| It sees a password that passes through | It can use it. This known limit is in [root-boundary.md](../architecture/root-boundary.md), and passkeys solve it |
| It guesses passwords | 5 a minute. With 12 characters or more that leads nowhere, and every round is in the audit log |
| Power cut in the middle of a change | The old or the new password is valid. The audit log shows a start without a result |
| Disk full | Nothing changes, and the answer says why |
| A crash after the change, before `acasad` knows | `acasad` compares with `ListAdmins` when it starts |

## Rejected

- **`acasad` asks `acasa-hostd` at every sign-in,** instead of keeping a copy. There would be nothing to repair. But then nobody could sign in and see what is wrong when `acasa-hostd` is down, and anybody at the sign-in page could lock the password for root actions.
- **Locking longer after each wrong round.** A taken-over `acasad` could then lock the admin out for days.
- **Plans on disk.** They would survive a restart, but nobody needs a plan older than a few minutes.

## Tests

The attempts of spike 4, over a real socket. In addition: every row of the table of files, a write that stops at each step, a log with a damaged line in the middle and half a line at the end, an entry with an unknown action, 17 plans, and two confirmations of one plan at the same time.
