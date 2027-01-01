# Device pairing and server certificate

Status: the server's side is built, except the listener for phones, see [device-pairing.md](../architecture/device-pairing.md) · 24 December 2026 · Step 6 · Risk: Red

## Problem

Companion phone apps need encrypted communication with a home server on the local network from the first minute without requiring a public domain name or triggering scary browser certificate warnings.

## Rules (from [device-pairing.md](../architecture/device-pairing.md) and [https.md](../architecture/https.md))

- The server generates its own persistent ECDSA P-256 TLS certificate and exports its SHA-256 fingerprint in the pairing QR code; the companion app pins exactly that fingerprint.
- Every pairing QR code is short-lived (2 minutes) and single-use.
- Pairing creates one named entry in `devices` with its own hashed bearer token, so any lost phone can be revoked individually and immediately without affecting other phones or browser sessions.
- The QR code carries both the server's home network address and optional remote address so the app switches seamlessly.

## Core package design (`internal/pairing`)

- `LoadOrCreateServerCert`: creates or reloads an ECDSA P-256 certificate (`server.crt`, `server.key` mode `0600`) with atomic temp-file + `fsync` writes and non-symlink checks, returning the `tls.Certificate` and lowercase hex SHA-256 DER fingerprint.
- `Manager`: coordinates short-lived single-use pairing sessions (`StartPairing`, `PollPairing`, `ClaimPairing`), issues per-device 256-bit tokens stored only as SHA-256 hashes, authenticates devices in constant time, and supports individual device revocation (`RevokeDevice`).
- Never logs raw pairing codes or device tokens.
