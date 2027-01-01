# HTTPS

Status: Partial · Step 1 · Risk: Yellow · Code: internal/https, internal/gateway

When acasa is encrypted, when it isn't, and what the user is told about it.

Working today: `internal/https` evaluates the server's browser HTTPS posture (`plain_http`, `tailscale`, `remote_provider`, `custom_domain`, never permitting self-signed browser certificates), validates public ACME/Tailscale domains, inspects request transport security without trusting spoofed `X-Forwarded-Proto` headers, checks passkey RP-ID host matching, and provides a durable `127.0.0.1` loopback port allocator for gateway apps. `GET /api/v1/system/https` exposes the server's HTTPS posture and the current request's transport security (unauthenticated, for setup and sign-in screens).

## Rules

- Plain HTTP works on the home network on day one.
- Never show a certificate warning. Explain the situation on the setup screen instead.
- The setup recommends adding real HTTPS, and says plainly that passwords on plain HTTP can be read by others on the same network.
- All tabs share one live-update connection.

## How it works

Passkeys, and installing the web app as a PWA on a phone, need valid HTTPS. `http://acasa.local` cannot provide it. Three things will add it: Tailscale, another remote access provider, or the user's own domain. CertMagic will get the certificates.

The server also creates a certificate of its own, together with [pairing](device-pairing.md). The companion app trusts it through the QR code. Browsers can't do that.

Browsers allow only a few connections to one plain HTTP address. That is why all tabs share one connection for live updates, or a seventh tab would freeze.

## When it fails

- **No valid HTTPS:** no passkeys and no PWA. The password works, and the interface explains what is missing.

## Why this way

A server at home has no public name, so it can't get a certificate that browsers trust without help. A self-made certificate in the browser was rejected, because it shows a frightening warning on the first visit.

## Tests

- `internal/https/https_test.go` verifies day-one plain-HTTP posture and certificate-readiness gating, `SelfSignedBrowserAllowed == false`, strict public & Tailscale 4-label domain validation (rejecting hex IPv4, `.local`, `.onion`, `.alt`, R-LDH, and Unicode folding), anti-spoofing `InspectRequest` with SNI and mobile-listener separation, WebAuthn RP-ID host matching, and `PortAllocator` persistence with strict JSON, symlink, permission, and `-race` concurrency tests.
- `internal/api/https_test.go` verifies `GET /api/v1/system/https` day-one plain HTTP reporting, spoofed `X-Forwarded-Proto` rejection, browser-trusted TLS detection, and pinned mobile TLS listener separation.
- Spike 3 publishes an app over HTTPS through Tailscale.

## Not yet

CertMagic, and a listener for HTTPS. **`acasad` speaks only plain HTTP today,** so `GET /api/v1/system/https` always answers `plain_http`. The setup and the sign-in page say so, and name the three ways above although none can be turned on yet.
