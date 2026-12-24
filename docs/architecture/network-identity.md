# Network identity

Status: Planned · Step 5 · Risk: Red · Code: internal/accounts, internal/gateway

"Continue as Maria": people who reach acasa through a [remote access](remote-access.md) provider sign in with the identity that the provider already knows. The design follows Silo's.

For example, you share the server with a friend in Tailscale. They open the address, press "Continue as Maria", and need no password for acasa.

## Rules

- **It is off until an admin turns it on,** for each provider on its own. The setting for new people is separate, see below.
- **Such a person needs no password.** They can add a password or a passkey later, for example to sign in at home without the provider.
- **A session that began this way works only through that provider, and only for that person.** `acasad` asks again who is there, so whoever loses the share in Tailscale also loses acasa. The session can't be carried to another address.
- **An admin keeps their password.** They can link their identity too, but whatever needs proof still asks for the password. See [root-boundary.md](root-boundary.md).
- `acasad` strips the secret-token header from every request that doesn't come from a provider.
- Identity headers count only when the request arrives through that provider's own connection. For Tailscale, any request that already carries forwarding headers gets no identity.
- People are matched by the provider's permanent user ID, never by email address.
- A device without a known person, as with NetBird and WireGuard, is linked to a person by an admin, once. An email address or a name that can change is only shown, and never signs anybody in, not even after linking.
- New people are always members, never admins. They see nothing until an admin gives them an app or a folder, except the app that was shared with them.

## How it works

1. A remote access provider proxies a request and passes an opaque reference to the caller with a secret token.
2. `acasad` asks the provider plugin (`IdentifyPeer`) who is behind it. The answer says whether that is a permanent user, a device, or only a name.
3. A known person sees "Continue as Maria".

**A new person** depends on a setting that only an admin can change:

| Setting | What happens |
| --- | --- |
| Refuse (default) | An admin links people to accounts by hand |
| Ask me | The person sees that they have to wait. An admin gets a request with the name and address from the provider, and accepts or refuses it |
| Let them in | The account is created at the first visit. For households where everybody in the network may come in |

**What stays in step with the provider:** whether the person may still come in, and the name and picture, until the person changes them in acasa. acasa doesn't copy the provider's list of people, because Tailscale would need a key to the whole network for that. An account whose person no longer comes stays, with its files, until an admin deletes it.

**Tailscale** tells acasa who is calling also for people from outside who [accepted a share](https://tailscale.com/kb/1084/sharing) of the machine. It gives no identity for tagged devices and for visitors from the public internet (Funnel). They sign in with a password.

The identity is a row in `identities`, like a password or a passkey. See [accounts.md](accounts.md).

## When it fails

- **The person is unknown:** they are refused or have to wait, depending on the setting.
- **The provider gives only an email or a name:** the person signs in to acasa with their own password or passkey.
- **The admin turns the feature off:** these sessions end at once. Whoever has no password can't sign in until an admin sets one.
- **The provider is down:** whoever has no password waits, or an admin sets one.
- **Someone forges the header:** it is stripped, because the request didn't come through the provider's connection.

## Why this way

The network already knows who owns the device, so a second password adds little. Email addresses were rejected for matching: they can change or be given to somebody else, while the provider's ID is permanent.

## Tests

Spike 3 verifies the permanent user ID from Tailscale's WhoIs, also for a person from another network who accepted a share, and that it stays the same after the share is removed and given again. Step 5 is done when someone outside the home opens one shared app, is signed in automatically and can't reach anything else.

## Not yet

Everything.
