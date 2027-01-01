# Network identity

Status: Partial · Step 5 · Risk: Red · Code: internal/accounts, internal/gateway

"Continue as Maria": people who reach acasa through a [remote access](remote-access.md) provider sign in with the identity that the provider already knows. The design follows Silo's.

For example, you share acasa, or one app in it, with a friend in Tailscale. They open its address, press "Continue as Maria", and need no password for acasa.

## Rules

- **It is off until an admin turns it on,** for each provider on its own. The setting for new people is separate, see below.
- **Such a person needs no password.** Only an admin can allow them to add one, or a passkey, for example to sign in at home without the provider.
- **A session that began this way works only through that provider, and only for that person.** `acasad` asks again who is there at least every minute, and live connections end with the session. So whoever loses the share in Tailscale loses acasa too, unless an admin has allowed another way in, such as a password or a phone app with its own token. The interface says so before the admin allows it.
- **Linking an identity to an account that has a password needs that password.** Otherwise somebody with a stolen session could link themselves and stay. An admin can link a new person or a device to an account without a password. If the account has one, its owner confirms the link with it. An admin account is linked only by that admin. Everybody sees the identities of their account and can remove them, but not the last way in.
- **Whoever an admin refuses or removes stays out.** `acasad` remembers their ID until an admin allows them again, also when new people are let in, and also when the ID is still linked to an account. At most 20 requests wait at a time.
- **An admin decides about what they saw.** If the login name or anything else in a request changed in the meantime, the answer is refused and the list is shown again. The list also says whose account an ID belonged to.
- **A name from outside is only a suggestion.** It never matches an existing account, and a later change at the provider never changes the name for signing in. If the name is taken, acasa adds a number.
- **Whoever holds the unlocked device is that person** for acasa. An admin who links their identity is told so.
- **An admin keeps their password.** Whatever needs proof still asks for it. See [root-boundary.md](root-boundary.md).
- `acasad` strips the secret-token header from every request that doesn't come from a provider.
- Identity headers count only when the request arrives through that provider's own connection. For Tailscale, any request that already carries forwarding headers gets no identity. The same holds for a caller behind a device that forwards the traffic of others (subnet router).
- People are matched by the provider's permanent user ID, never by email address. An ID that contains `@`, or is the same as the person's email address or name, isn't permanent and signs nobody in.
- **An identity is valid only in the network it came from,** its realm. After a change to another network, or a rebuilt one, nobody is signed in until an admin confirms that it is the same. Otherwise user 1 of a new Headscale server would be user 1 of the old one. Only Tailscale's own IDs are valid everywhere.
- When the provider sends a value that must match, such as the login name in Headscale, and it has changed or is missing, nobody is signed in until an admin decides. Such a request reaches the admin with every setting for new people.
- A device without a known person, as with WireGuard, or NetBird without an API token, is linked to a person by an admin, once. An email address or a name that can change is only shown, and never signs anybody in, not even after linking.
- **An app that is published for the internet never signs anybody in this way.** An empty ID, a tagged device, or anything that the provider can't check is no identity either.
- **A device is never a person with the same ID.** The kind is part of what is stored.
- A person or device has at most 20 sessions. The one that was used least recently ends first, because signing in costs nothing here.
- **A first password doesn't link anybody,** because the admin who chose it knows it too. Setting one ends all sessions, but whoever comes through a provider signs in again without it.
- New people are always members, never admins. They see nothing until an admin gives them an app or a folder. That somebody can reach the address of a shared app doesn't open it either.

## How it works

1. A remote access provider proxies a request and passes an opaque reference to the caller with a secret token.
2. `acasad` asks the provider plugin (`IdentifyPeer`) who is behind it. The answer says whether that is a permanent user, a device, or only a name.
3. A known person sees "Continue as Maria".

**A new person** depends on a setting that only an admin can change:

| Setting | What happens |
| --- | --- |
| Refuse (default) | An admin adds people by hand from the provider's own list, and sees the address from the provider, not only the name |
| Ask me | The person sees that they have to wait. An admin gets a request with the name and address from the provider, and accepts or refuses it |
| Let them in | The account is created at the first visit. For households where everybody in the network may come in |

**What stays in step with the provider:** whether the person may still come in. acasa doesn't copy the provider's list of people, because Tailscale would need a key to the whole network for that. An account whose person no longer comes stays, with its files, until an admin deletes it.

**Tailscale** tells acasa who is calling also for people from outside who [accepted a share](https://tailscale.com/kb/1084/sharing) of the machine. It gives no identity for tagged devices and for visitors from the public internet (Funnel). They sign in with a password. One link for sharing can be made for up to 1,000 people, which is why new people are refused unless an admin decides otherwise.

**The other providers:**

| Provider | Without a password? |
| --- | --- |
| Headscale | Yes, like Tailscale. Devices under one shared Headscale user are one person for acasa |
| NetBird | Yes, if the admin gives acasa an API token that may only read, and the ID of the person is one that never changes. Otherwise after the device is linked by hand |
| Pangolin | Yes, through a private resource, if Pangolin recognizes the person by something that never changes, not by an email address. **Never through a public one:** there, a visitor with a shared link has the identity of whoever the link belongs to |
| WireGuard | Yes, once an added device is linked to the person by the rules above. It proves the device, never the person |

Why, and the dangers of each, is in the [design note](../design/2026-12-24-more-remote-access-providers.md).

The identity is a row in `identities`, like a password or a passkey. See [accounts.md](accounts.md). `internal/accounts/network.go` holds the rules. Only the gateway may tell it who is calling.

**After `sudo acasa admin reset`,** the links of the old admin are gone too. Otherwise they could come back through the provider. As a second barrier, an admin account without a password can't be opened this way at all. If new people are let in, the old admin comes back as a new, empty member.

**When a network gets a new realm,** the admin says whether it is the same network. If somebody was already linked in both, nothing changes until one of the two links is removed. If the admin deletes the second account for that, its person is refused and has to be allowed again.

## When it fails

- **The person is unknown:** they are refused or have to wait, depending on the setting.
- **The provider gives only an email or a name:** the person signs in to acasa with their own password or passkey.
- **The admin turns the feature off:** these sessions end at once. Whoever has no password can't sign in until an admin sets one.
- **The provider is down:** whoever has no password waits, or an admin sets one.
- **Someone forges the header:** it is stripped, because the request didn't come through the provider's connection.

## Why this way

The network already knows who owns the device, so a second password adds little. Email addresses were rejected for matching: they can change or be given to somebody else, while the provider's ID is permanent.

## Tests

`internal/accounts/network_test.go` tries to get into an account of somebody else: with their name, after a rebuilt network, with an ID that was given again, with a stolen session, and after being removed or refused. It also covers an admin who decides about an old list, and a reset during a password change.

Spike 3 verifies that a caller behind a subnet router gets no identity. It also verifies the permanent user ID from Tailscale's WhoIs, also for a person from another network who accepted a share, and that it stays the same after the share is removed and given again. Step 5 is done when someone outside the home opens one shared app, signs in without a password and can't reach anything else.

## Not yet

The rules for accounts work and are tested in `internal/accounts/network_test.go`, but nothing uses them yet. Everything on this page about what people see is planned. Missing are the list of people from each provider, the gateway, the providers, the API, the screens, and the end of live connections together with the session.
