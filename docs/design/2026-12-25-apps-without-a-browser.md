# Apps without a browser

Status: goes ahead as recommended, see the [decisions of 27 December](2026-12-27-decisions-for-the-next-steps.md) · 25 December 2026

## Problem

The [gateway](../architecture/apps.md) lets in only people with a session of acasa. A browser gets one at the sign-in page. These can't:

- **Phone and TV apps:** Jellyfin, Bitwarden for Vaultwarden, Immich, Nextcloud and Home Assistant.
- **Calls from other services:** the push addresses of Uptime Kuma.
- **Public pages:** the status pages of Uptime Kuma.

For most of these apps the phone is the main way in, so this has to be decided before the first of them is offered. Nothing here was tried yet.

## Options

The door for updates and the removal of forged headers stay in every option.

| Option | Works for | What it exposes |
| --- | --- | --- |
| **1. Browsers only,** as today | None of these | Nothing |
| **2. The app signs people in itself.** An admin switches off acasa's check for one app | All | The whole app, to everybody who reaches its port: on the home network also guests and smart devices. A hole in the app before its sign-in is then open to them. The list of who was given the app no longer counts |
| **3. Some paths are open,** named in the signed `app.yaml` | Push addresses, public pages | Only those paths, if the gateway and the app read a path in the same way. With `..`, `%2F` or `//` they may not, so anything unusual has to be refused |
| **4. The device is known,** through a [remote access](../architecture/remote-access.md) provider | Phones, computers and TVs that can join the network | Every program on that device can reach the apps that its owner was given. Whoever holds the unlocked device can too |
| **5. A secret for each device,** sent with every request | Only apps that can send a header or a certificate of their own. Most can't | Little. The secret can be ended for one device |
| **6. An address stays open** for some hours after somebody signed in from it | Phones, but no TV | The app, to everybody with the same address. On a home network, an address is easy to take |

## Recommendation

1. **Option 4 for phones and computers.** It keeps the list of who may open what, needs nothing from the app, and works away from home. It needs the provider connected to the gateway, and one change to the rules in [network-identity.md](../architecture/network-identity.md): today a person presses "Continue as Maria" first, and an app can't. The gateway would let in a device that is linked to an account, for the apps of that account only, and only on the provider's own way in.
2. **Option 2 as a choice of the admin,** for TVs and for homes without a provider. Off by default, one app at a time, and only for apps whose `app.yaml` says that they have a sign-in of their own. The interface says in plain words who can then reach the app. It never applies to an app that is published for the internet.
3. **Option 3 only for push addresses and public pages,** and only with paths from the signed catalogue. Nobody types a path. It can come later.

Rejected: option 5, because most of these apps can't do it, and option 6, because an address proves nothing.

## For the owner to decide

- May a linked device open its apps without "Continue as"?
- Does option 2 exist at all, or do TVs have to wait?
- Until then, does the store offer these apps with a note that only the browser works, or not at all?

## How it can fail

- **A website points its name at the server** and uses a visitor's browser. Today the missing session stops it. With options 2, 3 and 4 nothing would, so the gateway has to refuse unknown names in `Host` first.
- **Option 2 comes too early.** Apps share their cookies, so one app can take the sessions of the others. Without acasa's check, such a session is enough for everybody who reaches the port. What has to come first is in [names and cookies of apps](2026-12-25-app-names-and-cookies.md).
- **An admin forgets that option 2 is on.** The list of apps has to show it.
- **An update opens a new path** under one that option 3 allows. The review of an app has to look at these paths each time.
- **A phone is lost.** Its owner or an admin removes the device, and its connections end within a minute.

## Tests

For option 2: a stranger reaches the app that was switched, no other one, and nothing while its door is closed. For option 3: every unusual way to write a path. For option 4: a device that isn't linked, that was removed, or whose owner wasn't given the app.
