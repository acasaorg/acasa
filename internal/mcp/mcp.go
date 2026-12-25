// Package mcp exposes acasa's scoped, off-by-default Model Context Protocol
// server over HTTP JSON-RPC 2.0 (protocol 2025-03-26). Tools call the exact
// same service functions as the HTTP API, and forbidden destructive actions
// are never registered or callable through MCP. docs/architecture/mcp.md
// explains the rules.
package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/acasaorg/acasa/internal/brand"
)

// Token scopes from docs/architecture/mcp.md.
const (
	ScopeRead    = "read"
	ScopeOperate = "operate"
	ScopeAdmin   = "admin"
)

const (
	protocolVersion     = "2025-03-26"
	maxRequestBodyBytes = 256 << 10
	maxResultBytes      = 1 << 20
	maxTokens           = 128
	maxLabelRunes       = 64
	defaultToolTimeout  = 30 * time.Second
)

var (
	toolNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

	// forbiddenActions are NEVER available through MCP, even with admin scope.
	// Unexported so callers cannot mutate the guard at runtime.
	forbiddenActions = []string{
		"format_disk",
		"wipe_disk",
		"partition_disk",
		"create_pool",
		"modify_pool",
		"delete_pool",
		"destroy_pool",
		"remove_pool",
		"repair_pool",
		"mount_disk",
		"unmount_disk",
		"delete_backup",
		"delete_snapshot",
		"prune_backup",
		"purge_backup",
		"install_plugin",
		"uninstall_plugin",
		"remove_plugin",
		"enable_plugin",
		"disable_plugin",
		"create_account",
		"delete_account",
		"update_account",
		"modify_account",
		"change_role",
		"change_password",
		"reset_password",
		"reset_admins",
		"add_admin",
		"remove_admin",
		"link_identity",
	}
)

// ForbiddenActions returns a defensive copy of the permanently forbidden action list.
func ForbiddenActions() []string {
	return slices.Clone(forbiddenActions)
}

// IsForbidden reports whether name (after canonicalizing whitespace, case,
// namespaces, and separators) matches any permanently forbidden MCP action.
func IsForbidden(name string) bool {
	norm := canonicalActionName(name)
	if norm == "" {
		return false
	}
	if slices.Contains(forbiddenActions, norm) {
		return true
	}
	// Check bare suffix after namespace delimiters such as "storage.format_disk".
	if idx := strings.LastIndexAny(norm, "./:"); idx >= 0 && idx+1 < len(norm) {
		if slices.Contains(forbiddenActions, norm[idx+1:]) {
			return true
		}
	}
	return false
}

func canonicalActionName(name string) string {
	s := strings.TrimSpace(name)
	var b strings.Builder
	b.Grow(len(s) + 4)
	var prev rune
	for i, r := range s {
		switch {
		case r == '-' || r == ' ':
			b.WriteByte('_')
		case r >= 'A' && r <= 'Z':
			if i > 0 && prev >= 'a' && prev <= 'z' {
				b.WriteByte('_')
			}
			b.WriteRune(r + ('a' - 'A'))
		default:
			b.WriteRune(r)
		}
		prev = r
	}
	return b.String()
}

// ToolError is an explicitly safe, user-facing error returned by a Tool.Handler.
// Any non-ToolError returned by a handler is logged server-side and reported as
// a generic internal_error so internal paths or SQL errors never leak.
type ToolError struct {
	Code    string
	Message string
}

func (e *ToolError) Error() string {
	if e.Message != "" {
		return e.Code + ": " + e.Message
	}
	return e.Code
}

// NewToolError creates a safe error that may be shown to an MCP client.
func NewToolError(code, message string) error {
	return &ToolError{Code: code, Message: message}
}

type callerCtxKey struct{}

// CallerFromContext returns the authenticated MCP TokenRecord attached to ctx
// during a tool invocation.
func CallerFromContext(ctx context.Context) (TokenRecord, bool) {
	rec, ok := ctx.Value(callerCtxKey{}).(TokenRecord)
	return rec, ok
}

// AuditEvent records one security-relevant MCP event (never includes secrets).
type AuditEvent struct {
	Time    time.Time
	Action  string
	TokenID string
	Label   string
	Scope   string
	Tool    string
	Outcome string
}

// Tool describes one callable MCP tool bound to an acasa service function.
type Tool struct {
	Name        string
	Description string
	MinScope    string // ScopeRead, ScopeOperate, or ScopeAdmin
	InputSchema map[string]any
	Handler     func(ctx context.Context, args json.RawMessage) (any, error)
}

// TokenRecord is the public metadata for one MCP access token (never includes
// the raw secret or its hash).
type TokenRecord struct {
	ID        string    `json:"id"`
	Label     string    `json:"label"`
	Scope     string    `json:"scope"`
	CreatedAt time.Time `json:"created_at"`
}

type storedToken struct {
	record TokenRecord
	hash   [32]byte
}

// Server serves MCP JSON-RPC 2.0 requests at /mcp. It is off by default until
// an admin calls SetEnabled(true).
type Server struct {
	mu             sync.RWMutex
	enabled        bool
	tokens         map[string]storedToken // by token ID
	tools          map[string]Tool
	allowedOrigins map[string]bool
	toolTimeout    time.Duration
	auditFn        func(AuditEvent)
	now            func() time.Time
}

// New creates a disabled MCP Server with no tokens and no registered tools.
func New() *Server {
	return &Server{
		tokens:         map[string]storedToken{},
		tools:          map[string]Tool{},
		allowedOrigins: map[string]bool{},
		toolTimeout:    defaultToolTimeout,
		now:            time.Now,
	}
}

// SetAuditFunc installs an audit callback invoked on token lifecycle changes,
// authentication failures, forbidden-action attempts, scope denials, and tool calls.
func (s *Server) SetAuditFunc(fn func(AuditEvent)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.auditFn = fn
}

// AllowOrigin permits cross-origin browser MCP requests from origin (scheme://host[:port]).
func (s *Server) AllowOrigin(origin string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.allowedOrigins[strings.ToLower(strings.TrimRight(strings.TrimSpace(origin), "/"))] = true
}

func (s *Server) emitAudit(ev AuditEvent) {
	ev.Time = s.now().UTC()
	s.mu.RLock()
	fn := s.auditFn
	s.mu.RUnlock()
	if fn != nil {
		fn(ev)
		return
	}
	slog.Info("mcp audit", "action", ev.Action, "token_id", ev.TokenID, "scope", ev.Scope, "tool", ev.Tool, "outcome", ev.Outcome)
}

// SetEnabled turns the MCP server on or off. Off by default.
func (s *Server) SetEnabled(on bool) {
	s.mu.Lock()
	s.enabled = on
	s.mu.Unlock()
	outcome := "disabled"
	if on {
		outcome = "enabled"
	}
	s.emitAudit(AuditEvent{Action: "set_enabled", Outcome: outcome})
}

// Enabled reports whether the MCP server is currently enabled.
func (s *Server) Enabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.enabled
}

// RegisterTool adds a tool to the MCP server. Enforces strict snake_case tool
// names, refuses duplicate registrations, invalid scopes, and any forbidden action.
func (s *Server) RegisterTool(t Tool) error {
	if !toolNameRe.MatchString(t.Name) || t.Handler == nil {
		return errors.New("valid snake_case tool name and handler are required")
	}
	if IsForbidden(t.Name) {
		return fmt.Errorf("tool %q is permanently forbidden on MCP", t.Name)
	}
	if scopeRank(t.MinScope) < 0 {
		return fmt.Errorf("invalid tool scope %q", t.MinScope)
	}
	schemaCopy, err := cloneSchema(t.InputSchema)
	if err != nil {
		return fmt.Errorf("invalid input schema: %w", err)
	}
	t.InputSchema = schemaCopy

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.tools[t.Name]; exists {
		return fmt.Errorf("tool %q is already registered", t.Name)
	}
	s.tools[t.Name] = t
	return nil
}

func cloneSchema(in map[string]any) (map[string]any, error) {
	if in == nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}, nil
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// CreateToken generates a new random MCP token, stores only its SHA-256 hash,
// and returns the raw secret once along with its metadata record.
func (s *Server) CreateToken(label, scope string) (rawToken string, rec TokenRecord, err error) {
	if scopeRank(scope) < 0 {
		return "", TokenRecord{}, fmt.Errorf("invalid scope %q", scope)
	}
	cleanLabel := sanitizeLabel(label)
	rawToken = strings.ToLower(brand.Name) + "_mcp_" + rand.Text()
	rec = TokenRecord{
		ID:        rand.Text(),
		Label:     cleanLabel,
		Scope:     scope,
		CreatedAt: s.now().UTC(),
	}
	s.mu.Lock()
	if len(s.tokens) >= maxTokens {
		s.mu.Unlock()
		return "", TokenRecord{}, errors.New("maximum number of MCP tokens reached")
	}
	s.tokens[rec.ID] = storedToken{record: rec, hash: sha256.Sum256([]byte(rawToken))}
	s.mu.Unlock()
	s.emitAudit(AuditEvent{Action: "create_token", TokenID: rec.ID, Label: rec.Label, Scope: rec.Scope, Outcome: "ok"})
	return rawToken, rec, nil
}

func sanitizeLabel(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	count := 0
	for _, r := range s {
		if r < 0x20 || r == 0x7f || !utf8.ValidRune(r) {
			continue
		}
		if count >= maxLabelRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

// ListTokens returns metadata for all active tokens (never secrets).
func (s *Server) ListTokens() []TokenRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]TokenRecord, 0, len(s.tokens))
	for _, st := range s.tokens {
		out = append(out, st.record)
	}
	slices.SortFunc(out, func(a, b TokenRecord) int {
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// RevokeToken deletes token id immediately.
func (s *Server) RevokeToken(id string) bool {
	s.mu.Lock()
	st, ok := s.tokens[id]
	if ok {
		delete(s.tokens, id)
	}
	s.mu.Unlock()
	if ok {
		s.emitAudit(AuditEvent{Action: "revoke_token", TokenID: st.record.ID, Label: st.record.Label, Scope: st.record.Scope, Outcome: "ok"})
	}
	return ok
}

func (s *Server) authenticate(authHeader string) (TokenRecord, bool) {
	scheme, rest, ok := strings.Cut(strings.TrimSpace(authHeader), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return TokenRecord{}, false
	}
	tok := strings.TrimSpace(rest)
	if tok == "" {
		return TokenRecord{}, false
	}
	sum := sha256.Sum256([]byte(tok))
	s.mu.RLock()
	defer s.mu.RUnlock()
	var (
		matched TokenRecord
		found   bool
	)
	for _, st := range s.tokens {
		if subtle.ConstantTimeCompare(st.hash[:], sum[:]) == 1 {
			matched = st.record
			found = true
		}
	}
	return matched, found
}

func (s *Server) checkOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	norm := strings.ToLower(u.Scheme + "://" + u.Host)
	s.mu.RLock()
	allowed := s.allowedOrigins[norm]
	s.mu.RUnlock()
	return allowed
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

var jsonNull = json.RawMessage("null")

// ServeHTTP handles POST /mcp JSON-RPC 2.0 requests.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if !s.Enabled() {
		http.Error(w, "mcp server is disabled", http.StatusNotFound)
		return
	}
	if !s.checkOrigin(r) {
		s.emitAudit(AuditEvent{Action: "origin_check", Outcome: "forbidden"})
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if ct := r.Header.Get("Content-Type"); ct != "" {
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil || mediaType != "application/json" {
			http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
			return
		}
	}
	caller, ok := s.authenticate(r.Header.Get("Authorization"))
	if !ok {
		s.emitAudit(AuditEvent{Action: "auth", Outcome: "unauthorized"})
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s-mcp"`, strings.ToLower(brand.Name)))
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	defer func() { _ = r.Body.Close() }()
	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		writeRPCError(w, jsonNull, -32700, "parse error")
		return
	}

	trimmed := bytes.TrimSpace(rawBody)
	if len(trimmed) == 0 {
		writeRPCError(w, jsonNull, -32700, "parse error")
		return
	}
	if trimmed[0] == '[' {
		writeRPCError(w, jsonNull, -32600, "batch requests are not supported")
		return
	}

	var req rpcRequest
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(&req); err != nil {
		writeRPCError(w, jsonNull, -32700, "parse error")
		return
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		writeRPCError(w, jsonNull, -32700, "parse error")
		return
	}

	if req.JSONRPC != "2.0" || strings.TrimSpace(req.Method) == "" {
		writeRPCError(w, jsonNull, -32600, "invalid JSON-RPC 2.0 request")
		return
	}

	// JSON-RPC 2.0: absence of "id" means a notification (HTTP 202, no body).
	if len(bytes.TrimSpace(req.ID)) == 0 {
		if strings.HasPrefix(req.Method, "notifications/") {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		// Never silently execute non-notification RPC methods without an id.
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if !isValidRPCID(req.ID) {
		writeRPCError(w, jsonNull, -32600, "invalid request id")
		return
	}

	switch req.Method {
	case "initialize":
		writeRPCResult(w, req.ID, map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": brand.Name, "version": brand.Version()},
		})
	case "ping":
		writeRPCResult(w, req.ID, map[string]any{})
	case "tools/list":
		writeRPCResult(w, req.ID, map[string]any{"tools": s.visibleTools(caller.Scope)})
	case "tools/call":
		s.handleToolCall(r.Context(), w, caller, req)
	default:
		writeRPCError(w, req.ID, -32601, "method not found")
	}
}

func isValidRPCID(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	if bytes.Equal(trimmed, jsonNull) {
		return true
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		return true
	}
	var num json.Number
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&num); err == nil {
		if _, err := num.Float64(); err == nil {
			return trimmed[0] != '"'
		}
	}
	return false
}

func (s *Server) visibleTools(scope string) []map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	callerRank := scopeRank(scope)
	names := make([]string, 0, len(s.tools))
	for name, t := range s.tools {
		if scopeRank(t.MinScope) <= callerRank {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	out := make([]map[string]any, 0, len(names))
	for _, name := range names {
		t := s.tools[name]
		out = append(out, map[string]any{
			"name":        t.Name,
			"description": t.Description,
			"inputSchema": t.InputSchema,
		})
	}
	return out
}

func (s *Server) handleToolCall(ctx context.Context, w http.ResponseWriter, caller TokenRecord, req rpcRequest) {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil || strings.TrimSpace(params.Name) == "" {
		writeRPCError(w, req.ID, -32602, "invalid tool call params")
		return
	}
	if IsForbidden(params.Name) {
		s.emitAudit(AuditEvent{Action: "tools/call", TokenID: caller.ID, Label: caller.Label, Scope: caller.Scope, Tool: params.Name, Outcome: "forbidden"})
		writeRPCError(w, req.ID, -32602, "action is forbidden on MCP")
		return
	}

	args := bytes.TrimSpace(params.Arguments)
	if len(args) == 0 || bytes.Equal(args, jsonNull) {
		args = json.RawMessage("{}")
	} else {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(args, &obj); err != nil || obj == nil {
			writeRPCError(w, req.ID, -32602, "tool arguments must be a JSON object")
			return
		}
	}

	s.mu.RLock()
	tool, ok := s.tools[params.Name]
	timeout := s.toolTimeout
	s.mu.RUnlock()
	if !ok {
		writeRPCError(w, req.ID, -32602, "unknown tool")
		return
	}
	if scopeRank(caller.Scope) < scopeRank(tool.MinScope) {
		s.emitAudit(AuditEvent{Action: "tools/call", TokenID: caller.ID, Label: caller.Label, Scope: caller.Scope, Tool: tool.Name, Outcome: "insufficient_scope"})
		writeRPCError(w, req.ID, -32003, "insufficient token scope")
		return
	}

	callCtx := context.WithValue(ctx, callerCtxKey{}, caller)
	if timeout > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(callCtx, timeout)
		defer cancel()
	}

	res, panicked, err := invokeToolSafely(callCtx, tool.Handler, args)
	if panicked {
		s.emitAudit(AuditEvent{Action: "tools/call", TokenID: caller.ID, Label: caller.Label, Scope: caller.Scope, Tool: tool.Name, Outcome: "panic"})
		writeRPCError(w, req.ID, -32603, "internal error")
		return
	}
	if err != nil {
		msg := "internal_error"
		var te *ToolError
		if errors.As(err, &te) {
			msg = te.Error()
		} else {
			slog.Error("mcp tool error", "tool", tool.Name, "token_id", caller.ID, "error", err)
		}
		s.emitAudit(AuditEvent{Action: "tools/call", TokenID: caller.ID, Label: caller.Label, Scope: caller.Scope, Tool: tool.Name, Outcome: "error"})
		writeRPCResult(w, req.ID, map[string]any{
			"isError": true,
			"content": []map[string]any{{"type": "text", "text": msg}},
		})
		return
	}
	encoded, err := json.Marshal(res)
	if err != nil || len(encoded) > maxResultBytes {
		s.emitAudit(AuditEvent{Action: "tools/call", TokenID: caller.ID, Label: caller.Label, Scope: caller.Scope, Tool: tool.Name, Outcome: "encode_error"})
		writeRPCError(w, req.ID, -32603, "failed to encode tool result")
		return
	}
	s.emitAudit(AuditEvent{Action: "tools/call", TokenID: caller.ID, Label: caller.Label, Scope: caller.Scope, Tool: tool.Name, Outcome: "ok"})
	writeRPCResult(w, req.ID, map[string]any{
		"content": []map[string]any{{"type": "text", "text": string(encoded)}},
	})
}

func invokeToolSafely(ctx context.Context, handler func(context.Context, json.RawMessage) (any, error), args json.RawMessage) (res any, panicked bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("mcp tool panicked", "panic", r)
			panicked = true
		}
	}()
	res, err = handler(ctx, args)
	return res, false, err
}

func scopeRank(scope string) int {
	switch scope {
	case ScopeRead:
		return 1
	case ScopeOperate:
		return 2
	case ScopeAdmin:
		return 3
	default:
		return -1
	}
}

func writeRPCResult(w http.ResponseWriter, id json.RawMessage, result any) {
	raw, err := json.Marshal(result)
	if err != nil {
		writeRPCError(w, id, -32603, "internal error")
		return
	}
	writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: id, Result: raw})
}

func writeRPCError(w http.ResponseWriter, id json.RawMessage, code int, msg string) {
	if len(bytes.TrimSpace(id)) == 0 {
		id = jsonNull
	}
	writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg}})
}

func writeRPC(w http.ResponseWriter, resp rpcResponse) {
	if len(bytes.TrimSpace(resp.ID)) == 0 {
		resp.ID = jsonNull
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}
