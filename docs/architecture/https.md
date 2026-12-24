# HTTPS

Status: Planned · Step 1 · Risk: Yellow · Code: internal/gateway

When acasa is encrypted, when it isn't, and what the user is told about it.

## Rules

- Plain HTTP works on the home network on day one.
- Never show a certificate warning. Explain the situation on the setup screen instead.
- The setup screen recommends adding real HTTPS, and says plainly that passwords on plain HTTP can be read by others on the same network.
- All tabs share one live-update connection.

## How it works

Passkeys, and installing the web app as a PWA on a phone, need valid HTTPS. `http://acasa.local` cannot provide it. Three things can add it: Tailscale, a future remote provider, or the user's own domain. CertMagic gets the certificates.

The server also creates a certificate of its own, together with [pairing](device-pairing.md). The companion app trusts it through the QR code. Browsers can't do that.

Browsers allow only a few connections to one plain HTTP address. That is why all tabs share one connection for live updates, or a seventh tab would freeze.

## When it fails

- **No valid HTTPS:** no passkeys and no PWA. The password works, and the interface explains what is missing.

## Why this way

A server at home has no public name, so it can't get a certificate that browsers trust without help. A self-made certificate in the browser was rejected, because it shows a frightening warning on the first visit.

## Tests

Spike 3 publishes an app over HTTPS through Tailscale.

## Not yet

Everything. `acasad` speaks plain HTTP.
