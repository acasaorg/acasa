# Release signing trust chain and channel verification

Status: proposed · 24 December 2026 · Risk: Red · Architecture: [releases.md](../architecture/releases.md)

## Problem

acasa builds releases on the owner's own computer (never on GitHub Actions) and distributes updates over three channels (`edge`, `beta`, `stable`). If the GitHub organisation or a build machine is compromised, attackers must not be able to push malicious updates to existing servers or replay an older vulnerable version. Servers therefore trust only an offline hardware root key embedded at first installation, which delegates signing authority to short-lived release keys and can revoke compromised keys or withdraw bad versions the same day. Per [self-update](2026-12-24-self-update.md), signature verification runs in the old version before unpacking step 2 (never inside `acasa-updater`), and releases ship as archives that may introduce new `acasa*` programs or units unknown to older versions.

## Options

1. **Sign release archives directly with one long-lived key embedded in binaries.** Simple, but compromise of the build machine or key exposes every server indefinitely with no delegation expiry.
2. **Two-tier Ed25519 trust chain in `internal/release`:** offline root key signs short-lived release-key delegations (max 90 days) and short-lived revocation/withdrawal lists (default max 48 hours, hard cap 7 days); the delegated release key signs channel-scoped release manifests carrying build commit proof and per-architecture release archive checksums.

## Decision

Choose option 2 (`internal/release`).

- **Three domain-separated signature preimages:** delegations (`acasa-release-delegation-v1`), revocation lists (`acasa-release-revocations-v1`), and release manifests (`acasa-release-manifest-v1`), each binding `key_id` into the signed preimage with strict lowercase hex encoding.
- **Short-lived delegations & key separation:** Delegated release keys expire in at most 90 days, are scoped to explicit allowed channels, must not reuse an offline root key's public bytes or key ID, and reject the low-order Ed25519 identity point.
- **Fail-closed revocations and channels:** `VerifyManifest` and `VerifyArtifact` require a non-nil, fresh, offline-signed `*VerifiedRevocations` (default max validity 48 hours, hard cap 7 days) and a non-empty `ExpectedChannel` so an attacker cannot omit revocations or downgrade a `stable` server onto a `beta` manifest.
- **Anti-rollback and anti-downgrade:** Every signed document enforces monotonic per-channel `sequence >= 1`. `VerifyManifest` also supports SemVer `CurrentVersion` anti-downgrade verification, rejects prerelease tags on `stable`, and rejects all-zero Git commit SHAs.
- **Forward-compatible archive verification:** Artifacts identify per-architecture release archives (`acasa-<version>-linux-<arch>.tar.gz` or `.tar.zst`) rather than a frozen binary list, matching [self-update](2026-12-24-self-update.md) so older versions can verify future releases containing newly added `acasa*` programs and systemd units.
- **Channel promotion guard:** `stable` manifests must prove at least 7 days in `beta` (`BetaPublishedAt`, bounded against clock skew and future/overflow dates) unless `security_fix` is true. Note: because `beta_published_at` and `security_fix` are signed by the `stable`-delegated release key, this is a publisher policy guard rather than a cryptographic defense against a compromised `stable` release key (which is mitigated by short delegation lifetimes and same-day offline root key revocation).
- **Strict JSON canonicalization:** Rejects invalid UTF-8, non-object roots, non-`[a-z0-9_]` object keys (preventing `encoding/json` Unicode `EqualFold` parser differentials), duplicate keys in O(N) time with a per-object key cap, unknown fields, and trailing tokens.
