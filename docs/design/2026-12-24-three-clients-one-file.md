# Three clients from one file

Status: done · 24 December 2026 · [Spike 5](https://github.com/acasaorg/acasa/issues/9)

## Problem

Can the web, Android and iOS clients come from the same `openapi.json`? And does an installed app keep working when the server is newer?

## What was tried

A sample API in Huma 2.41.0 with an optional field, an unset list, a very large number, dates, and errors with codes. The same nine calls were made with each client, against the running server. Kotlin and Swift ran on throwaway GitHub machines with Linux. The code is on the branch `spike/clients`, which is never merged.

| Client | Generator | OpenAPI | Compiles without edits |
| --- | --- | --- | --- |
| TypeScript | `@hey-api/openapi-ts` 0.99.0 | 3.1 | Yes |
| Kotlin | `openapi-generator` 7.28.0, `kotlinx_serialization`, `java.time` | 3.1, with a warning that this is beta | Yes |
| Swift | `swift-openapi-generator` 1.14.4, `idiomatic` names | 3.1 | Yes |

## Results

Missing fields, errors with codes and values, and the large number arrive correctly in Kotlin and Swift. TypeScript rounds whole numbers above 9 quadrillion, which no file size reaches.

**With the file as Huma writes it, an installed iPhone app breaks as soon as the server learns something new:**

| The server answers with | TypeScript | Kotlin | Swift |
| --- | --- | --- | --- |
| A field that the app doesn't know | Works | Works | **The whole answer is refused** |
| A new value in an `enum` | Works | Works, as "unknown", with `enumUnknownDefaultCase` | **The whole answer is refused** |
| Times with and without fractions of a second | Works | Works | **One of the two is refused**, whichever setting is used |
| `null` for a list without a value | `null` | `null` | `nil`. Every app has to handle two kinds of empty |

This would have broken the rule that an older app keeps working with a newer server, and nobody would have noticed until the first new field.

## Decision

- **Our file describes open objects.** `internal/api` removes `additionalProperties: false` from the description. The server still refuses unknown fields in requests.
- **Every time is written in one form,** UTC with three digits after the second: `2026-12-24T01:02:03.000Z`. The Swift app uses `.iso8601WithFractionalSeconds`.
- **A list is never `null`.** An unset list is written as `[]`.
- **`enum` only for a set that can never grow,** in answers. Otherwise the field is plain text, its description names the values, and says what an app does with an unknown one.
- All three generators get OpenAPI 3.1. The 3.0 version isn't needed, and wasn't tested: that job stopped before it got to the generator's result.

A review of the code found one more trap, now fixed and tested: an old file name that isn't valid UTF-8 would have made the answer for its whole folder unreadable.

The first three are one place in the code, `internal/api/wire.go`, with tests. No handler has to think of them. With them, and with plain text instead of the `enum`, the same nine calls all work in Kotlin and Swift.

## Still open

- The planned `Contracts` check should refuse a new value in an existing `enum`.
- The Kotlin generator names the field `size` `propertySize`, because `size` means something in Kotlin. It is only a name in the app's code.
