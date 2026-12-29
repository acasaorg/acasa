# Notifications

Status: Partial · Step 5 · Risk: Yellow · Code: internal/notifications, internal/api, web/src/features/notifications

Tells the user when something needs attention, also when the browser is closed.

Working today: the alert inbox, delivery tracking, live `alert` server-sent events, three built-in channels (email, ntfy, webhook) with admin channel management, per-channel language (`en`/`ro`, stored in channel config with English default), shared localized alert texts from `acasa-translations` (via `internal/texts`) with header/HTML/link sanitization, test sends, web screens for the inbox (`/alerts`), header unread badge, and admin channel management (`/alerts/channels`), and background `acasa doctor` health alerts (`internal/notifications/monitor.go`).

## Rules

- **Zero relay.** We run no server that messages pass through.
- An alert says what happened, what it means for the user's data and what to do next.
- Texts come from `acasa-translations`. See [i18n.md](i18n.md).

## How it works

Alerts go out by email, ntfy and webhook, and to an alert inbox inside acasa (`alerts`, `notification_channels`, `alert_deliveries` and `waiting_deliveries` in `acasa.db`). An alert is deleted after a year, but never one of the newest 500, because the clock may be wrong.

- `Notify` writes the alert to `acasa.db`, together with one waiting message for each enabled channel whose minimum severity matches. It then publishes an `alert` event on `internal/live` and sends. A failing channel never removes or blocks the alert in the inbox, and never holds up another channel.
- **Personal alerts stay private.** Alerts addressed to a specific account (`account_id` set) are visible only to that account in the inbox and over `internal/live` — admins do not see, mark, or delete another member's personal alerts, and server-wide notification channels never send them. Admins see server alerts together with their own personal alerts.
- **Recovery alerts reach channels that reported the problem.** When a `warning` or `critical` problem ends, `NotifyRecovery` records an `info` alert in the inbox and also sends it to enabled channels whose minimum severity matched the problem that ended (for example, a `warning` channel receives recovery notices for warnings and criticals, and a `critical` channel receives recovery notices for criticals, while plain `info` alerts stay filtered out).
- **A message that fails is tried again** after 1, 5 and 15 minutes, 1, 3, 6 and 12 hours, and twice after a day: ten tries in about three days. Tries are counted, not days, so a wrong clock can't end them. A stop of `acasad` counts as no try, and it goes on after the next start. Each try uses the channel as it is then. When a channel works again or is changed, everything that waits for it goes out at once. Deleting the alert, or switching off the channel, ends it.
- **When `acasa.db` can't be written, alerts go out all the same,** because they may be about that very disk. Up to 100 alerts and the results wait in memory, and are written once that works. Until then the inbox doesn't show them. A stop before that loses them from the inbox.
- **Twice is possible, never is worse.** A message arrives twice when the receiver got it but its answer was lost, or when `acasad` stops before it could write down the result. So each email has the same `Message-ID` at every try, ntfy the same sequence ID, and a webhook the same `id` in its body.
- Channel secrets (SMTP password, ntfy bearer token, webhook HMAC signing secret) are stored in a dedicated column, never returned by the API (only `has_secret`), and never logged. **The address of a webhook is a secret too,** because for many services whoever knows it can write there: the API returns only its `host`, and an empty `url` in an update keeps the stored one. All of them are plain text in `acasa.db`, which only `acasad` and root can read (mode 0600). So a copy of that file contains them. Updates preserve the existing secret unless a new value is sent or `clear_secret` is set, and refuse repointing a channel or dropping SMTP TLS while keeping the old secret.
- URLs for `ntfy` and `webhook` must use `http` or `https` without embedded credentials, redirects are not followed, link-local addresses such as 169.254.169.254 are refused after the name was looked up, and header values are stripped of control characters. Webhooks sign payloads with `X-Acasa-Signature-256` when a secret is set.
- SMTP supports `starttls` (default, or `tls` on port 465), `tls`, and explicit `none` (minimum TLS 1.2 when encrypted). The certificate of the mail server is checked. It can answer with 64 KB at most.
- Email and ntfy channels render localized titles and bodies from the shared `acasa-translations` catalog via `internal/texts` using each channel's configured `language` (defaulting to `en`; the form starts with the language of the interface). Untrusted parameter values are stripped of control/bidi characters, HTML angle brackets and link schemes before formatting; email subjects use RFC 2047 encoding. Webhooks continue sending structured `code` and `params` JSON without translated sentences.
- **Alerts from `acasa doctor`** (`internal/notifications/monitor.go`): `acasad` runs the checks that need no root (`storage`, `btrfs`, `hostd`, `database`, `system`) every 5 minutes, first 30 seconds after its start. It says when a problem begins, gets worse and ends, not that it goes on. What it last said is in the table `monitor_states`, so neither a restart nor deleting alerts changes what comes next. The limits and why they are so are in the [design note](../design/2026-12-26-alerts-from-doctor.md).
- **UnifiedPush** comes with the Android app, in step 6.
- **Pushover** comes later.
- **A stateless push relay** is an option after 1.0, only if push on iOS becomes essential.

Channels are an internal Go interface. It becomes a public plugin contract after 1.0, once real channels prove its shape. See [plugins.md](plugins.md).

**The home page** says that an important alert is waiting while there is a critical one that nobody has read.

## When it fails

- **A channel doesn't work:** the alert is still in the inbox, and the message is tried again. The page of channels shows the last error.
- **The disk is full or read-only:** alerts still leave the server. `acasad` can't start with such a disk, so they end with its next stop.
- **A disk hangs instead of failing:** the checks wait for it, and no alert goes out. Writing to the database may hang in the same way.
- **The server is off:** nothing can send an alert. A server can't report its own absence without a service outside.

## Why this way

No reason against a relay was recorded. One would see who gets which alert, and somebody would have to run it. The cost of not having one is that push on iOS has to wait.

## Tests

- `internal/notifications`: inbox persistence when delivery fails, severity filtering, account isolation, read/unread/delete/prune, channel secret lifecycle, test sends without inbox noise, webhook HMAC signing and redirect rejection, ntfy headers and CRLF stripping, SMTP plain and required STARTTLS, config validation, localized English/Romanian alert formatting (including Romanian 1/2/20 plurals, unknown codes, missing values, header/HTML/link sanitization), legacy channels without a configured language, and background doctor monitoring (disk/memory flapping hysteresis, cooldown, escalation, restart during a problem, recovery `info` alerts, and ignored/permission-denied checks).
- `internal/api/notifications_test.go`: admin vs member authorization, secret redaction, secret preservation/clearing, test send 200/502 responses, and SSE `alert` event visibility.
- `web/src/features/notifications/messages.test.ts` and `web/e2e/notifications.spec.ts`: live alerts in two open tabs, member isolation, secret redaction in DOM and API responses, destination-change secret guidance, test send success and failure reasons, keyboard-only navigation, narrow phone width, and WCAG AA accessibility.

- `internal/notifications/delivery_test.go`: tries that follow, their end, a restart, a read-only and a full disk. `monitor_rules_test.go`: what the monitor remembers, the clock, a second fault, one that comes and goes. `channel_rules_test.go`: the certificate of a mail server, limits, and when a secret has to be entered again. `cmd/acasad/main_test.go`: all of it runs in the real program.

## Not yet

- UnifiedPush, Pushover, and wiring further features (backups, storage SMART, updates) to raise alerts automatically.
