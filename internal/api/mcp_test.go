package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestMCPAdminAPIAndLiveEndpoint(t *testing.T) {
	s, ana, ion, _ := family(t)

	// Unauthenticated and non-admin callers are refused on /api/v1/mcp.
	if a := s.send(request{method: http.MethodGet, path: "/api/v1/mcp"}); a.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/v1/mcp: %d %s", a.Code, a.Body)
	}
	if a := s.send(request{method: http.MethodGet, path: "/api/v1/mcp", token: ion}); a.Code != http.StatusForbidden {
		t.Fatalf("member GET /api/v1/mcp: %d %s", a.Code, a.Body)
	}
	if a := s.send(request{method: http.MethodPut, path: "/api/v1/mcp", token: ion, body: `{"enabled":true}`}); a.Code != http.StatusForbidden {
		t.Fatalf("member PUT /api/v1/mcp: %d %s", a.Code, a.Body)
	}

	// Off by default: /mcp returns 404 even before auth.
	if a := s.send(request{method: http.MethodPost, path: "/mcp", body: `{"jsonrpc":"2.0","id":1,"method":"ping"}`}); a.Code != http.StatusNotFound {
		t.Fatalf("disabled /mcp got %d %s, want 404", a.Code, a.Body)
	}

	// Admin enables MCP and creates a read-scoped token.
	a := s.send(request{method: http.MethodPut, path: "/api/v1/mcp", token: ana, body: `{"enabled":true}`})
	if a.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/mcp: %d %s", a.Code, a.Body)
	}
	var status MCPStatus
	if err := json.Unmarshal(a.Body.Bytes(), &status); err != nil || !status.Enabled || len(status.Tokens) != 0 {
		t.Fatalf("unexpected MCP status: %+v err=%v", status, err)
	}

	c := s.send(request{method: http.MethodPost, path: "/api/v1/mcp/tokens", token: ana, body: `{"label":"Assistant","scope":"read"}`})
	if c.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/mcp/tokens: %d %s", c.Code, c.Body)
	}
	var created MCPCreatedToken
	if err := json.Unmarshal(c.Body.Bytes(), &created); err != nil || created.Token == "" || created.Record.ID == "" {
		t.Fatalf("unexpected created token: %+v err=%v", created, err)
	}

	// GET /api/v1/mcp lists the token metadata and NEVER leaks the raw secret.
	g := s.send(request{method: http.MethodGet, path: "/api/v1/mcp", token: ana})
	if g.Code != http.StatusOK || strings.Contains(g.Body.String(), created.Token) {
		t.Fatalf("GET /api/v1/mcp bad or leaked token: %d %s", g.Code, g.Body)
	}

	// Call live /mcp tools/call get_health using the created Bearer token.
	rpc := s.send(request{
		method: http.MethodPost,
		path:   "/mcp",
		token:  created.Token,
		body:   `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_health","arguments":{}}}`,
	})
	if rpc.Code != http.StatusOK || !strings.Contains(rpc.Body.String(), "checks") || !strings.Contains(rpc.Body.String(), "acasad") {
		t.Fatalf("POST /mcp get_health: %d %s", rpc.Code, rpc.Body)
	}

	// Revoke token -> /mcp immediately returns 401; revoking again returns 404.
	del := s.send(request{method: http.MethodDelete, path: "/api/v1/mcp/tokens/" + created.Record.ID, token: ana})
	if del.Code != http.StatusNoContent {
		t.Fatalf("DELETE /api/v1/mcp/tokens: %d %s", del.Code, del.Body)
	}
	if again := s.send(request{method: http.MethodDelete, path: "/api/v1/mcp/tokens/" + created.Record.ID, token: ana}); again.Code != http.StatusNotFound {
		t.Fatalf("second DELETE got %d, want 404", again.Code)
	}
	if denied := s.send(request{
		method: http.MethodPost,
		path:   "/mcp",
		token:  created.Token,
		body:   `{"jsonrpc":"2.0","id":2,"method":"ping"}`,
	}); denied.Code != http.StatusUnauthorized {
		t.Fatalf("revoked token on /mcp got %d, want 401", denied.Code)
	}
}
