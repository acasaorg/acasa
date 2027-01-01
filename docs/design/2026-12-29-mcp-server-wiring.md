# MCP server wiring, persistence and live tools

Status: built, except the page in the settings, see [mcp.md](../architecture/mcp.md) · 29 December 2026 · Red

## Problem

`internal/mcp` implements the off-by-default `/mcp` Streamable HTTP JSON-RPC 2.0 server, scoped SHA-256 hashed Bearer tokens (`read`, `operate`, `admin`), Origin DNS-rebinding protection, panic recovery, audit hooks, and the immutable blocklist of forbidden destructive actions. However, it is not yet wired into `cmd/acasad`, tokens and the enabled toggle live only in memory, no live acasa service tools are registered, and there is no admin API or UI to enable MCP or manage tokens.

See [mcp.md](../architecture/mcp.md).

## Decision

1. **Persist enabled state and hashed tokens in SQLite (`0008_mcp.sql`).**
   - `mcp_settings` holds a single row (`id = 1`, `enabled INTEGER NOT NULL DEFAULT 0`, `updated_at TEXT NOT NULL`). Off by default on every fresh install.
   - `mcp_tokens` holds `id`, `label`, `scope` (`read` | `operate` | `admin`), `token_hash` (32-byte SHA-256 digest — raw token is never stored), and `created_at`.
   - `internal/mcp` loads persisted state on `acasad` startup and writes changes atomically via `database.DB.Write`.
2. **Register read-only diagnostic tools calling the exact same service functions as the HTTP API.**
   - Every tool checks its `MinScope` and invokes the same Go service function used by `internal/api` — never a second data path:
     - `get_health` (`read`): runs `doctor.Run(ctx, cfg)`.
     - `get_network` (`read`): runs `network.Inspect(ctx)`.
     - `get_metrics` (`read`): returns current `metrics.Snapshot()`.
     - `list_activity` (`read`): returns recent `activity.List(...)` entries (bounded limit).
     - `list_disks` (`read`): returns `disks(ctx)` (real or `--fake` disks).
     - `list_alerts` (`read`): returns active/recent server alerts from `notifications.ListAlerts(...)` (never personal member alerts).
   - Forbidden actions (formatting disks, pool changes, deleting backups, installing plugins, changing accounts) remain permanently blocked by `internal/mcp.IsForbidden`.
3. **Mount `/mcp` in `cmd/acasad` cleanly alongside `/api/v1`.**
   - `/mcp` authenticates solely with `Authorization: Bearer <token>` and enforces `internal/mcp`'s own `Origin` DNS-rebinding check, so it is mounted directly on the root mux outside `api.Protect`'s browser-cookie CSRF wrapper (while still rejecting cross-origin browser requests).
   - Every MCP audit event flows into structured server logs (and activity audit trail when wired).
4. **Admin-only HTTP API (`internal/api/mcp.go`) and settings screen.**
   - `GET /api/v1/mcp`: admin-only; returns `enabled` and `tokens` metadata (never raw secrets or hashes).
   - `PUT /api/v1/mcp`: admin-only; toggles `enabled`.
   - `POST /api/v1/mcp/tokens`: admin-only; creates a token with `label` and `scope`, returning the raw token once.
   - `DELETE /api/v1/mcp/tokens/{id}`: admin-only; revokes a token immediately.
   - Follow-up: evaluate swapping the internal JSON-RPC transport to the official Go MCP SDK once its Streamable HTTP transport stabilizes without pulling forbidden or heavy dependencies.

## Rejected

- **Keeping tokens only in memory.** Restarting `acasad` during an update would silently break every configured AI assistant.
- **Separate SQL queries inside `internal/mcp` tools.** Violates the rule in [mcp.md](../architecture/mcp.md) that tools call the exact same service functions as the API.

## Tests

- SQLite round-trip tests in `internal/mcp` verifying restart persistence of `enabled` and hashed tokens, immediate revocation, and zero raw-secret storage.
- End-to-end API + `/mcp` HTTP tests in `internal/api` and `cmd/acasad` verifying: disabled-by-default `404`, non-admin `403` on management routes, creating a `read` token via `/api/v1/mcp/tokens`, calling `initialize`/`tools/list`/`tools/call` (`get_health`, `get_network`, `list_disks`, `list_alerts`, `list_activity`, `get_metrics`), verifying forbidden actions are rejected, and verifying revoked tokens immediately get `401`.
