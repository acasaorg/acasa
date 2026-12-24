// Package gateway routes HTTP and WebSocket traffic to installed apps through
// one door, enforces per-app member access control, gates and drains traffic
// during quiesced app updates so only the internal health check can reach an
// updating app, and validates/strips remote-access provider headers and acasa
// session cookies.
// docs/architecture/apps.md, docs/architecture/app-updates.md, and
// docs/architecture/network-identity.md explain the rules.
package gateway

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Internal wire headers used between remote-access provider plugins, acasad's
// update health checker, and the gateway. Every X-Acasa-* header is ALWAYS
// stripped before forwarding to Authorizer or any app container, and stripped
// from app responses.
const (
	HeaderProvider      = "X-Acasa-Provider"
	HeaderGatewayToken  = "X-Acasa-Gateway-Token" //nolint:gosec // HTTP header name, not a credential
	HeaderPeerRef       = "X-Acasa-Peer-Ref"
	HeaderPublicationID = "X-Acasa-Publication-Id"
	HeaderHealthCheck   = "X-Acasa-Health-Check"
)

// Sentinel errors returned by Authorizer and Gateway registration/maintenance.
var (
	ErrUnauthenticated      = errors.New("authentication required")
	ErrForbidden            = errors.New("access to app is forbidden")
	ErrInvalidAppID         = errors.New("invalid app id")
	ErrInvalidTarget        = errors.New("app target must be loopback HTTP or a Unix socket")
	ErrAlreadyInMaintenance = errors.New("app is already in maintenance mode")
)

var (
	appIDRe          = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	acasaCookieNames = map[string]bool{
		"acasa_session":        true,
		"__host-acasa_session": true,
	}
)

const minProviderTokenLen = 16

// AppRoute defines a registered backend app reachable through the gateway.
// Authentication is required by default (fail closed); set AllowPublic only for
// apps explicitly configured without acasa sign-in.
type AppRoute struct {
	AppID       string
	TargetURL   string // http://127.0.0.1:<port>, http://[::1]:<port>, or unix:///path/to.sock
	AllowPublic bool   // default false (fail closed: authentication required)
	StripPrefix bool   // strip /apps/<appID> before forwarding to the app
}

// VerifiedPeer describes a remote-access caller reference that passed
// constant-time provider gateway token verification and trusted-transport checks.
type VerifiedPeer struct {
	ProviderID    string
	PublicationID string
	PeerRef       string // passed unchanged from the provider request
}

// Principal describes the authenticated account authorized to reach an app.
type Principal struct {
	AccountID string
	Role      string
}

// Authorizer decides whether the caller may reach appID. Returning
// ErrUnauthenticated yields 401 ("signed_out"); ErrForbidden yields 403.
type Authorizer interface {
	AuthorizeApp(ctx context.Context, r *http.Request, appID string, peer *VerifiedPeer) (Principal, error)
}

type registeredApp struct {
	route            AppRoute
	proxy            *httputil.ReverseProxy
	transport        *http.Transport
	maintenanceToken string // non-empty while quiesced update / health check is running
	reqCtx           context.Context
	reqCancel        context.CancelFunc
	inflight         sync.WaitGroup
}

type providerEntry struct {
	token           string
	rejectForwarded bool
}

// Options configures Gateway security boundaries.
type Options struct {
	Authorizer Authorizer
	// TrustedProviderID returns the provider ID bound to r's listener/connection
	// (e.g. from the provider's dedicated Unix socket). When nil or returning
	// false, provider identity headers are never trusted (fail closed).
	TrustedProviderID func(r *http.Request) (providerID string, ok bool)
	// IsLocalHealthProbe reports whether r originated locally and may present
	// HeaderHealthCheck during maintenance. When nil, defaults to loopback
	// RemoteAddr (or Unix socket "@"/empty).
	IsLocalHealthProbe func(r *http.Request) bool
}

// Gateway is the single HTTP reverse-proxy entry point for installed apps.
type Gateway struct {
	auth               Authorizer
	trustedProviderID  func(*http.Request) (string, bool)
	isLocalHealthProbe func(*http.Request) bool

	mu        sync.RWMutex
	apps      map[string]*registeredApp
	providers map[string]providerEntry
}

// New creates a Gateway with the given Options.
func New(opts Options) *Gateway {
	localProbe := opts.IsLocalHealthProbe
	if localProbe == nil {
		localProbe = defaultLocalHealthProbe
	}
	return &Gateway{
		auth:               opts.Authorizer,
		trustedProviderID:  opts.TrustedProviderID,
		isLocalHealthProbe: localProbe,
		apps:               map[string]*registeredApp{},
		providers:          map[string]providerEntry{},
	}
}

// RegisterApp validates route (refusing non-loopback network targets) and makes
// the app reachable at /apps/<appID>/.
func (g *Gateway) RegisterApp(route AppRoute) error {
	if !appIDRe.MatchString(route.AppID) {
		return fmt.Errorf("%w: %q", ErrInvalidAppID, route.AppID)
	}
	target, transport, err := buildTargetTransport(route.TargetURL)
	if err != nil {
		return err
	}

	prefix := "/apps/" + route.AppID
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			inHost := pr.In.Host
			pr.SetURL(target)
			// Preserve incoming Host so apps validating Host/Origin (Nextcloud, Home Assistant) work.
			if inHost != "" {
				pr.Out.Host = inHost
			}
			// Strip spoofable forwarding headers before SetXForwarded.
			stripSpoofableForwardHeaders(pr.Out.Header)
			pr.SetXForwarded()
			// Strip every X-Acasa-* header and acasa session cookies so neither
			// provider tokens nor session secrets ever reach app containers.
			stripAcasaHeaders(pr.Out.Header)
			stripAcasaSessionCookies(pr.Out.Header)
			if route.StripPrefix {
				stripped := strings.TrimPrefix(pr.In.URL.Path, prefix)
				if stripped == "" {
					stripped = "/"
				}
				pr.Out.URL.Path = stripped
				if pr.In.URL.RawPath != "" {
					if rawStripped, ok := strings.CutPrefix(pr.In.URL.RawPath, prefix); ok {
						if rawStripped == "" {
							rawStripped = "/"
						}
						pr.Out.URL.RawPath = rawStripped
					} else {
						pr.Out.URL.RawPath = ""
					}
				}
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			stripAcasaHeaders(resp.Header)
			delete(resp.Header, "Alt-Svc")
			stripAcasaSetCookies(resp.Header)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				return
			}
			slog.Warn("gateway proxy error", "app", route.AppID, "error", err)
			writeJSONError(w, http.StatusBadGateway, "app_unreachable", nil)
		},
	}

	g.mu.Lock()
	var oldTransport *http.Transport
	var prevMaint string
	if existing, ok := g.apps[route.AppID]; ok {
		prevMaint = existing.maintenanceToken
		oldTransport = existing.transport
	}
	reqCtx, reqCancel := context.WithCancel(context.Background())
	g.apps[route.AppID] = &registeredApp{
		route:            route,
		proxy:            proxy,
		transport:        transport,
		maintenanceToken: prevMaint,
		reqCtx:           reqCtx,
		reqCancel:        reqCancel,
	}
	g.mu.Unlock()

	if oldTransport != nil {
		oldTransport.CloseIdleConnections()
	}
	return nil
}

// UnregisterApp removes appID from the gateway, cancels any active proxy
// requests, and closes idle backend connections.
func (g *Gateway) UnregisterApp(appID string) {
	g.mu.Lock()
	existing, ok := g.apps[appID]
	if ok {
		delete(g.apps, appID)
	}
	g.mu.Unlock()

	if ok {
		existing.reqCancel()
		existing.transport.CloseIdleConnections()
	}
}

// EnterMaintenance closes the gateway door for appID during a quiesced update,
// cancels all active normal requests/WebSockets, waits for them to drain (or
// ctx to expire), and returns a fresh single-update health-check token.
// Refuses double-entry with ErrAlreadyInMaintenance.
func (g *Gateway) EnterMaintenance(ctx context.Context, appID string) (string, error) {
	g.mu.Lock()
	app, ok := g.apps[appID]
	if !ok {
		g.mu.Unlock()
		return "", fmt.Errorf("app %q is not registered", appID)
	}
	if app.maintenanceToken != "" {
		g.mu.Unlock()
		return "", ErrAlreadyInMaintenance
	}
	token := rand.Text()
	app.maintenanceToken = token
	cancelActive := app.reqCancel
	g.mu.Unlock()

	// Cancel in-flight normal requests/WebSockets and wait for them to finish so
	// zero user writes can slip through during quiesced update verification.
	cancelActive()

	drained := make(chan struct{})
	go func() {
		app.inflight.Wait()
		close(drained)
	}()
	select {
	case <-drained:
		return token, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// ExitMaintenance re-opens appID to authorized traffic after an update check
// passes or a rollback finishes.
func (g *Gateway) ExitMaintenance(appID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if app, ok := g.apps[appID]; ok {
		app.maintenanceToken = ""
		app.reqCtx, app.reqCancel = context.WithCancel(context.Background())
	}
}

// SetProviderToken registers or rotates the in-memory gateway secret token for
// a remote-access provider plugin (see SetGatewayToken in remote-access.md).
func (g *Gateway) SetProviderToken(providerID, token string, rejectForwarded bool) error {
	providerID = strings.TrimSpace(providerID)
	if providerID == "" || len(token) < minProviderTokenLen || strings.TrimSpace(token) != token {
		return errors.New("provider id and high-entropy token (at least 16 chars) are required")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.providers[providerID] = providerEntry{token: token, rejectForwarded: rejectForwarded}
	return nil
}

// RevokeProvider immediately invalidates providerID's gateway token.
func (g *Gateway) RevokeProvider(providerID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.providers, providerID)
}

// ExtractPeer validates remote-access provider headers on r. It fails closed
// (returns nil) if the connection is not bound to a trusted provider listener,
// any identity header is duplicated, the provider token is wrong, or untrusted
// forwarding headers are present when rejectForwarded is enabled.
func (g *Gateway) ExtractPeer(r *http.Request) *VerifiedPeer {
	if g.trustedProviderID == nil {
		return nil
	}
	boundProvider, ok := g.trustedProviderID(r)
	if !ok || boundProvider == "" {
		return nil
	}
	if claimed, present, dup := singleHeaderValue(r.Header, HeaderProvider); dup || (present && claimed != boundProvider) {
		return nil
	}
	token, hasTok, dupTok := singleHeaderValue(r.Header, HeaderGatewayToken)
	peerRef, hasRef, dupRef := singleHeaderValue(r.Header, HeaderPeerRef)
	pubID, _, dupPub := singleHeaderValue(r.Header, HeaderPublicationID)
	if !hasTok || dupTok || !hasRef || dupRef || dupPub || token == "" || peerRef == "" {
		return nil
	}

	g.mu.RLock()
	entry, ok := g.providers[boundProvider]
	g.mu.RUnlock()
	if !ok {
		return nil
	}
	if subtle.ConstantTimeCompare([]byte(entry.token), []byte(token)) != 1 {
		return nil
	}
	// Per docs/architecture/network-identity.md: any request that already carries
	// forwarding headers gets no network identity (prevents subnet-router/relay spoofing).
	if entry.rejectForwarded && hasForwardingHeaders(r.Header) {
		return nil
	}
	return &VerifiedPeer{
		ProviderID:    boundProvider,
		PublicationID: pubID,
		PeerRef:       peerRef, // unchanged from request per remote-access-contract.md
	}
}

// ServeHTTP routes requests under /apps/<appID>[/...].
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if hasPathTraversal(r.URL.Path) || (r.URL.RawPath != "" && hasPathTraversal(r.URL.RawPath)) {
		writeJSONError(w, http.StatusBadRequest, "invalid_path", nil)
		return
	}
	appID, exactBase, ok := extractAppID(r.URL.Path)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "app_not_found", nil)
		return
	}
	// Reject percent-encoded prefix evasion (e.g. /%61pps/immich).
	if r.URL.RawPath != "" && !strings.HasPrefix(r.URL.RawPath, "/apps/"+appID) {
		writeJSONError(w, http.StatusBadRequest, "invalid_path", nil)
		return
	}

	// Snapshot route and check maintenance status under lock.
	g.mu.RLock()
	app, exists := g.apps[appID]
	if !exists {
		g.mu.RUnlock()
		writeJSONError(w, http.StatusNotFound, "app_not_found", nil)
		return
	}
	maintToken := app.maintenanceToken
	route := app.route
	proxy := app.proxy
	g.mu.RUnlock()

	// Quiesced-update gate: while updating, block ALL traffic except a local
	// health-check probe carrying the exact per-update token.
	if maintToken != "" {
		probe, hasProbe, dupProbe := singleHeaderValue(r.Header, HeaderHealthCheck)
		if !g.isLocalHealthProbe(r) || !hasProbe || dupProbe || subtle.ConstantTimeCompare([]byte(probe), []byte(maintToken)) != 1 {
			w.Header().Set("Retry-After", "5")
			writeJSONError(w, http.StatusServiceUnavailable, "app_updating", map[string]any{"retry_after_seconds": 5})
			return
		}
		proxy.ServeHTTP(w, r)
		return
	}

	// Redirect exact /apps/<appID> -> /apps/<appID>/ so relative browser links
	// stay scoped to the app instead of resolving against /apps/.
	if exactBase {
		target := "/apps/" + appID + "/"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusPermanentRedirect) //nolint:gosec // relative same-origin redirect to validated appID
		return
	}

	var peer *VerifiedPeer
	if !route.AllowPublic {
		peer = g.ExtractPeer(r)
	}
	// Strip every X-Acasa-* header before passing r to Authorizer so forged or
	// secret provider headers can never leak or be trusted accidentally.
	cleanReq := r.Clone(r.Context())
	stripAcasaHeaders(cleanReq.Header)

	if !route.AllowPublic {
		if g.auth == nil {
			writeJSONError(w, http.StatusUnauthorized, "signed_out", nil)
			return
		}
		if _, err := g.auth.AuthorizeApp(cleanReq.Context(), cleanReq, appID, peer); err != nil {
			switch {
			case errors.Is(err, ErrUnauthenticated):
				writeJSONError(w, http.StatusUnauthorized, "signed_out", nil)
			case errors.Is(err, ErrForbidden):
				writeJSONError(w, http.StatusForbidden, "forbidden", nil)
			default:
				writeJSONError(w, http.StatusInternalServerError, "internal_error", nil)
			}
			return
		}
	}

	// Re-check maintenance under lock and register in-flight request BEFORE
	// proxying so EnterMaintenance can never race with an authorized request.
	g.mu.RLock()
	curApp, stillExists := g.apps[appID]
	if !stillExists || curApp != app {
		g.mu.RUnlock()
		writeJSONError(w, http.StatusNotFound, "app_not_found", nil)
		return
	}
	if curApp.maintenanceToken != "" {
		g.mu.RUnlock()
		w.Header().Set("Retry-After", "5")
		writeJSONError(w, http.StatusServiceUnavailable, "app_updating", map[string]any{"retry_after_seconds": 5})
		return
	}
	appCtx := curApp.reqCtx
	curApp.inflight.Add(1)
	g.mu.RUnlock()
	defer curApp.inflight.Done()

	// Cancel proxy request immediately if either the client disconnects OR
	// EnterMaintenance cancels appCtx.
	proxyCtx, cancelProxy := context.WithCancel(cleanReq.Context())
	stopWatch := context.AfterFunc(appCtx, cancelProxy)
	defer func() {
		stopWatch()
		cancelProxy()
	}()

	proxy.ServeHTTP(w, cleanReq.WithContext(proxyCtx))
}

func extractAppID(p string) (id string, exactBase bool, ok bool) {
	rest, hasPrefix := strings.CutPrefix(p, "/apps/")
	if !hasPrefix || rest == "" {
		return "", false, false
	}
	id, after, hasSlash := strings.Cut(rest, "/")
	if !appIDRe.MatchString(id) {
		return "", false, false
	}
	if !hasSlash {
		return id, true, true
	}
	// Reject double slashes immediately after prefix such as /apps/immich//evil.com.
	if strings.HasPrefix(after, "/") {
		return "", false, false
	}
	return id, false, true
}

func hasPathTraversal(p string) bool {
	for seg := range strings.SplitSeq(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return path.Clean("/"+p) == "/.."
}

func buildTargetTransport(raw string) (*url.URL, *http.Transport, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrInvalidTarget, err)
	}
	switch u.Scheme {
	case "unix":
		if u.User != nil || u.Host != "" || u.RawQuery != "" || u.Fragment != "" {
			return nil, nil, fmt.Errorf("%w: unix target must have empty host, user, query, and fragment", ErrInvalidTarget)
		}
		sockPath := u.Path
		if sockPath == "" || sockPath == "/" || !filepath.IsAbs(sockPath) || filepath.Clean(sockPath) != sockPath || strings.ContainsAny(sockPath, "\r\n\x00") {
			return nil, nil, fmt.Errorf("%w: invalid unix socket path", ErrInvalidTarget)
		}
		dialer := &net.Dialer{Timeout: 5 * time.Second}
		tr := &http.Transport{
			MaxIdleConns:          64,
			MaxIdleConnsPerHost:   32,
			IdleConnTimeout:       60 * time.Second,
			ExpectContinueTimeout: 2 * time.Second,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", sockPath)
			},
		}
		return &url.URL{Scheme: "http", Host: "app.unix"}, tr, nil
	case "http":
		if u.User != nil || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			return nil, nil, fmt.Errorf("%w: invalid loopback http target", ErrInvalidTarget)
		}
		addr, err := netip.ParseAddr(u.Hostname())
		if err != nil || addr.Zone() != "" || !addr.Unmap().IsLoopback() {
			return nil, nil, fmt.Errorf("%w: target host %q is not loopback", ErrInvalidTarget, u.Hostname())
		}
		portStr := u.Port()
		portNum, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil || portNum == 0 || strconv.FormatUint(portNum, 10) != portStr {
			return nil, nil, fmt.Errorf("%w: explicit valid port (1..65535) required", ErrInvalidTarget)
		}
		canonHost := net.JoinHostPort(addr.Unmap().String(), portStr)
		tr := &http.Transport{
			MaxIdleConns:          64,
			MaxIdleConnsPerHost:   32,
			IdleConnTimeout:       60 * time.Second,
			ExpectContinueTimeout: 2 * time.Second,
			DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		}
		return &url.URL{Scheme: "http", Host: canonHost}, tr, nil
	default:
		return nil, nil, fmt.Errorf("%w: unsupported scheme %q", ErrInvalidTarget, u.Scheme)
	}
}

func defaultLocalHealthProbe(r *http.Request) bool {
	if r.RemoteAddr == "" || r.RemoteAddr == "@" {
		return true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Unmap().IsLoopback()
}

func singleHeaderValue(h http.Header, name string) (val string, present bool, duplicate bool) {
	lowerTarget := strings.ToLower(name)
	count := 0
	for k, vals := range h {
		if strings.ToLower(k) == lowerTarget {
			for _, v := range vals {
				count++
				if count == 1 {
					val = v
				}
			}
		}
	}
	return val, count > 0, count > 1
}

func stripAcasaHeaders(h http.Header) {
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), "x-acasa-") {
			delete(h, k)
		}
	}
}

func stripSpoofableForwardHeaders(h http.Header) {
	for k := range h {
		lk := strings.ToLower(k)
		if lk == "x-real-ip" || lk == "via" || lk == "forwarded" ||
			lk == "x-original-url" || lk == "x-rewrite-url" ||
			lk == "true-client-ip" || lk == "cf-connecting-ip" ||
			lk == "x-forwarded" || strings.HasPrefix(lk, "x-forwarded-") {
			delete(h, k)
		}
	}
}

func hasForwardingHeaders(h http.Header) bool {
	for k, vals := range h {
		if len(vals) == 0 {
			continue
		}
		lk := strings.ToLower(k)
		if lk == "forwarded" || lk == "x-real-ip" || lk == "via" ||
			lk == "x-forwarded" || lk == "true-client-ip" || lk == "cf-connecting-ip" ||
			strings.HasPrefix(lk, "x-forwarded-") {
			return true
		}
	}
	return false
}

func stripAcasaSessionCookies(h http.Header) {
	cookieHeaders := h.Values("Cookie")
	if len(cookieHeaders) == 0 {
		return
	}
	var kept []string
	for _, raw := range cookieHeaders {
		for part := range strings.SplitSeq(raw, ";") {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" {
				continue
			}
			name, _, _ := strings.Cut(trimmed, "=")
			if acasaCookieNames[strings.ToLower(strings.TrimSpace(name))] {
				continue
			}
			kept = append(kept, trimmed)
		}
	}
	delete(h, "Cookie")
	if len(kept) > 0 {
		h.Set("Cookie", strings.Join(kept, "; "))
	}
}

func stripAcasaSetCookies(h http.Header) {
	setCookies := h.Values("Set-Cookie")
	if len(setCookies) == 0 {
		return
	}
	var kept []string
	for _, raw := range setCookies {
		first, _, _ := strings.Cut(raw, ";")
		name, _, _ := strings.Cut(first, "=")
		if acasaCookieNames[strings.ToLower(strings.TrimSpace(name))] {
			continue
		}
		kept = append(kept, raw)
	}
	delete(h, "Set-Cookie")
	for _, c := range kept {
		h.Add("Set-Cookie", c)
	}
}

func writeJSONError(w http.ResponseWriter, status int, code string, extra map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	body := map[string]any{"code": code}
	for k, v := range extra {
		body[k] = v
	}
	_ = json.NewEncoder(w).Encode(body)
}
