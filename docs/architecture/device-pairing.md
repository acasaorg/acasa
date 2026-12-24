# Device pairing

Status: Partial · Step 6 · Risk: Red · Code: internal/accounts, internal/pairing

Connects a phone to the server by scanning a QR code, for people who use the companion app.

Working today: `internal/pairing` generates and persists the pinned ECDSA P-256 server TLS certificate (`server.crt`/`server.key` via `os.Root` + `O_NOFOLLOW`, 820-day validity, SHA-256 DER fingerprint), creates short-lived (2-minute) single-use HTTPS-only QR pairing sessions carrying local and remote URLs with per-account quotas, issues 256-bit per-device SHA-256-hashed bearer tokens (in-memory storage until SQLite migration lands), and supports immediate individual device revocation. See the [design note](../design/2026-12-24-device-pairing.md).

## Rules

- The QR code is short-lived.
- It carries the fingerprint of the server's own certificate. The app trusts exactly that certificate.
- Each phone is a named entry in `devices`, and can be revoked on its own, at once.

## How it works

1. The web interface displays a short-lived QR code (`POST /api/v1/auth/device/start` and `/poll`).
2. Scanning it pairs the phone as a named entry in `devices`.
3. It configures both the server's home network address (mDNS or local IP) and its remote address automatically.

Because the app knows the certificate, phone traffic on the home network is encrypted from the first minute, without a domain or a warning. The server creates that certificate. See [https.md](https.md).

This and the `devices` table arrive in step 6, with the first app that uses them.

## When it fails

- **A phone is lost:** revoke it in the web interface. Only that phone loses access.
- **The code expired:** show a new one.
- **The server certificate expired or was rotated:** `LoadOrCreateServerCert` refuses expired or partial cert/key files; rotating the certificate invalidates existing pins and requires re-pairing phones.

## Why this way

A phone can't check a certificate that the server made itself, unless it learns the fingerprint another way. The QR code on a trusted screen is that way. The alternatives are a domain, which not everybody has, or a certificate warning, which teaches people to ignore warnings.

## Tests

`internal/pairing` tests persistent ECDSA P-256 certificate generation and fingerprinting, short-lived QR pairing sessions, single-use claim enforcement, expiry refusal, cross-account isolation, and immediate individual device revocation.

## Not yet

SQLite `devices` table migration (paired devices are currently held in memory), HTTP endpoints (`/start`, `/poll`, `/claim`, list, and revoke) with rate limiting in `internal/api`, TLS listener wiring in `cmd/acasad`, device token rotation/expiry policy, and the web QR pairing / device management screens.
