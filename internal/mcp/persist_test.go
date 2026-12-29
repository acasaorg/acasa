package mcp

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/doctor"
	"github.com/acasaorg/acasa/internal/live"
	"github.com/acasaorg/acasa/internal/network"
	"github.com/acasaorg/acasa/internal/notifications"
	"github.com/acasaorg/acasa/internal/storage"
)

func TestPersistenceAcrossRestartsAndRawSecretNotStored(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "acasa.db")
	store, err := database.Open(ctx, dbPath, db.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	srv1, err := NewWithDB(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if srv1.Enabled() {
		t.Fatal("fresh MCP server must be disabled by default")
	}

	if err := srv1.SetEnabledContext(ctx, true); err != nil {
		t.Fatal(err)
	}
	rawTok, rec, err := srv1.CreateTokenContext(ctx, "Claude Code", ScopeRead)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rawTok, "_mcp_") || rec.Scope != ScopeRead {
		t.Fatalf("unexpected token: %q %+v", rawTok, rec)
	}

	// Verify raw secret is NEVER stored in the database file.
	var storedCount int
	if err := store.Read().QueryRowContext(ctx, "SELECT COUNT(*) FROM mcp_tokens WHERE CAST(token_hash AS TEXT) LIKE ?", "%"+rawTok+"%").Scan(&storedCount); err != nil {
		t.Fatal(err)
	}
	if storedCount != 0 {
		t.Fatal("raw MCP token was stored in SQLite")
	}

	// Simulate acasad restart: a new Server backed by the same DB loads enabled=true and the token.
	srv2, err := NewWithDB(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if !srv2.Enabled() {
		t.Fatal("enabled state did not persist across restart")
	}
	if tokens := srv2.ListTokens(); len(tokens) != 1 || tokens[0].ID != rec.ID || tokens[0].Label != "Claude Code" {
		t.Fatalf("tokens after restart = %+v", tokens)
	}
	if _, ok := srv2.authenticate("Bearer " + rawTok); !ok {
		t.Fatal("persisted token failed authentication after restart")
	}

	// Revoke token and verify revocation persists across restart.
	revoked, err := srv2.RevokeTokenContext(ctx, rec.ID)
	if err != nil || !revoked {
		t.Fatalf("RevokeTokenContext = %v, %v", revoked, err)
	}
	srv3, err := NewWithDB(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if len(srv3.ListTokens()) != 0 {
		t.Fatalf("revoked token reappeared after restart: %+v", srv3.ListTokens())
	}
	if _, ok := srv3.authenticate("Bearer " + rawTok); ok {
		t.Fatal("revoked token still authenticated")
	}
}

func TestDiagnosticToolsAndPersonalAlertExclusion(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "acasa.db")
	store, err := database.Open(ctx, dbPath, db.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	hub := &live.Hub{}
	notif := notifications.New(store, hub)
	t.Cleanup(notif.Close)

	// Insert a member account so foreign-key constraint on alerts.account_id succeeds.
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO accounts (id, name, name_key, role, must_change_password, created_at) VALUES ('member-ion', 'Ion', 'ion', 'member', 0, 1)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Raise one server-level alert and one personal member alert.
	if _, err := notif.Notify(ctx, "", notifications.SeverityWarning, "disk_low", map[string]string{"free": "5%"}); err != nil {
		t.Fatal(err)
	}
	if _, err := notif.Notify(ctx, "member-ion", notifications.SeverityInfo, "personal_note", nil); err != nil {
		t.Fatal(err)
	}

	srv, err := NewWithDB(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if err := RegisterDiagnosticTools(srv, DiagnosticDeps{
		Doctor: doctor.Config{DataDir: t.TempDir(), DatabasePath: dbPath},
		Network: func(context.Context) (network.Status, error) {
			return network.Status{Hostname: "acasa-test"}, nil
		},
		Disks:         storage.Example,
		Notifications: notif,
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetEnabledContext(ctx, true); err != nil {
		t.Fatal(err)
	}
	tok, _, err := srv.CreateTokenContext(ctx, "diag", ScopeRead)
	if err != nil {
		t.Fatal(err)
	}

	call := func(method string, params any) map[string]any {
		t.Helper()
		payload := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method}
		if params != nil {
			payload["params"] = params
		}
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s got HTTP %d: %s", method, rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %s: %v", method, err)
		}
		return out
	}

	// tools/list returns all 6 read-only diagnostic tools.
	listed := call("tools/list", nil)
	resObj := listed["result"].(map[string]any)
	tools := resObj["tools"].([]any)
	if len(tools) != 6 {
		t.Fatalf("expected 6 diagnostic tools, got %d", len(tools))
	}

	// get_health, get_network, list_disks, list_alerts all return structured JSON.
	for _, name := range []string{"get_health", "get_network", "list_disks"} {
		resp := call("tools/call", map[string]any{"name": name, "arguments": map[string]any{}})
		if resp["error"] != nil {
			t.Fatalf("%s error: %v", name, resp["error"])
		}
	}

	alertsResp := call("tools/call", map[string]any{"name": "list_alerts", "arguments": map[string]any{}})
	content := alertsResp["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(content, "disk_low") {
		t.Fatalf("server alert missing from list_alerts: %s", content)
	}
	if strings.Contains(content, "personal_note") || strings.Contains(content, "member-ion") {
		t.Fatalf("personal member alert leaked through MCP list_alerts: %s", content)
	}

	// Forbidden action is still hard-rejected.
	bad := call("tools/call", map[string]any{"name": "format_disk", "arguments": map[string]any{}})
	if bad["error"] == nil {
		t.Fatalf("forbidden action format_disk did not return error: %v", bad)
	}
}
