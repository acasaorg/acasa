# Signed app catalogue verification and rollout

Date: 2026-12-24 · Risk: Red · Architecture: [apps.md](../architecture/apps.md), [app-updates.md](../architecture/app-updates.md)

## Problem

`acasad` (non-root) displays the app store and checks for updates, while `acasa-hostd` (root) installs apps and applies updates. Both must trust only curated apps signed by acasa's dedicated catalogue key, refuse withdrawn/bad versions even across SemVer build-metadata variants, scope privileged/host-network/docker-socket exceptions to individual services, validate user settings strictly without letting settings overwrite host or Compose variables (`APP_DATA`, `DOCKER_*`, `COMPOSE_*`), generate secrets on the user's server, and compute deterministic staged rollout waves (`5%` / `30%` / `100%`) with immediate security-fix bypass.

## Options

1. **Place catalogue verification inside `internal/apps` alongside Docker and `compose-go`.** Forces `acasad` either to duplicate catalogue parsing or to import a package adjacent to Docker/Compose, blurring the root boundary.
2. **Isolate catalogue verification, `acasa-apps` manifest validation, settings validation, server-side secret generation, bad-version blocklists, and rollout bucketing in `internal/catalogue` with zero Docker or `compose-go` imports.** Both `acasad` and `acasa-hostd` share one verified parser, while `acasa-hostd` re-verifies every signature and digest independently before handing the Compose file to `internal/apps`.

## Decision

Choose option 2 (`internal/catalogue`).

- **Ed25519 envelope:** Domain-separated signature over `acasa-catalogue-v1\n<key_id>\n<payload>` with lowercase hex encoding, trusted catalogue-only public keys, monotonic `sequence >= 1` anti-rollback, and a bounded index validity window (default 14 days) re-checked on every lookup so cached indexes cannot outlive a bad-version withdrawal.
- **Strict JSON decoding:** Rejects duplicate keys case-insensitively (`strings.EqualFold`) to eliminate parser differentials with Go's `encoding/json`, requires root JSON objects, bounds nesting depth, enables `DisallowUnknownFields()` and `UseNumber()`, and rejects trailing data.
- **Authoritative `acasa-apps` schema alignment:** `AppManifest` matches `acasa-apps/schema/app.schema.json` including service-scoped `exceptions` (`{service, kind, reason}` with `privileged`, `host-network`, `docker-socket`) and non-gateway `ports` (`{service, port, protocol, purpose}`).
- **Canonical bad-version blocklist:** Blocklist matching strips SemVer `+build` metadata and lowercases pre-release tags so `2.0.9+build1` can never evade a block on `2.0.9`. Blocked versions are always refused, even when `security_fix` is true.
- **Settings and secrets:** Reserved environment variable names (`APP_DATA`, `ACASA_*`, `COMPOSE_*`, `DOCKER_*`, `LD_*`, `PATH`, `HOME`, `USER`, `SHELL`, `TMPDIR`, `SSL_*`, `*_PROXY`) are rejected for both settings and secrets. Defaults and enums are validated at manifest load time; `alphanum` secrets scale character length to deliver the full requested bit entropy; `GeneratedSecrets` redacts all values and refuses JSON/text marshaling.
