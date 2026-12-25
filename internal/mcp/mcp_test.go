package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestMCPDisabledByDefaultForbiddenActionsAndScopes(t *testing.T) {
	t.Parallel()

	srv := New()
	var (
		auditMu sync.Mutex
		events  []AuditEvent
	)
	srv.SetAuditFunc(func(ev AuditEvent) {
		auditMu.Lock()
		events = append(events, ev)
		auditMu.Unlock()
	})

	// Permanently forbidden actions (including whitespace/case/separator/namespace variants) cannot be registered or called.
	for _, forbidden := range []string{
		"format_disk", " format_disk", "format-disk", "formatDisk", "storage.format_disk",
		"create_pool", "delete_pool", "delete_backup", "delete_snapshot",
		"install_plugin", "uninstall_plugin", "change_password", "update_account", "reset_admins",
	} {
		if !IsForbidden(forbidden) {
			t.Errorf("IsForbidden(%q) = false, want true", forbidden)
		}
		if err := srv.RegisterTool(Tool{
			Name:     forbidden,
			MinScope: ScopeAdmin,
			Handler:  func(context.Context, json.RawMessage) (any, error) { return nil, nil },
		}); err == nil {
			t.Errorf("forbidden tool %q should have been rejected", forbidden)
		}
	}

	// Mutating the returned copy of ForbiddenActions must not affect the guard.
	list := ForbiddenActions()
	list[0] = "harmless"
	if !IsForbidden("format_disk") {
		t.Fatal("ForbiddenActions copy mutated internal guard")
	}

	if err := srv.RegisterTool(Tool{
		Name:        "get_health",
		Description: "Check server health",
		MinScope:    ScopeRead,
		Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			caller, ok := CallerFromContext(ctx)
			if !ok || caller.ID == "" {
				return nil, errors.New("missing caller in ctx")
			}
			return map[string]string{"status": "ok", "caller": caller.Label, "args": string(args)}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	// Duplicate registration must fail.
	if err := srv.RegisterTool(Tool{
		Name:     "get_health",
		MinScope: ScopeRead,
		Handler:  func(context.Context, json.RawMessage) (any, error) { return nil, nil },
	}); err == nil {
		t.Fatal("duplicate tool registration should fail")
	}
	if err := srv.RegisterTool(Tool{
		Name:        "restart_app",
		Description: "Restart an installed app",
		MinScope:    ScopeOperate,
		Handler:     func(context.Context, json.RawMessage) (any, error) { return map[string]bool{"restarted": true}, nil },
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.RegisterTool(Tool{
		Name:        "safe_err",
		Description: "Returns safe ToolError",
		MinScope:    ScopeRead,
		Handler: func(context.Context, json.RawMessage) (any, error) {
			return nil, NewToolError("app_not_found", "no such app")
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.RegisterTool(Tool{
		Name:        "internal_err",
		Description: "Returns raw internal error",
		MinScope:    ScopeRead,
		Handler: func(context.Context, json.RawMessage) (any, error) {
			return nil, errors.New("sqlite: /var/lib/acasa/secret.db locked")
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.RegisterTool(Tool{
		Name:        "panicker",
		Description: "Panics during call",
		MinScope:    ScopeAdmin,
		Handler:     func(context.Context, json.RawMessage) (any, error) { panic("boom") },
	}); err != nil {
		t.Fatal(err)
	}

	readTok, readRec, err := srv.CreateToken("claude-readonly", ScopeRead)
	if err != nil {
		t.Fatal(err)
	}
	opTok, _, err := srv.CreateToken("claude-operate", ScopeOperate)
	if err != nil {
		t.Fatal(err)
	}
	adminTok, _, err := srv.CreateToken("claude-admin", ScopeAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := srv.CreateToken("bad", "superuser"); err == nil {
		t.Fatal("invalid scope should fail")
	}
	if len(srv.ListTokens()) != 3 {
		t.Fatalf("ListTokens = %d, want 3", len(srv.ListTokens()))
	}

	// Off by default -> 404 even with a valid token.
	if rr := callMCP(t, srv, readTok, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); rr.Code != http.StatusNotFound {
		t.Fatalf("disabled MCP status = %d, want 404", rr.Code)
	}

	srv.SetEnabled(true)

	// Method 405 with Allow: POST, Content-Type 415, Cross-Origin 403.
	getReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://acasa.local/mcp", nil)
	getRR := httptest.NewRecorder()
	srv.ServeHTTP(getRR, getReq)
	if getRR.Code != http.StatusMethodNotAllowed || getRR.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("GET /mcp = %d Allow=%q", getRR.Code, getRR.Header().Get("Allow"))
	}

	badOriginReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://acasa.local/mcp", strings.NewReader(`{}`))
	badOriginReq.Header.Set("Origin", "https://evil.example")
	badOriginReq.Header.Set("Content-Type", "application/json")
	badOriginRR := httptest.NewRecorder()
	srv.ServeHTTP(badOriginRR, badOriginReq)
	if badOriginRR.Code != http.StatusForbidden {
		t.Fatalf("evil Origin = %d, want 403", badOriginRR.Code)
	}

	badCTReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://acasa.local/mcp", strings.NewReader(`{}`))
	badCTReq.Header.Set("Content-Type", "text/plain")
	badCTRR := httptest.NewRecorder()
	srv.ServeHTTP(badCTRR, badCTReq)
	if badCTRR.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("bad Content-Type = %d, want 415", badCTRR.Code)
	}

	// Missing or invalid token -> 401; case-insensitive "bearer " scheme works.
	if rr := callMCP(t, srv, "", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); rr.Code != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d, want 401", rr.Code)
	}
	if rr := callMCP(t, srv, "wrong-token", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); rr.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token status = %d, want 401", rr.Code)
	}

	lowerBearerReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://acasa.local/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	lowerBearerReq.Header.Set("Content-Type", "application/json")
	lowerBearerReq.Header.Set("Authorization", "bearer "+readTok)
	lowerBearerRR := httptest.NewRecorder()
	srv.ServeHTTP(lowerBearerRR, lowerBearerReq)
	if lowerBearerRR.Code != http.StatusOK || !strings.Contains(lowerBearerRR.Body.String(), `"result":{}`) {
		t.Fatalf("lowercase bearer ping = %d %s", lowerBearerRR.Code, lowerBearerRR.Body.String())
	}

	// initialize + notifications/initialized + unknown notification -> 202.
	rr := callMCP(t, srv, readTok, `{"jsonrpc":"2.0","id":"init-1","method":"initialize"}`)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), protocolVersion) {
		t.Fatalf("initialize = %d %s", rr.Code, rr.Body.String())
	}
	if rr := callMCP(t, srv, readTok, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); rr.Code != http.StatusAccepted || rr.Body.Len() != 0 {
		t.Fatalf("notification = %d %q, want 202 empty", rr.Code, rr.Body.String())
	}

	// Malformed JSON includes "id":null; wrong version -> -32600; oversized -> 413; non-object args -> -32602.
	if rr := callMCP(t, srv, readTok, `{bad`); !strings.Contains(rr.Body.String(), `"id":null`) || !strings.Contains(rr.Body.String(), "-32700") {
		t.Fatalf("parse error = %s", rr.Body.String())
	}
	if rr := callMCP(t, srv, readTok, `{"jsonrpc":"1.0","id":1,"method":"ping"}`); !strings.Contains(rr.Body.String(), "-32600") {
		t.Fatalf("wrong jsonrpc version = %s", rr.Body.String())
	}
	if rr := callMCP(t, srv, readTok, `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`); !strings.Contains(rr.Body.String(), "-32600") {
		t.Fatalf("batch rejection = %s", rr.Body.String())
	}
	huge := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"pad":"` + strings.Repeat("a", maxRequestBodyBytes+10) + `"}}`
	if rr := callMCP(t, srv, readTok, huge); rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status = %d, want 413", rr.Code)
	}
	if rr := callMCP(t, srv, readTok, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"get_health","arguments":[1,2]}}`); !strings.Contains(rr.Body.String(), "-32602") {
		t.Fatalf("non-object args = %s", rr.Body.String())
	}

	// Read token sees only read tools, gets caller in ctx, and is refused on operate tools.
	rr = callMCP(t, srv, readTok, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "get_health") || strings.Contains(rr.Body.String(), "restart_app") {
		t.Fatalf("read tools/list = %d %s", rr.Code, rr.Body.String())
	}
	rr = callMCP(t, srv, readTok, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_health"}}`)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `\"status\":\"ok\"`) || !strings.Contains(rr.Body.String(), `claude-readonly`) {
		t.Fatalf("read get_health = %d %s", rr.Code, rr.Body.String())
	}
	rr = callMCP(t, srv, readTok, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"restart_app"}}`)
	if !strings.Contains(rr.Body.String(), "insufficient token scope") {
		t.Fatalf("read calling operate tool should fail scope check: %s", rr.Body.String())
	}

	// Safe ToolError is surfaced, raw internal error is redacted, and panics return -32603.
	rr = callMCP(t, srv, readTok, `{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"safe_err"}}`)
	if !strings.Contains(rr.Body.String(), "app_not_found") || !strings.Contains(rr.Body.String(), `"isError":true`) {
		t.Fatalf("safe_err = %s", rr.Body.String())
	}
	rr = callMCP(t, srv, readTok, `{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"internal_err"}}`)
	if strings.Contains(rr.Body.String(), "secret.db") || !strings.Contains(rr.Body.String(), "internal_error") {
		t.Fatalf("internal_err leaked or wrong: %s", rr.Body.String())
	}
	rr = callMCP(t, srv, adminTok, `{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"panicker"}}`)
	if !strings.Contains(rr.Body.String(), "-32603") {
		t.Fatalf("panic recovery = %s", rr.Body.String())
	}
	rr = callMCP(t, srv, adminTok, `{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"format-disk"}}`)
	if !strings.Contains(rr.Body.String(), "action is forbidden on MCP") {
		t.Fatalf("forbidden action call = %s", rr.Body.String())
	}

	// Operate token can call operate tools.
	rr = callMCP(t, srv, opTok, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"restart_app"}}`)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "restarted") {
		t.Fatalf("operate restart_app = %d %s", rr.Code, rr.Body.String())
	}

	// Revoking token immediately blocks further calls.
	if !srv.RevokeToken(readRec.ID) {
		t.Fatal("RevokeToken returned false")
	}
	if rr := callMCP(t, srv, readTok, `{"jsonrpc":"2.0","id":6,"method":"tools/list"}`); rr.Code != http.StatusUnauthorized {
		t.Fatalf("revoked token status = %d, want 401", rr.Code)
	}

	// Audit events were recorded for lifecycle and RPC actions.
	auditMu.Lock()
	eventCount := len(events)
	auditMu.Unlock()
	if eventCount < 5 {
		t.Errorf("expected audit events to be recorded, got %d", eventCount)
	}
}

func callMCP(t *testing.T, srv *Server, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://acasa.local/mcp", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	return rr
}
