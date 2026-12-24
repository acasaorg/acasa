# Releases

Status: Partial · Step 1 · Risk: Red · Code: internal/release

How a version of acasa gets from `main` to a server, and why a server can trust it.

Working today: `internal/release` implements the offline-root-key to short-lived release-key Ed25519 delegation chain, fail-closed offline-signed key revocation and bad-version withdrawal lists, strict ASCII-key duplicate-free JSON verification, monotonic sequence and SemVer anti-downgrade checks, mandatory channel scoping, `edge`/`beta`/`stable` 7-day promotion policy (with security-fix bypass), non-zero 40-character Git commit provenance checks, and streaming constant-time release archive verification for `amd64` and `arm64` (see [design note](../design/2026-12-24-release-trust.md)).

## Rules

- Publishing needs the owner's approval, on the owner's own computer.
- The files are built on the owner's computer, never by GitHub Actions. Each one carries proof of which commit built it.
- **For updates, servers trust only the offline key.** The first installation brings that key, and trusts the website that it comes from. See the [design note](../design/2026-12-24-installation.md).
- Agents never touch signing keys or releases.
- Every member of the organisation uses a passkey or a hardware key.

## How it works

| Channel | When |
| --- | --- |
| `edge` | Built from `main`, for the owner's test server |
| `beta` | A tag creates a release here first |
| `stable` | After a week in `beta` without a `P0` or `P1` |

**Signing keys.** An offline key on hardware signs a short-lived release key. The catalogue has its own separate key. See [rollout and signing](https://github.com/acasaorg/acasa-apps/blob/main/docs/rollout-and-signing.md).

GoReleaser builds the files. How a server installs them is in [self-update.md](self-update.md). Each release also opens a pull request in both phone repositories with the new `openapi.json`.

## When it fails

- **A bad version is out:** it is withdrawn the same day.
- **The GitHub organisation is taken over:** the attacker's key expires or is revoked, and servers refuse it.

## Why this way

If GitHub held the only key, whoever took over the organisation could update every server. The offline key costs the owner some work for each new release key, and removes that risk.

The first plan built releases with GitHub Actions. The owner decided on 24 December 2026 that nothing relies on it. The computer that builds is now as important as the keys, so how it is kept clean must be decided before the first release.

## Tests

- `internal/release/release_test.go` verifies offline root delegation chains, 90-day delegation caps, channel-scope and mandatory `ExpectedChannel` enforcement, fail-closed revocation lists (revoked release keys, withdrawn versions including `+build` variants, stale cached manifests rejected on updated/expired revocations), cross-domain signature replay rejection, anti-rollback sequence enforcement and SemVer anti-downgrade, 7-day `beta`-to-`stable` promotion and security-fix bypass, prerelease-on-stable and zero-commit rejection, strict JSON validation (non-lowercase/case-folded/duplicate/unknown keys, trailing data, non-object root), and streaming release archive verification (valid, tampered, truncated, oversized, nil reader) using ephemeral test keys.

## Not yet

Real offline hardware signing key ceremony, GoReleaser build pipeline on the owner's computer, wiring `internal/release` into the pre-unpack download check in `acasad`/`acasa` (before step 2 of [self-update](../design/2026-12-24-self-update.md), keeping `acasa-updater` tiny), and automated phone-client OpenAPI pull requests.
