# Device pairing

Status: Partial · Step 6 · Risk: Red · Code: internal/accounts, internal/pairing

Connects a phone to the server by scanning a QR code, for people who use the companion app.

Working today: `internal/pairing` generates and persists the pinned ECDSA P-256 server TLS certificate (`server.crt`/`server.key` via `os.Root` + `O_NOFOLLOW`, 820-day validity, SHA-256 certificate and SPKI public-key fingerprints), stores short-lived (2-minute) single-use QR pairing sessions and named paired devices in SQLite (`devices` and `pairing_sessions` tables in `acasa.db`, migration `0009_devices.sql`), verifies the caller's password inside `StartPairingCtx`, enforces transactional single-use claiming with per-IP rate limiting, issues 256-bit SHA-256-hashed per-device bearer tokens, supports immediate individual device revocation, revokes paired devices and pending sessions automatically on password change, admin reset, account deletion, and backup restore, and exposes `POST /api/v1/auth/device/start`, `GET /api/v1/auth/device/poll/{id}`, `POST /api/v1/auth/device/claim`, `GET /api/v1/devices`, and `DELETE /api/v1/devices/{id}` wired in `acasad`. See the [design note](../design/2026-12-24-device-pairing.md).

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

- `internal/pairing`: persistent ECDSA P-256 certificate generation with certificate + SPKI fingerprints, short-lived QR pairing sessions, SQLite persistence across restarts, concurrent single-use claim enforcement, expiry refusal, per-IP claim rate limiting, cross-account isolation, immediate individual device revocation, and automatic revocation on account deletion and password change.
- `internal/api/pairing_test.go`: HTTP endpoints (`/start`, `/poll/{id}`, `/claim`, `GET /api/v1/devices`, `DELETE /api/v1/devices/{id}`), password proof verification, HTTPS-only URL enforcement, cross-account isolation, secret redaction, and `429 too_many_attempts` with `Retry-After`.

## Not yet

Dedicated pinned-certificate TLS listener wiring in `cmd/acasad`, companion app bearer-token request routing for mobile clients, device token rotation/expiry policy, and the web QR pairing / device management screens.
