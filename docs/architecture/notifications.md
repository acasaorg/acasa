# Notifications

Status: Partial · Step 5 · Risk: Yellow · Code: internal/notifications, internal/api, web/src/features/notifications

Tells the user when something needs attention, also when the browser is closed.

Working today: the alert inbox, delivery tracking, live `alert` server-sent events, three built-in channels (email, ntfy, webhook) with admin channel management, per-channel language (`en`/`ro`, stored in channel config with English default), shared localized alert texts from `acasa-translations` (via `internal/texts`) with header/HTML/link sanitization, test sends, web screens for the inbox (`/alerts`), header unread badge, and admin channel management (`/alerts/channels`), and background `acasa doctor` health alerts (`internal/notifications/monitor.go`).

## Rules

- **Zero relay.** We run no server that messages pass through.
- An alert says what happened, what it means for the user's data and what to do next.
- Texts come from `acasa-translations`. See [i18n.md](i18n.md).

## How it works

Alerts go out by email, ntfy and webhook, and to an alert inbox inside acasa (`alerts`, `notification_channels` and `alert_deliveries` in `acasa.db`, retention one year).

- `Notify` writes the alert to `acasa.db` first, publishes an `alert` event on `internal/live`, and dispatches to enabled channels whose minimum severity matches. A failing channel never removes or blocks the alert in the inbox.
- Channel secrets (SMTP password, ntfy bearer token, webhook HMAC signing secret) are stored in a dedicated column, never returned by the API (only `has_secret`), and never logged. Updates preserve the existing secret unless a new value is sent or `clear_secret` is set, and refuse repointing a channel or dropping SMTP TLS while keeping the old secret.
- URLs for `ntfy` and `webhook` must use `http` or `https` without embedded credentials, redirects are not followed, and header values are stripped of control characters. Webhooks sign payloads with `X-Acasa-Signature-256` when a secret is set.
- SMTP supports `starttls` (default, or `tls` on port 465), `tls`, and explicit `none` (minimum TLS 1.2 when encrypted).
- Email and ntfy channels render localized titles and bodies from the shared `acasa-translations` catalog via `internal/texts` using each channel's configured `language` (defaulting to `en`, preserving existing channels without a language). Untrusted parameter values are stripped of control/bidi characters, HTML angle brackets and link schemes before formatting; email subjects use RFC 2047 encoding. Webhooks continue sending structured `code` and `params` JSON without translated sentences.
- Background `acasa doctor` alerts (`internal/notifications/monitor.go`, started by `cmd/acasad`) reuse the existing non-root checks (`storage`, `btrfs`, `hostd`, `database`, `system`) via `doctor.RunChecks` every 5 minutes after a 30-second startup delay. Alerts fire once when a problem begins (with 2-check confirmation for threshold/transient faults, hysteresis margins for disk space and memory, and a 30-minute re-entry cooldown bypassed on severity escalation), send an `info` recovery alert when the problem ends, and reconstruct active state on restart from the existing `alerts` table. See [design/2026-12-26-alerts-from-doctor.md](../design/2026-12-26-alerts-from-doctor.md).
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

- `internal/notifications`: inbox persistence when delivery fails, severity filtering, account isolation, read/unread/delete/prune, channel secret lifecycle, test sends without inbox noise, webhook HMAC signing and redirect rejection, ntfy headers and CRLF stripping, SMTP plain and required STARTTLS, config validation, localized English/Romanian alert formatting (including Romanian 1/2/20 plurals, unknown codes, missing values, header/HTML/link sanitization), legacy channels without a configured language, and background doctor monitoring (disk/memory flapping hysteresis, cooldown, escalation, restart during a problem, recovery `info` alerts, and ignored/permission-denied checks).
- `internal/api/notifications_test.go`: admin vs member authorization, secret redaction, secret preservation/clearing, test send 200/502 responses, and SSE `alert` event visibility.
- `web/src/features/notifications/messages.test.ts` and `web/e2e/notifications.spec.ts`: live alerts in two open tabs, member isolation, secret redaction in DOM and API responses, destination-change secret guidance, test send success and failure reasons, keyboard-only navigation, narrow phone width, and WCAG AA accessibility.

## Not yet

- UnifiedPush, Pushover, and wiring further features (backups, storage SMART, updates) to raise alerts automatically.
