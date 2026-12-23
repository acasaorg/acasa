# Network identity

Status: Planned · Step 5 · Risk: Red · Code: internal/accounts, internal/gateway

"Continue as Maria": people who reach acasa through a [remote access](remote-access.md) provider sign in with the identity that the provider already knows. The design follows Silo's.

## Rules

- `acasad` strips the secret-token header from every request that doesn't come from a provider.
- Identity headers count only when the request arrives through that provider's own connection. For Tailscale, any request that already carries forwarding headers gets no identity.
- People are matched by the provider's permanent user ID, never by email address. If a future provider only gives an email, an admin must link that person by hand.
- A device without a known person, as with NetBird and WireGuard, is linked to a person by an admin, once. A name that can change is only shown, and never signs anybody in.
- An unknown person is refused, unless the admin turned on automatic accounts.
- New people are always members, never admins.

## How it works

1. A remote access provider proxies a request and passes an opaque reference to the caller with a secret token.
2. `acasad` asks the provider plugin (`IdentifyPeer`) who is behind it. The answer says whether that is a permanent user, a device, or only a name.
3. A known person sees "Continue as Maria".

The identity is a row in `identities`, like a password or a passkey. See [accounts.md](accounts.md).

## When it fails

- **The person is unknown:** access is refused, with automatic accounts off.
- **The provider gives no permanent ID:** an admin links the person by hand.
- **Someone forges the header:** it is stripped, because the request didn't come through the provider's connection.

## Why this way

The network already knows who owns the device, so a second password adds little. Email addresses were rejected for matching: they can change or be given to somebody else, while the provider's ID is permanent.

## Tests

Spike 3 verifies the permanent user ID from Tailscale's WhoIs. Step 5 is done when someone outside the home opens one shared app, is signed in automatically and can't reach anything else.

## Not yet

Everything.
