# Reused code

Status: Partial · Steps 0 to 5 · Risk: Yellow · Code: THIRD_PARTY_NOTICES.md

What we learn from Silo and ReCasaOS, and under which conditions their code may enter acasa. So far, only a list of common passwords was copied, from SecLists.

## Rules

- Read first, then write our own version. Copy only when the code fits without its surroundings.
- Copied code keeps its copyright header and gets a line in `THIRD_PARTY_NOTICES.md`. Changed Apache files say they were changed.
- Don't use the names or logos of Silo, CasaOS or IceWhale.
- Keep `acasa-android` and `acasa-apple` strictly Apache-2.0. They use only the OpenAPI file and the design tokens, and never copy AGPL code, so AGPL never conflicts with mobile app stores.
- `api/openapi.json` and `design/tokens.json` carry their own Apache-2.0 notice, because the apps are built from them. `sdk/` has its own Apache-2.0 `LICENSE`. AGPL code must never enter any of the three.

## How it works

| Source | Licence | Use it for |
| --- | --- | --- |
| `silo-plugin-sdk` | Apache-2.0 | Manifest format, capability versioning, `network-access-provider.md`, `auth-provider.md`, `notification-channel.md` |
| `silo-server/docs/architecture` | AGPL-3.0 | `external-sign-in.md` (network identity), `api-contract.md`, `plugin-trust.md`, `backups.md` |
| `silo-server/internal` | AGPL-3.0 | Request identity in `netaccess`, plugin settings forms in `plugins/config_schema.go`, QR device pairing flow |
| `silo-server/web` | AGPL-3.0 | Component patterns, bundle size check, translation setup |
| `silo-troubleshooting-skill` | MIT | Structure for `skills/acasa-troubleshooting` |
| `silo-server/web/docs/design-system.md` | AGPL-3.0 | How to write a design guide that starts from one idea. Not their look |
| `CasaOS-LocalStorage` | Apache-2.0 | Disk edge cases |
| `CasaOS-Install` | Apache-2.0 | Distribution quirks in `install.sh`, `docs/gpu.md` |
| `SecLists` | MIT | Common passwords that acasa refuses |
| `ReCasaOS-MCP` | Apache-2.0 | Which tools are useful to an assistant |

## When it fails

Code of the wrong licence in the wrong place is removed and written again, not explained away.

## Why this way

Both projects solved many of the same problems, so ignoring them would waste years of experience. Copying whole parts was rejected, because they carry assumptions that don't hold here.

## Tests

`make check-licenses` (`tools/check-licenses`) checks Go, `sdk/` Apache-2.0, and web dependency licenses on every run. Copied code is checked in review.

## Not yet

No code has been copied.
