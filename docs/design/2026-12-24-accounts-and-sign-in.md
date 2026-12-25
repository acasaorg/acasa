# Accounts, setup and sign-in

Status: agreed · 24 December 2026 · [Issue 18](https://github.com/acasaorg/acasa/issues/18)

## Problem

The owner claims a fresh server, signs in and adds the family. [accounts.md](../architecture/accounts.md) has the rules, and [admin proof](2026-12-24-admin-proof.md) covers the half that belongs to `acasa-hostd`. This note decides the half in `acasad`: tables, sessions, wrong passwords, and how the two halves stay in step.

**Not in this version:** passkeys, authenticator codes, API tokens, Linux users, access to single apps and folders, sign-in through a remote provider, and making a member an admin.

## Tables

The first migration of `acasa.db`:

| Table | Content |
| --- | --- |
| `accounts` | A random ID, a name, the role, whether the password must be changed, and when it was created. The name is shown and used for signing in. Capital letters don't matter, in any alphabet, and invisible characters are refused |
| `identities` | One row for each way to sign in: account, provider, subject, secret. In this version only `password`, with the hash as the secret |
| `sessions` | The SHA-256 hash of the token, the account, when it was created and last used, and which browser or app it is |

`devices`, `api_tokens` and the rights to apps and folders arrive with their features. The ID is 26 random characters. It never changes, and is never used again after an account is deleted.

## Setup

1. The person enters the setup code, a name and a password.
2. `acasad` asks whether the server waits for its owner, and stops otherwise. Only one setup runs at a time.
3. `acasad` lets `acasa-hostd` check the code alone. With a wrong one, it stops here and has written nothing.
4. `acasad` saves the account as an admin **without a password**. It can't sign in yet.
5. `acasad` sends the code, the ID and the password to `ClaimServer`.
6. It fetches the hash with `WatchAdmins`, saves it, and signs the person in.

**When `acasa-hostd` clearly refuses, the attempt removes the account that it created itself,** and never one that existed before. After a timeout or a lost connection the account stays, because the claim may have worked. A wrong code gets the same answer whether the name exists or not.

When the setup runs again with the name of an admin who has no password, that account is used again. This covers a setup that stopped in the middle, and `sudo acasa admin reset`: the owner gets a new code and keeps their account.

`acasad` keeps `WatchAdmins` open, and compares itself with the list at the start and after every change. `acasa-hostd` is always right about who proves something with which password:

| `acasa-hostd` | `acasad` | What `acasad` does |
| --- | --- | --- |
| Has the admin | Another hash | Takes over the hash and ends that account's sessions, except the one that changed the password |
| Has the admin | No hash | Takes over the hash. The setup had stopped in the middle |
| Has the admin | A member, or no such account | Nothing, and says so in Activity & Health. An old `acasa.db` came back. The way out is `sudo acasa admin reset` |
| Doesn't have them | An admin with a password | Removes the password and ends the sessions. The account stays |
| Doesn't have them | An admin without a password | Nothing. The setup can use it again |
| Damaged, or not reachable | Anything | Nothing |

**Known limit:** when the owner takes another name after a reset, or after a setup that ended in an unclear error, the first account stays in the list as an admin, can't sign in, and can't be deleted yet. That comes with removing admins.

**`acasad` never makes somebody an admin because of this comparison,** and never deletes an account.

## Members

An admin creates a member with a name and a first password, and tells them. **The member chooses a new one at the first sign-in,** so the admin no longer knows it. Until then, the session can only do that. A member's password is only in `acasa.db`, because it proves nothing to `acasa-hostd`.

An admin can set a new first password for a member who forgot theirs. That ends the member's sessions. **A first password works for 7 days.** The interface suggests a random one. Deleting a member deletes their account, never their files.

## Sessions

- The token is `acasa_` and 256 random bits. Only its hash is stored, so a stolen database opens nothing.
- **A session ends after 30 days without use.** The time of the last use is written at most once an hour. It also ends after a year of use, so that a stolen token doesn't work forever.
- Every request reads the role and the account from the database, so a change counts at once.
- **A new session is saved only if the password is still the one that was checked.** Checking takes a while, and it may have changed in the meantime.
- Browsers get a cookie: `HttpOnly`, `SameSite=Lax`, and `Secure` when the connection is HTTPS. The cookie has another name on HTTPS, because browsers refuse to replace a `Secure` cookie from plain HTTP. Phone apps send the same token in `Authorization: Bearer`.
- Go's `http.CrossOriginProtection` refuses changes that another website starts in the browser. It lets WebSockets through, so every WebSocket checks `Origin` itself.
- `frame-ancestors 'none'` keeps other pages from showing acasa in a frame.
- **Known limit:** acasa answers to every host name, because people choose their own. A website that points its name at the server's address counts as the same site. It gets no cookie, so it can't use a session, but it could guess passwords through a visitor's browser, and make that device wait.
- After `acasa.db` was restored from a backup, all sessions end.
- A person sees their sessions and can end each one. A new password ends all others.

## Apps on the same address

Browsers send a cookie to every port of an address. Without these rules, an app at `acasa.local:8081` would receive the session of everybody who opens it. The gateway follows them, see [apps.md](../architecture/apps.md):

- The gateway removes acasa's cookie from requests to an app, and `Authorization` when it holds a token that starts with `acasa_`.
- It removes acasa's cookie name from the answers of an app, so an app can't sign somebody in as another person.
- The ports of apps listen only on `127.0.0.1`, behind the gateway.
- acasa sets one session cookie, but a script in an app's page can add more, for a longer path or for the whole domain. See below.

### More than one session cookie

Browsers don't say who set a cookie, or for which path. So acasa looks up each one that came:

- **Those that mean nothing don't count.** An app that adds invented ones changes nothing.
- **All that are valid belong to one person:** that is who is signed in.
- **They belong to two people:** nobody is signed in for this request. One was added, and acasa never guesses which. The answer removes the added ones from the browser, and the real one stays.
- **Signing in and signing out end the session of every cookie that came.** So signing out holds also when something was added, and it needs no session itself.
- More than 200 are refused. Browsers keep fewer for one address.

The removal names every path and domain that a cookie of this request can have. It never names `Path=/` without a domain, because that is the real one. All its lines together are at most 16 KB.

**Not chosen:**

- **Taking the first one,** as before. Browsers send the added one first, so people were in the account of whoever wrote the app's script.
- **Accepting none as soon as there are two.** Then every invented cookie signs somebody out, and strangers can make acasa work on the removal.
- **Ending both sessions instead of removing anything.** It needs less code. But then the real cookie means nothing any more, and a script that adds another session right after that puts the person into that account.
- **Refusing without removing.** Signing in again would not help where the added cookie is only for a longer path, because the request to sign in doesn't carry it.

**Known limits:** over plain HTTP, only a separate name for each app, with HTTPS, solves these:

- **A script in an app's page can still put somebody into another account.** acasa sees only that a cookie came, not who set it. If the person isn't signed in, or their session has ended, or if the script first sets so many cookies that the browser drops the real one, then the added cookie is the only one. The person then works in the account of the attacker, who needs an account on this server for it, and could leave files or passwords there. Only the page about one's own account shows whose account it is.
- **The same script can sign people out** as often as they open that app.
- A program outside acasa on the same server can receive acasa's cookie.

## Wrong passwords

- After 5 wrong ones in a row from one address for one name, that address waits a minute for that name, then twice as long each time, up to 15 minutes. Other addresses and other names don't wait, so nobody can lock out somebody else.
- Whole addresses count, also with IPv6. All devices in a home share the first half of theirs, so a guest could otherwise make the owner wait.
- One address has at most two passwords being checked or waiting, so it can't fill the line for everybody.
- Wrong old passwords count too when somebody changes a password, or a stolen session could guess.
- The same answer, after the same time, for a wrong password and for a name that doesn't exist.
- At most two passwords are checked at a time, because each check takes 64 MB. The others wait in line, and after 10 seconds get "try again".
- The counters are in memory, and their number is limited. A restart clears them.
- The address is that of the connection. A forwarding header is never believed, unless it comes from a remote access provider that acasa runs itself.

This doesn't stop somebody with many addresses, and with IPv6 every device can have many. Against guessing, the 12 characters and the list of common passwords help. But such a device can also make others wait in line, and nothing here prevents that. It has to be in the network, because acasa isn't open to the internet unless the owner makes it so.

## Requests

| Request | Who | About |
| --- | --- | --- |
| `GET /api/v1/setup` | Everybody | Whether the server waits for its owner, is ready, or is damaged |
| `POST /api/v1/setup` | Everybody, with the code | Creates the first admin and signs them in |
| `POST /api/v1/session` | Everybody | Signs in |
| `GET /api/v1/session` | Signed in | Who I am |
| `DELETE /api/v1/session` | Everybody | Signs out: ends the session of every cookie that came |
| `GET /api/v1/sessions`, `DELETE /api/v1/sessions/{id}` | Signed in | My sessions |
| `POST /api/v1/password/change` | Signed in, also with a first password | A new password, with the old one. For an admin, it goes to `acasa-hostd` as a plan with its proof |
| `GET`, `POST /api/v1/accounts`, `PATCH`, `DELETE /api/v1/accounts/{id}`, `POST /api/v1/accounts/{id}/password/reset` | Admins | The family. **`PATCH` changes only the name, and `DELETE` and a first password are refused for an admin.** Removing an admin needs a plan and its proof in `acasa-hostd` |

**Every request is closed unless its registration says otherwise.** A route has to state its audience, and a test fails for one that doesn't, also for routes outside the API, such as uploads and live updates. There are four: `Everybody`, `FirstPassword`, `SignedIn` and `Admins`. A session with a first password reaches only the first two. So a forgotten check locks people out instead of letting them in.

## How it can fail

| Failure | What happens |
| --- | --- |
| Somebody else opens the page first | Without the code they see only that the server waits for its owner |
| `acasa-hostd` is down | Everybody can still sign in, also with an admin password that was changed in the last moment before. Changing an admin password says what is missing |
| Crash between the two halves | Repaired at the next start, see the table |
| Somebody listens on the network, on plain HTTP | They can read the setup code, passwords and sessions. See [https.md](../architecture/https.md) |
| A stolen `acasa.db` | No usable session. The hashes allow guessing, so only good passwords stay safe |
| The disk is full | Everybody who is signed in stays so. Nobody can sign in newly, because a session has to be saved |
| `acasa.db` is lost, but not the files of `acasa-hostd` | Nobody can sign in. A backup, or `sudo acasa admin reset` and a new setup |

## Rejected

- **Locking an account after wrong passwords.** Every guest on the network could then lock out the owner.
- **Invitations by link.** Better than a first password, but they need an address that works, and an email server that most homes don't have. They can join later, with the pairing of phones.
- **An email address as the name.** A home server doesn't need it, and children may have none.

## Tests

Every row of both tables, with a stop after each step of the setup. A member who tries every admin request. A route without a stated audience. Sessions that ended, expired or belong to a deleted account. Waiting per address, with many names and addresses. A cookie that another website or an app tries to use.
