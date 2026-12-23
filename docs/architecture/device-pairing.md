# Device pairing

Status: Planned · Step 6 · Risk: Red · Code: internal/accounts

Connects a phone to the server by scanning a QR code, for people who use the companion app.

## Rules

- The QR code is short-lived.
- It carries the fingerprint of the server's own certificate. The app trusts exactly that certificate, and no other one that a server made itself.
- Each phone is a named entry in `devices`, and can be revoked on its own, at once.

## How it works

1. The web interface displays a short-lived QR code (`POST /api/v1/auth/device/start` and `/poll`).
2. Scanning it pairs the phone as a named entry in `devices`.
3. It configures both the server's home network address (mDNS or local IP) and its remote address automatically.

Because the app knows the certificate, phone traffic on the home network is encrypted from the first minute, without a domain or a warning. The installer creates that certificate. See [https.md](https.md).

This and the `devices` table arrive in step 6, with the first app that uses them.

## When it fails

- **A phone is lost:** revoke it in the web interface. Only that phone loses access.
- **The code expired:** show a new one.

## Why this way

A phone can't check a certificate that the server made itself, unless it learns the fingerprint another way. The QR code on a trusted screen is that way. The alternatives are a domain, which not everybody has, or a certificate warning, which teaches people to ignore warnings.

## Tests

None yet. They are written with the feature.

## Not yet

Everything.
