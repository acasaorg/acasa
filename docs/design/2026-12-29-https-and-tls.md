# HTTPS and TLS listeners in `acasad`

Status: agreed, only the explanation at the setup is built, see [https.md](../architecture/https.md) · 29 December 2026 · Yellow

## Problem

`internal/https` already evaluates browser HTTPS posture, validates public ACME and Tailscale domains, checks request transport security without trusting spoofed headers, and allocates loopback ports. However, `cmd/acasad` still binds only a single plain HTTP listener, CertMagic is not wired yet, paired mobile apps do not have their dedicated pinned-certificate TLS listener, and the setup screen does not explain the plain-HTTP posture.

See [https.md](../architecture/https.md) and [device-pairing.md](../architecture/device-pairing.md).

## Decision

1. **Keep plain HTTP working on day one.** `acasad` always listens on its configured HTTP address (default `:8080`, or systemd-inherited socket) on the home network. Never serve a self-signed certificate to browsers.
2. **Add CertMagic ACME TLS only when a custom public domain is configured.**
   - Store certificates in `/var/lib/acasa/core/certs` (`0700` dir, `0600` files), owned by `acasa`.
   - Validate the domain through `internal/https.ValidateDomain` before enabling ACME; refuse `.local`, IPs, and private/reserved TLDs.
   - Bind HTTP-01 challenge handling (or TLS-ALPN-01 when `:443` is bound via systemd socket activation / `CAP_NET_BIND_SERVICE` — never requiring root in `acasad`).
   - When the custom domain certificate is ready, redirect browser requests arriving for that domain on HTTP to `https://` while leaving IP/mDNS home requests on plain HTTP.
3. **Keep the mobile pairing TLS listener strictly separate.**
   - Paired Android/iOS apps connect to a dedicated TLS listener using acasa's pinned server key ([2026-12-24-device-pairing.md](2026-12-24-device-pairing.md)).
   - `internal/https.InspectRequest` treats connections on the mobile listener as `MobileListener: true` so browser passkeys and HSTS never mix with the self-signed pairing certificate.
4. **Expose HTTPS posture in the API and setup UI.**
   - `GET /api/v1/system/https` (and setup status) reports `posture` (`plain_http`, `tailscale`, `remote_provider`, `custom_domain`), `https_ready`, and `domain`.
   - On `plain_http`, the setup screen and sign-in/security settings explain plainly that passwords on plain HTTP can be read by others on the local network and that passkeys and PWA installation require HTTPS via Tailscale, another remote provider, or a custom domain.

## Rejected

- **Self-signed browser certificates on `:8443`.** Shows a scary browser warning on first visit and trains users to click through TLS errors.
- **Trusting `X-Forwarded-Proto` from arbitrary callers.** Already forbidden by `internal/https`; only verified remote-access providers or local TLS handshakes establish HTTPS.

## Tests

- Unit tests in `internal/https` and `cmd/acasad` verifying plain-HTTP startup without certificates, custom-domain validation, ACME redirect only for the configured domain, mobile-listener separation, and non-blocking fallback to plain HTTP if ACME fails.
- Browser E2E test confirming the setup screen shows the plain-HTTP warning when not over HTTPS.
