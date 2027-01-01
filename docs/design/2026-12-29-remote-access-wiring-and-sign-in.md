# Remote access supervision, gateway wiring and network sign-in

Status: agreed, not built except a page for Tailscale and Headscale, see [remote-access.md](../architecture/remote-access.md) · 29 December 2026 · Red

## Problem

All five remote access providers (`tailscale`, `headscale`, `wireguard`, `pangolin`, `netbird`), the `sdk/remoteaccess` contract and conformance suite, `internal/plugins` manifest/signature/systemd rendering, `internal/remoteaccess` plugin manager, and `internal/accounts/network.go` ("Continue as Maria") rules all exist and pass unit/conformance tests. What remains is connecting them into running `acasad`, supervising provider systemd units, wiring `IdentifyPeer` into the gateway and sign-in flow, exposing the admin API/UI, and wiring Pangolin's live Newt subprocess and HTTP API client.

See [remote-access.md](../architecture/remote-access.md), [plugins.md](../architecture/plugins.md), [network-identity.md](../architecture/network-identity.md), and [2026-12-27-decisions-for-the-next-steps.md](2026-12-27-decisions-for-the-next-steps.md).

## Decision

1. **Plugin supervision through `acasa-hostd` (`acasa-plugin@<id>`).**
   - `acasa-hostd` installs, enables, starts, stops, and removes verified `acasa-plugin@<id>` systemd units rendered by `internal/plugins` (after Ed25519 signature check or admin step-up proof for unsigned plugins).
   - Each provider listens on `/run/acasa/provider-<id>.sock` (`0660`, group `acasa`). `acasad` connects via `internal/remoteaccess.Manager`, checks that `GetCapabilities().Provider == <id>`, and rotates a fresh in-memory `GatewayToken` on every connect/reconnect.
2. **Gateway + Network Sign-in ("Continue as Maria") wiring.**
   - Requests arriving on an app's gateway port or acasa's provider listener carry `X-Acasa-Gateway-Token` and `X-Acasa-Peer-Ref`. `acasad` verifies the token against the specific provider's active `GatewayToken`, strips all `X-Acasa-*` headers on any other request, and calls `IdentifyPeer(pubID, peerRef)`.
   - `internal/accounts/network.go` evaluates the verified `accounts.Peer` against the per-provider policy (`off`, `refuse`, `ask`, `allow`), realm match, and `must_match`.
   - Sessions started via network identity are pinned to `(provider, realm, kind, subject)`. `internal/gateway` re-checks `IdentifyPeer` at least every 60 seconds during open connections and closes WebSockets/streams immediately when access is revoked or the provider disconnects.
   - Provider URLs (`WatchStatus.Publications[].Urls`) are fed directly into the gateway's known-`Host` allowlist for requests arriving through that provider only.
3. **Admin API and settings screens.**
   - `/api/v1/remote-access/providers` lists installed providers, their immutable capabilities (including `settings_schema`), live `WatchStatus` (relayed over SSE), and realms.
   - Admin endpoints connect/disconnect providers, publish/unpublish apps, manage WireGuard devices (`MakeDevice`/`SetDevices`), configure per-provider network sign-in policy, approve/refuse waiting join requests, and confirm realm changes after a rebuilt Headscale/NetBird server.
   - Settings forms are rendered declaratively from each provider's `settings_schema` (no plugin JavaScript).
4. **Live Pangolin backend (`providers/pangolin`).**
   - Implement `NewtAPI` launching the external `newt` binary (AGPL, never embedded), checking `newt --version >= 1.19.0`, tracking its PID in `remoteaccess.LocalPeerAuth` (Danger 4), and calling Pangolin's REST API live for resource lifecycle and `VerifyAccess` (Dangers 2, 3, 9), removing the `--fake`-only restriction from `acasa-provider-pangolin`.

## Rejected

- **Polling provider status from the browser.** Status changes stream from `WatchStatus` into `internal/live` SSE.
- **Caching `IdentifyPeer` results across the 60-second re-check.** Violates Danger 9 and [network-identity.md](../architecture/network-identity.md); revoked peers must lose access promptly.

## Tests

- Integration tests in `internal/gateway` + `internal/remoteaccess` + `internal/accounts` verifying end-to-end "Continue as Maria" sign-in, forged `X-Acasa-*` rejection, immediate stream teardown on revocation/disconnect, and realm-change refusal until admin confirmation.
- Browser E2E tests covering provider connect/status updates over SSE, WireGuard device QR creation, and the "Continue as …" sign-in flow.
