# API contract

Status: Partial · Step 1 · Risk: Yellow · Code: internal/api, api/openapi.json, web/src/api

How the web, Android and iOS apps talk to `acasad`, and how one file keeps all of them correct.

Working today: Huma writes `api/openapi.json` from the Go types, and `make generate` builds the web client from it. It holds setup, signing in, sessions, accounts, phones, settings and preferences, apps and the store, disks, the state of backups and HTTPS, host networking, remote access, alerts and channels, activity, jobs, live events, metrics, doctor and diagnostics, MCP, and updates of acasa.

## Rules

- Go types with Huma are the source of truth. Run `make generate` after changing them, and commit `api/openapi.json` and the web client.
- Never edit generated files.
- Keep Huma at the edge: only route registration and API errors import it. Handlers must not import Huma types beyond that, and business logic never does.
- **The API only grows within a major version,** so an older phone app keeps working with a newer server. Removing or renaming anything needs a new version.
- **Never use `enum` in an answer for a set that may grow.** The Swift app refuses the whole answer when it meets a value it doesn't know. Use plain text, name the values in its description, and say what an app does with an unknown one.
- **`internal/api/wire.go` decides how answers are written:** times in UTC with three digits after the second, and `[]` for a list without a value. Handlers never format times themselves. A length of time is a number with its unit in the name, such as `timeout_seconds`.
- **The API sends codes and values, not sentences,** so each app shows errors in its own language. See [i18n.md](i18n.md).
- **Every route states its audience:** `everybody`, `first-password`, `signed-in` or `admins`. `internal/api/routes.go` is the only way to add one, also outside Huma, and a route without an audience stops the program at the start.
- **An answer that isn't a success is `{"code": "name_taken"}`,** sometimes with `retry_after_seconds`. `details` is for developers and never repeats a value, which may be a password. The status 401 always means `signed_out`.
- Errors shown to users say what happened, what it means for their data and what to do next.
- Uploads take the raw file as the request body, with metadata in headers. Phone systems cannot send form uploads in the background.
- Never log secrets, tokens or sign-in links.
- `api/openapi.json` is AGPL-3.0-or-later, like everything else.

## How it works

**One file, three clients.** The web, Android and iOS apps all call the same server. Huma reads the Go types and writes `openapi.json`, an exact description of every request and answer, in OpenAPI 3.1. The three clients are generated from that file. If a field changes, the apps stop compiling instead of failing on someone's phone.

| Client | Generator |
| --- | --- |
| Web | `@hey-api/openapi-ts` |
| Android | `openapi-generator` |
| iOS | `swift-openapi-generator` |

**Outside Huma:** the live events, `/mcp` and the apps behind the gateway. Later also `tus` file uploads, `Range` file downloads, thumbnails and the terminal. They are plain Go `net/http` handlers, because they are binary streams rather than JSON. They are still documented in the OpenAPI file where expressible.

**Live data** arrives through server-sent events, all on one connection: `GET /api/v1/events`. [activity.md](activity.md) explains it. WebSocket will only be for the terminal.

**Guides for app and plugin developers** will be `docs/<area>-api.md` files, one per API area. They are written with the feature, never in advance. None exists yet. They explain use, while `openapi.json` holds the exact shapes.

## When it fails

- **A client is out of date:** `make check` fails, because it generates the files again and compares.
- **A generator stops handling OpenAPI 3.1:** feed it the 3.0 version that Huma can also write. Today none needs it, and nobody has tested it.
- **Huma is abandoned:** handlers are ordinary Go functions and the OpenAPI file stays, so only the registration code changes.

## Why this way

OpenAPI is a standard format with generators for all three platforms. The alternative, writing each client by hand, lets them drift apart unnoticed. Huma was chosen because Silo runs a larger API on it and it ties us down little.

[Spike 5](../design/2026-12-24-three-clients-one-file.md) called a sample API with all three. They work with OpenAPI 3.1, although the Kotlin generator still calls its support beta. Huma's own description would have made installed iPhone apps refuse every new field, so `Description` opens the objects first.

## Tests

- `make check` compares the generated files.
- `internal/api/accounts_test.go` calls every route in the description as a stranger, a member and an admin, also routes that are added later.
- `internal/api/wire_test.go`: times, empty lists, open objects in the description, and unknown fields refused in requests.
- `.golangci.yml` stops other packages from importing Huma.
- `make check-contracts` (run by `make verify`) fails when an OpenAPI path, operation, response field or Protobuf message is removed or changed incompatibly without a new version (`internal/api/openapi/breaking.go` and `buf breaking`).

## Not yet

Versioning, other streams than the live events, and the Android and iOS clients.
