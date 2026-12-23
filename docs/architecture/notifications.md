# Notifications

Status: Planned · Step 5 · Risk: Yellow · Code: internal/notifications

Tells the user when something needs attention, also when the browser is closed.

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

None yet. They are written with the feature.

## Not yet

Everything.
