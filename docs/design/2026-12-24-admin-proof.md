# Admin proof and audit log in acasa-hostd

Status: agreed · 24 December 2026 · [Issue 17](https://github.com/acasaorg/acasa/issues/17)

## Problem

`acasa-hostd` may do important things only when the admin has proved that they want them. [root-boundary.md](../architecture/root-boundary.md) has the rules and [spike 4](2026-12-24-files-and-proof.md) tried them. This note decides the details for the first real version: requests, files on disk, and what happens after a crash.

**In this version:** the first admin with the setup code, more admins, changing a password, a way back in with `sudo`, and the audit log. **Not yet:** passkeys, which need a valid address first, apps, disks, and `sudo acasa plan show`.

## Requests

gRPC over a Unix socket that belongs to `root:acasa` with mode `0660`, in a folder that only root can change, so that nobody can put a false socket in its place. It is defined in `proto/acasa/hostd/v1/hostd.proto`.

| Request | Needs | About |
| --- | --- | --- |
| `GetStatus` | Nothing | Version, and whether the server waits for its owner, is ready, or is damaged |
| `ClaimServer` | The setup code | Creates the first admin |
| `WatchAdmins` | Nothing | Account IDs and password hashes, now and after every change, so that `acasad` can keep its own copy right. An empty list while the server waits for its owner. An error when the credentials are damaged, never an empty list |
| `MakePlan` | Nothing | Takes one action from a fixed list. Changes nothing. Returns an ID and when it expires |
| `ConfirmPlan` | A proof | Takes the ID and one proof. Runs the plan |
| `ResetAdmins` | Root on the server | Removes all admin credentials and returns a new setup code. For `sudo acasa admin reset` |
| `ListAuditEntries` | Nothing | Reads the audit log, a page at a time |
| `WatchAuditEntries` | Nothing | Sends every new entry. Added on 25 December with the [timeline](../architecture/activity.md) |

The actions are a `oneof` in the contract: `AddAdmin`, `ChangePassword` and `RemoveAdmin`. A new action is a new entry in that list, and so a red change. There is no text field that `acasa-hostd` interprets.

- `AddAdmin` is refused for somebody who is an admin already, and `ChangePassword` for somebody who isn't. The last admin can't be removed. **These conditions are checked when the plan is made, and again when it runs,** because another plan may have run in between.
- **An account ID is 26 random characters,** and `acasa-hostd` accepts nothing else. With numbers, a new member could get the ID of a deleted admin.
- For `ResetAdmins`, the kernel says which user is on the other side of the socket. `acasad` can't pretend to be root.

## The first admin

`ClaimServer` is one request and not a plan, so that nobody can block it by making plans.

1. Check the setup code. Only then hash the password, which takes 64 MB of memory.
2. Save the credentials, then delete the setup code.

`acasad` saves the account before it calls `ClaimServer`. So after a crash, no admin exists that `acasad` doesn't know. That account has no password and can't sign in, and an attempt removes the account that it created itself when `acasa-hostd` clearly refuses. After a lost connection the account stays, because the claim may have worked. It gets its hash only from `WatchAdmins`.

The code has 12 characters from an alphabet without `0`, `O`, `1`, `I`, `L` and `U`, which is about 58 bits. That is too much to guess, so wrong codes don't lock anything. Otherwise anybody on the network could keep the owner out.

## The way back in

`ResetAdmins` helps after a lost password, damaged files or a break-in.

1. Write a new `setup.json`, then delete the credentials. After a crash in between, the old admins still count, and the reset can be repeated.
2. `WatchAdmins` sends an empty list. `acasad` removes the passwords of all admins and ends their sessions at once, so an intruder is signed out.
3. The owner claims the server again. With the name of an existing admin, they keep that account with its files and apps.
4. **After a break-in, the owner looks through the list of members.** A reset removes only admins. Somebody who was an admin can have added a member, who stays signed in and can still sign in. Remove everybody who doesn't belong there.

**What the reset doesn't wait for,** because nothing else would help then. The same goes for the claim with the code that it returns. Every other change is still refused:

| Broken | What happens |
| --- | --- |
| The audit log can't be written | The change is made. The answer and the system's log say that it is missing |
| The journal of an update is damaged, and the updater doesn't run | The change is made, and the answer says so. The updater can't go back with such a journal, but a person who repairs it by hand can put the old admins back. Then reset again. acasa doesn't start after a restart of the server until the journal is repaired, see [self-update](2026-12-24-self-update.md) |

**It is still refused** while an update is open or its program runs, because going back would bring the old admins back. The lock in `/run` says whether it runs. It is also refused when the journal can't even be read, for example because of a broken disk: it may be readable again later. The message names the file. When the setup files themselves can't be written, for example on a full disk, there is no new code and the old admins stay.

## Plans

- A plan lives only in the memory of `acasa-hostd`, for 5 minutes. A restart forgets it, and the admin asks again.
- It gets one attempt. A wrong proof ends it, and so does an attempt while the password is locked.
- At most 16 are open. More are refused until one expires, before anything is hashed. `acasad` passes plans on only for signed-in admins.
- A new password is hashed when the plan is made. The plan keeps only the hash.
- Changes run one after the other. `WatchAdmins` stays open beside them, and each of its messages carries the whole list. A plan that has started runs to its end, also when the caller goes away. One whose caller left before that doesn't start.
- A request has at most 64 KB, and a connection at most 32 at a time. The number of connections isn't limited, because a full list would also keep `sudo acasa admin reset` out.

## Passwords

- A proof is the password of any admin. After 5 wrong ones in a row for an account, that account's password isn't checked for a minute, also when it is right. A proof for an account that is no admin is refused without hashing.
- **New passwords have at least 12 characters,** aren't on a list of common ones, and use at least 5 different characters. There is no rule about digits or symbols.
- They are hashed with Argon2id: 64 MiB, 3 passes, 4 lanes. This is the second recommended setting of RFC 9106. The hash is stored in the usual text form with its settings, so they can become stricter later.
- `ă` can be stored as one character or as two. Both count as the same password.
- `acasad` uses the same code, in `internal/password`.

## Files

Only root can open them.

| File | Content |
| --- | --- |
| `/var/lib/acasa/hostd/setup.json` | A SHA-256 hash of the setup code. The installer creates it with a command of `acasa-hostd` |
| `/var/lib/acasa/hostd/audit.jsonl` | One line of JSON for each entry |
| `/var/lib/acasa/hostd/state/admin-credentials.json` | A format version, and for each admin the account ID and the password hash |

**Only the folder `state` is ever copied and restored.** So a used setup code can't come back, and the audit log never loses an entry.

What `setup.json` and `admin-credentials.json` mean together:

| `setup.json` | `admin-credentials.json` | Meaning |
| --- | --- | --- |
| Valid | Doesn't exist | A server that waits for its owner |
| Any or none | Valid, with at least one admin | Ready. A `setup.json` is left over from a crash, and is deleted |
| Any or none | Can't be read, has no admin, or has a newer format | **Damaged** |
| Missing or can't be read | Doesn't exist | **Damaged** |

**Damaged means that every plan and every claim is refused.** It never means "not set up yet", or deleting one file would hand the server to whoever comes first. `acasa-hostd` still starts, says what is wrong, and shows the audit log. The same goes for an audit log that can't be written: every change is refused until it can. The way out is a backup or `sudo acasa admin reset`, which works in both cases. A log that can't be written has to be repaired as well, before other admins can be added.

The installer's command refuses to make a code when credentials exist, in any condition.

A file is replaced as a whole: write a new one, flush it, move it over the old one, flush the folder. So after a power cut, either the old or the new password works, never none. If only the last flush fails, the change counts as made, because the new file is already the one that everybody reads.

## Audit log

- An entry has a number, a time, the acasa version, an action, a result, who gave the proof, and details such as the plan and the account that it is about.
- **Two entries for each change:** one before it starts and one with its result. If the first can't be written, for example on a full disk, nothing changes, except for the [way back in](#the-way-back-in). If only the second can't be written, the change is made, the answer says so, and the missing entry is in the system's log. A start without a result also remains after a power cut.
- Refused proofs, the start of a lock and a start with damaged files are recorded too. In a refused proof, the account is only claimed, and the entry says so.
- **Nobody can fill the disk with refusals.** At most 5 in a minute for each admin, 5 for all strangers together, and 100 in a day for everybody. The hundredth says that more may be missing.
- Passwords, codes and hashes are never recorded.
- Each entry is flushed to disk before the next step.
- **A damaged line is skipped and reported,** and the rest stays readable. When the file ends in half a line, the next entry starts on a new one.
- **Unknown actions are passed on as they are,** because an older version must be able to show what a newer one wrote.

A signature or chain of hashes was rejected. Whoever can change this file is root, and could change the check as well.

## After a rollback of acasa

`acasa-updater` replaces the whole folder `state` with the copy, so no newer file stays behind. The audit log stays and its numbers go on.

**While an update is open in the updater's journal, `acasa-hostd` refuses `ClaimServer`, `ConfirmPlan` and `ResetAdmins`.** So a rollback can't undo a changed password or bring back a removed admin. This is built together with [self-update](../architecture/self-update.md), and so is the entry about the rollback. It carries the ID of the update, so that it is written only once.

## How it can fail

| Failure | What happens |
| --- | --- |
| A taken-over `acasad` makes plans | Nothing runs without a proof. It can fill the 16 places, but it could also simply stop passing requests on |
| It sees a password that passes through | It can use it. This known limit is in [root-boundary.md](../architecture/root-boundary.md), and passkeys solve it |
| It sees the setup code, which also passes through it | It can become an admin, but only during the setup or after a reset |
| It guesses passwords, or somebody steals `acasa.db` | They have the hash and can guess on their own computer, without a limit and without a trace. Only a good password protects against that |
| Power cut in the middle of a change | The old or the new password is valid. The audit log shows a start without a result |
| Disk full | Nothing changes, and the answer says why. Only when the disk becomes full in the middle, the change is made and its second entry is missing |
| A crash after the change, before `acasad` knows | `acasad` gets the list from `WatchAdmins` when it connects |

## Rejected

- **`acasad` asks `acasa-hostd` at every sign-in,** instead of keeping a copy. There would be nothing to repair, and no second hash to steal. But then nobody could sign in and see what is wrong when `acasa-hostd` is down, and anybody at the sign-in page could lock the password for root actions.
- **Locking longer after each wrong round.** A taken-over `acasad` could then lock the admin out for days.
- **Plans on disk.** They would survive a restart, but nobody needs a plan older than a few minutes.

## Tests

The attempts of spike 4, over a real socket. In addition: every row of the table of files, a save that fails, a log with a damaged line in the middle and half a line at the end, an entry with an unknown action, 17 plans, two confirmations of one plan at the same time, conditions that changed between making and confirming a plan, and a reset by somebody who isn't root.
