# Notifications

Status: Partial · Step 5 · Risk: Yellow · Code: internal/notifications

Tells the user when something needs attention, also when the browser is closed.

Working today: `internal/notifications` implements the `Channel` and `Inbox` interfaces, a bounded thread-safe in-memory inbox, a fan-out `Dispatcher` (with optional deduplication) that saves to the inbox before delivering to channels, and direct zero-relay `ntfy`, HMAC-signed `webhook`, and TLS-by-default `SMTP` channels with dial-time SSRF protections (blocking link-local metadata, loopback, RFC 1918/ULA unless explicitly opted in, CGNAT, `0.0.0.0/8`, broadcast, NAT64, and HTTP redirects) and secret-redacted transport errors.

## Rules

- **Zero relay.** We run no server that messages pass through.
- An alert says what happened, what it means for the user's data and what to do next.
- Texts come from `acasa-translations`. See [i18n.md](i18n.md).

## How it works

Alerts go out by email, ntfy and webhook, and to an alert inbox inside acasa.

- **UnifiedPush** comes with the Android app, in step 6.
- **Pushover** comes later.
- **A stateless push relay** is an option after 1.0, only if push on iOS becomes essential.

Channels are an internal Go interface. It becomes a public plugin contract after 1.0, once real channels prove its shape. See [plugins.md](plugins.md).

## When it fails

- **A channel doesn't work:** the alert is still in the inbox.
- **The server is off:** nothing can send an alert. A server can't report its own absence without a service outside.

## Why this way

No reason against a relay was recorded. One would see who gets which alert, and somebody would have to run it. The cost of not having one is that push on iOS has to wait.

## Tests

`internal/notifications` tests in-memory inbox retention, eviction, cloning, and channel isolation when a channel fails; direct `ntfy` and HMAC-signed `webhook` delivery with UTF-8 header encoding, redirect refusal, secret URL redaction, and SSRF range blocking (link-local metadata, loopback, private ranges, CGNAT, `0.0.0.0/8`, IPv4-mapped IPv6, NAT64); and SMTP TLS-by-default downgrade refusal, CRLF header sanitization, and bare-CR smuggling prevention.

## Not yet

SQLite inbox persistence, rendering alert texts from `acasa-translations` in Go, API/web alert inbox and channel settings screens, and UnifiedPush (step 6).
