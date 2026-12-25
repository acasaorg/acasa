# Names and cookies of apps

Status: proposed · 25 December 2026 · Red · **Only the owner can agree to this.** Until then, nothing here is decided and nothing gets built.

## Recommendation

**Both, in this order:**

1. **Before the first app: the gateway renames the `HttpOnly` cookies of each app.** It works at every address, also at an IP address, which is all that a new server has today.
2. **Then a name of its own for each app,** wherever a name is possible. Only this separates apps fully. At home, the name would be like `acasa-photos.local`.
3. **Remote access uses only names or addresses of their own,** from the first app on. A provider that can't do that doesn't publish apps.

Renaming alone leaves gaps. Names alone don't help the many people who open acasa by its IP address.

## Problem

Browsers keep cookies by host name, not by port. All apps on one address therefore share them. Tried in Firefox with two apps on one host: one app received the other's session cookie, although it was `HttpOnly`, and could replace it.

So a bad app, or a good one that was broken into, can take the sessions that its visitors have in other apps. To use one, somebody also needs acasa's permission for that other app. acasa's own session is taken out before a request reaches an app. The details are in [apps.md](../architecture/apps.md#cookies).

## What each option does

| | Renamed cookies | A name for each app | Both |
| --- | --- | --- | --- |
| **An app receives another one's `HttpOnly` cookies** | No | No | No |
| **It receives those that scripts can read** | **Yes.** Their names can't change, because the app's own page looks for them | No | No |
| **Its page adds a false cookie for another app** | **Yes** | No with `.local`. **Yes** below one parent name, such as `home.example` | With HTTPS, not for renamed cookies. For others yes, below one parent |
| **Two apps use the same cookie name** | Solved for `HttpOnly` ones | Solved | Solved |
| **Its page sends requests to another app in the visitor's name** | Possible, as today | Much harder with `.local`. Possible below one parent | As with names |
| **What it needs** | About 40 lines in the gateway | Names, certificates, and a new way to sign in | |

**Renaming** means that `session` of the app Photos is stored in the browser as something like `acasa_app_photos_session`. The gateway gives Photos its own cookies back under the old name, and no renamed ones of others. It also takes out `Domain`, so that a cookie counts for one name only. The app notices nothing.

**With names, one sign-in must reach all apps.** acasa's session belongs to acasa's name, so the browser doesn't send it to `acasa-photos.local`. The gateway would send the visitor to acasa, which sends them back with a code that works once, for a short time and for this app only. The app's name then gets a session that is good for this app and nothing else. Signing out of acasa has to end those too. This is the larger part of the work, and needs a design of its own.

## What it means in each home

### At home, without a domain

- **Names:** `acasa-photos.local`, announced by the server itself, as `acasa.local` will be.
- **Not `photos.acasa.local`.** Many Linux computers [refuse `.local` names with more than two parts](https://github.com/avahi/nss-mdns#readme). The apps would also have a common parent, for which a page can set cookies.
- **Certificates:** none that browsers trust, for any `.local` name. It stays plain HTTP, so no passkeys, and others on the network can read along. Names don't change that.
- **Not every device finds `.local` names,** such as some TVs and older phones. The address with a port, such as `192.168.1.10:8103`, has to keep working, and there only the renaming protects.

### At home, with a domain

- **Names:** `photos.home.example`, next to `acasa.home.example`. The domain's DNS has to lead them to the server.
- **Certificates:** real HTTPS, without opening the server to the internet. The simplest is one certificate for `*.home.example`. It needs [proof through DNS](https://letsencrypt.org/docs/challenge-types/), so acasa needs a key for the user's DNS provider. That key is a secret that can do a lot: it should be good for this one zone only.
- One certificate for each app also works, but then everybody can read the names of the apps in the public lists of certificates.
- **The apps have a common parent,** so a page can still set cookies for all of them. With HTTPS, the gateway can give renamed cookies a name that begins with `__Host-`. Browsers refuse to let another name set those. This is why both together are better than one.
- **Some routers block public names that lead to a home address.** The setup has to test this and explain it.

### With Tailscale

| How apps are published | Name of its own | Certificate |
| --- | --- | --- |
| **On acasa's own node, with other ports.** The code does this today when Services are off | **No.** They share cookies with each other and with acasa | One, from Tailscale |
| **A Service for each app** | Yes | From Tailscale, for each name. To be tried |
| **A node for each app** | Yes | From Tailscale, for each name. Costs memory |

- **Recommended:** apps are never published on acasa's own node. The household chooses Services, which need a tag and an approval in Tailscale's console, or a node for each app. How much memory a node takes isn't measured yet.
- This changes the present plan that the household uses one node, and that only apps shared with outsiders get their own.
- Names of one network, such as `photos.tail1234.ts.net`, have a common parent. So the renaming with `__Host-` helps here too.
- **Headscale** has no Services and no certificates. Only a node for each app is left, with plain HTTP inside the encrypted tunnel.

### With the other providers

WireGuard gives each app an address of its own. Pangolin gives each a name below the user's domain, with a certificate. NetBird is planned with one peer for each app. All three fit the rule.

## Not recommended

- **Only a warning, and the review of each app.** A review doesn't find a hole that somebody discovers next year.
- **Paths, such as `acasa.local/photos`.** Apps would share everything, not only cookies.
- **An IP address for each app at home.** The router gives them out, and not every network allows several for one computer.
- **Renaming all cookies.** Pages that read their own cookies would stop working.

## What has to be settled before the first app can be installed

1. **The owner says yes or no to this note.**
2. **The form of the names,** even if they are built later. An app keeps its [main address](2026-12-25-app-address.md) for links and passkeys, and changing it later breaks them. That note uses `http://acasa.local:8103` as its example. If names come later, an admin has to be asked before an app moves to one.
3. **The renaming is built and tested.** Adding it later is possible, but signs everybody out of every app once.
4. **Which cookies of the first ten apps aren't `HttpOnly`.** If one of them is a session, renaming doesn't protect that app. Its entry in the catalogue has to say so, or it waits for names. Nobody has looked yet.
5. **The Tailscale provider no longer puts apps on acasa's own node,** and `acasad` refuses a provider that reports the same host for two apps, or acasa's own. This only has to be ready before the first app is published, not before it is installed at home.
6. **The gateway refuses unknown names,** as the note about the address proposes. With names, that list also says which app a name belongs to.

Names of their own, the new way to sign in, and certificates can follow after the first app.

## For the owner to decide

1. **Both, as recommended?** The alternatives: only the renaming, which leaves the gaps in the table, or no app before names work, which delays the first app by much more.
2. **Is `acasa-photos.local` the form at home?** With a second server in the same home, the name has to begin with that server's name.
3. **Tailscale: Services or a node for each app** as the normal case? Decide after the memory is measured.
4. **May acasa keep a key for the user's DNS provider?** Without it, there is no certificate for all apps at once.

## How it can fail

- **An app deletes its cookie without saying `HttpOnly`.** The gateway then has to remove both forms, or people can't sign out of that app.
- **A name is taken** by another device in the home. The server notices, says so, and the port still works.
- **Somebody opens an app by the old address.** They have to sign in to that app again, and the renaming is all that protects them there.

## How do we know it works?

Nothing here was built. The cookies were tried in Firefox only, and nothing was tried with a real app, provider or certificate.

| Rule | Test |
| --- | --- |
| No app receives another one's session | Two apps with the same cookie name, in a real browser: at one IP address, at `.local` names, and below one domain with HTTPS |
| Apps don't notice the renaming | Sign in, stay signed in after a restart, and sign out, in each of the first ten apps |
| A code for signing in works once | Use it twice, too late, at another app, and in another browser |
| Signing out counts everywhere | Sign out of acasa with two apps open. Both ask again |
| Names are found | Windows, macOS, Linux, Android, iPhone and a TV |
| Providers follow the rule | `Publish` two apps with each provider and compare the hosts |
