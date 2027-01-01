# MCP server

Status: Partial · Step 5 · Risk: Red · Code: internal/mcp, skills/acasa-troubleshooting

Lets an AI assistant look at the server and help run it, within limits that the admin sets.

Working today: `internal/mcp` implements an off-by-default `/mcp` JSON-RPC 2.0 Streamable HTTP (`2025-03-26`) handler wired into `cmd/acasad` at `/mcp` with SQLite persistence (`0008_mcp.sql`, `internal/mcp/store`), `Origin` DNS-rebinding checks, `Content-Type` validation, SHA-256 hashed scoped tokens (`read`, `operate`, `admin`), constant-time verification, immediate revocation, structured audit events, panic recovery, safe `ToolError` filtering, an immutable blocklist refusing forbidden actions, six live read-only diagnostic tools (`get_health`, `get_network`, `get_metrics`, `list_activity`, `list_disks`, `list_alerts`) calling the exact same service functions as the HTTP API, and admin Huma endpoints (`/api/v1/mcp` and `/api/v1/mcp/tokens`); `skills/acasa-troubleshooting/SKILL.md` provides the companion troubleshooting workflow.

## Rules

- Off by default.
- Tokens have one of three scopes: read, operate or admin.
- Tools call the exact same service functions as the API. There is no second way in with other checks.
- **Never available through MCP:** formatting disks, pool changes, deleting backups, installing plugins, changing accounts.

## How it works

`acasad` serves MCP at `/mcp`. `internal/mcp` has its own layer for Streamable HTTP and JSON-RPC 2.0, without a dependency. An admin turns it on and creates a token through the API.

**Troubleshooting skill.** acasa ships `skills/acasa-troubleshooting/`, so users can point Claude Code, Codex or other MCP clients at their server to diagnose issues safely. Its structure follows Silo's troubleshooting skill. It uses the checks from [diagnostics.md](diagnostics.md).

## When it fails

- **The assistant is misled by text that it reads,** such as a log line: the scope and the list above limit the damage.
- **A token leaks:** the admin removes it.

## Why this way

Most people who run a home server have no colleague to ask. An assistant that can see the real state gives better answers than one that guesses. A chat built into acasa was put off until after v1. No reason was recorded.

## Tests

- `internal/mcp` tests disabled-by-default 404, Origin and Content-Type enforcement, 401 on missing/wrong/revoked tokens, case-insensitive Bearer parsing, JSON-RPC 2.0 protocol edge cases (`initialize`, `ping`, notifications, `id: null`, oversized bodies, batch rejection, panic recovery, error redaction), scope enforcement (`read` vs `operate` vs `admin`), audit events, hard rejection of forbidden actions and variants, SQLite restart persistence without storing raw secrets, and live diagnostic tools including personal-alert exclusion.
- `internal/api/mcp_test.go` tests admin-only `/api/v1/mcp` toggle, token creation/listing/revocation, member 403 rejection, and calling `/mcp` with a created token.
- Step 5 is done when an AI assistant can diagnose a simulated fault through MCP and the troubleshooting skill.

## Not yet

The official Go SDK, which [stack.md](stack.md) chose. A page to turn MCP on and manage tokens. Tools that change something: the scopes `operate` and `admin` exist, and no tool uses them.
