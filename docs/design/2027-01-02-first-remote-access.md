# Opening acasa from outside, with Tailscale or Headscale

Status: being built with the proposed answers, and the owner can still change them · 2 January 2027 · Red · [Roadmap Task 7](../../ROADMAP.md)

The smallest part of the agreed [wiring of remote access](2026-12-29-remote-access-wiring-and-sign-in.md) that is useful every day. The rest of that note stays agreed, for later.

## Goal

The owner is not at home, and has Tailscale on their phone. They open acasa and their apps in the browser, as at home, and sign in with their password.

## Out of scope

- "Continue as Maria", so signing in without a password.
- Sharing an app with somebody outside the household, and Tailscale Services.
- WireGuard, Pangolin and NetBird, and plugins that somebody else wrote.
- Running a Headscale server on acasa (Task 11). One that exists already can be used.

## Options and decision

### 1. How the program gets to the server

- **Proposed: it is part of acasa's release,** with a fixed unit `acasa-tailscale.service`, like the other programs. It is built here, and signed with everything else.
- **As a plugin that gets installed:** needs the signed list of plugins, its screens and its updates. None of that helps the first user. It comes with the first plugin from somebody else.

There is one unit for Tailscale and one for Headscale, and only one of them runs. Today the installer and the updater start every unit that can be enabled, so they learn that these two are the admin's choice, also after a rollback.

**The program faces the network, so it must not be in the group `acasa`.** Whoever is in that group reaches `acasa-hostd`, which would give it the password hashes of the admins. So it gets a Linux user, a state folder and a group of its own, and a folder for sockets outside `/run/acasa` that only it and `acasad` share. Both sides check who is at the other end.

### 2. Who starts it

`acasad` may not start units, and [root-boundary.md](../architecture/root-boundary.md) says the same about `acasa-hostd`: it writes a file, and a `.path` unit of systemd does the rest, as for updates.

**Every connection to a network, and every change of it, needs the password of an admin,** tied to the provider, the address of its server and the key. Today an admin's session is enough to connect, so somebody who stole one could take the server into their own network.

### 3. What is reachable

- **Proposed: acasa, and each app that is installed, on one node.** acasa has its usual port and each app the port that it has at home. The same gateway answers, so the same people may open the same apps.
- **A node or Service for each app:** the rule in [remote-access.md](../architecture/remote-access.md) asks for this, because browsers share cookies between the ports of one name. The gateway now [seals cookies](../architecture/apps.md#cookies), and at home all apps share one name already. So one node is as safe as at home, and not safer: cookies that an app doesn't mark as `HttpOnly` stay shared. Headscale has no Services, so there it is the only way. The provider refuses it today (`shared_hostname_cookies`), and that check, the rule and [apps.md](../architecture/apps.md) change together.
- **Only acasa, no apps:** safe, and of little use.

The lists of sealed and readable cookies in `app.yaml` aren't connected to the gateway yet. Uptime Kuma needs none. An app whose session isn't `HttpOnly`, such as Syncthing, stays closed from outside until they are.

The gateway accepts the name of the node as `Host` only for requests that came through the provider. Most of that code exists and nobody calls it.

### 4. Is it encrypted?

The network encrypts everything between the two devices.

- **Tailscale:** the provider has HTTPS with a certificate for the name of the node, and the browser shows it. The gateway sees only the local socket and thinks that it is `http`, so it would refuse each change in an app. The provider therefore says which one it was, and the gateway believes it only together with the token.
- **Headscale:** no certificate, so the browser shows `http`. Passkeys and installing the web app don't work there yet.

### 5. Signing in from there

- Anybody in the same network reaches the sign-in page, also people outside the household. So the limit for wrong passwords counts for each device that the provider names, never for all visitors together. Otherwise one of them could lock out everybody.
- Devices with a tag, and those shared from another network, get no answer at all.
- Somebody who isn't signed in and opens an app comes to the sign-in page at the same address, as at home.

## Thinnest version

1. The program and its units in the release, with their own user, group and sockets. `acasa doctor` knows them.
2. Turning it on and off through `acasa-hostd`, with the password.
3. `acasad` saves what the admin wants, and one loop brings the provider there: after each start of either of them, and when an app is installed, removed or stopped.
4. The gateway knows the names, the scheme and the device of each visitor.
5. The page shows the address, and the store opens an app at the address that the person uses.

## How it fails

| What | What happens |
| --- | --- |
| The provider crashes or the internet is off | acasa works at home as before. systemd starts the program again |
| `acasad` restarts | The node stays connected, and the loop gives it a new token and the apps again. Today a stop of `acasad` disconnects it, and nothing connects it again |
| The provider restarts | It begins without apps, and the loop publishes them again |
| Turning it off fails | The page says that it is still on, until it has worked. Today a second click says that it is off |
| A power cut while it is turned on | The loop compares with what the admin chose |
| Two admins change it at once | One after the other. The second sees what the first did |
| acasa is updated from outside | The connection ends for a moment and comes back. After a rollback, the old program runs again, if it was on |
| An update or a restore is tried out | Nobody comes in from outside until it has worked |
| An admin turns it on with another key or account | The server forgets the old one and joins anew. Turning it off and on again also needs a new sign-in |
| A server comes back from a backup | It isn't connected. The identity of the node isn't in the backup, so that two servers never have the same one, and the choice "on" is taken out of the restored data. The admin signs in again |
| Somebody signs out, or loses their account | Their open connections end at once. Today this takes up to a minute |
| The server is removed from the network, or its key ends | The page says so, and how to sign in again |

It changes no data of people or apps, so none can be lost.

## Done when

- In a virtual machine with its own Headscale server, a second machine on that network opens acasa and Uptime Kuma, and a third one that isn't on it can't. It needs a certificate that both trust, because acasa asks a Headscale server only over HTTPS.
- Restarting `acasad`, the provider and the whole server brings the apps back without a click.
- Wrong passwords from one device don't lock out another.
- After turning it off, open connections are closed.
- The owner opens Uptime Kuma on their phone without Wi-Fi, with a real Tailscale account.

## Questions for the owner

1. Is one node for acasa and all apps right, now that cookies are sealed?
2. Is the password enough at first, without "Continue as"?
3. Do you use Tailscale, or a Headscale server of your own?
