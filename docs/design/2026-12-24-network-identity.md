# Network identity engine

Date: 2026-12-24 · Risk: Red · Architecture: [network-identity.md](../architecture/network-identity.md)

## Problem

Remote access providers such as Tailscale can already identify the caller reaching acasa, so family members and friends should be able to press "Continue as Maria" without a separate acasa password. Because a single Tailscale share link can admit up to 1,000 people and any misconfigured proxy header would forge an identity, network sign-in must enforce strict trust boundaries: per-provider opt-in, permanent-ID-only matching, password confirmation before linking to passworded accounts, persistent blocklists for refused or removed peers, provider-bound sessions with 1-minute re-verification, and header stripping for untrusted connections.

## Options

1. **Fold all provider policy, pending queue, blocklist, and header validation directly into `internal/accounts`.** Keeps one package, but mixes remote-provider HTTP/proxy header handling and pending approval state into core local password/session storage before Step 5 API/DB wiring exists.
2. **Isolate the policy engine, linking rules, blocklist, pending queue, provider-bound session lifecycle, and HTTP header stripping in `internal/accounts/networkid` behind clean account/verifier interfaces.** Allows thorough unit and race testing of every Red security invariant immediately while automatically falling under `internal/accounts` Red-risk PR checks, and lets `internal/accounts` and `internal/gateway` wire directly to it when the Step 5 routes and migrations land.

## Decision

Choose option 2 (`internal/accounts/networkid`).

- **Provider opt-in and secret isolation:** Every provider starts disabled (`Enabled: false`) with `NewUserPolicy: PolicyRefuse`. Disabling a provider immediately revokes all active network-identity sessions bound to that provider and notifies live-connection listeners. Provider shared secrets are stored only as SHA-256 hashes (eliminating length-oracle timing leaks and duplicate secrets across providers) and redacted from JSON and logs.
- **Untrusted header stripping:** HTTP middleware strips `X-Acasa-Provider-Token` and `X-Acasa-Provider-Peer` (case-insensitively from both headers and trailers) on every request before forwarding downstream. Caller authentication accepts those headers only when the request arrives over a trusted provider connection, carries no forwarding headers (`Forwarded`, `X-Forwarded-For`, `X-Original-Forwarded-For`, `X-Forwarded-Host`, `X-Forwarded-Proto`, `X-Forwarded-Port`, `X-Forwarded-Server`, `X-Real-IP`, `X-Client-IP`, `CF-Connecting-IP`, `True-Client-IP`, `Via`), presents a single non-empty token matching a registered enabled provider via constant-time hash comparison, and resolves via `IdentifyPeer` to a non-subnet-router `KindUser` or `KindDevice` peer. Provider proxies must not inject forwarding headers when proxying to `acasad`.
- **Identity kinds:** Only `KindUser` and `KindDevice` with a non-empty permanent ID can sign in or be linked. `KindNameOnly` (mutable email or display name) is display-only and can never link, queue a request, or sign in. `KindDevice` never auto-creates an account; an admin links it once to an account.
- **Linking and unlinking invariants:**
  - Linking to an account that has a password requires verified password proof from that account's owner.
  - Admin accounts can only be linked by that admin themselves (with password proof), never by another admin.
  - Admins can link `KindUser` or `KindDevice` directly to passwordless member accounts.
  - Passwordless network-identity members cannot add a password or passkey unless an admin explicitly enables local auth for that account.
  - Self-unlinking refuses to remove the account's last remaining auth method.
- **Blocklist and pending queue:** Refusing a pending request or admin-removing a linked identity records `(provider, permanent_id)` in a persistent blocklist that overrides even `PolicyAllow` until an admin explicitly unblocks it. Pending requests are capped globally at 20.
- **Provider-bound sessions:** Every network-identity session is pinned to `(provider, kind, permanent_id)`, is never eligible for admin step-up proof, caps sessions per account with idle/expiry sweeps, and re-verifies with the provider (both lazily on requests and actively via `ReverifyDueSessions` for idle live connections) at least every 60 seconds using detached single-flight RPCs. Any provider failure or account deletion revokes the session immediately.
