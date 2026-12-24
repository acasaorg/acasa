package gateway

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGatewayAuthCookieIsolationHeadersAndMaintenanceDrain(t *testing.T) {
	t.Parallel()

	var (
		mu             sync.Mutex
		lastPath       string
		lastCookie     string
		lastRealIP     string
		leakedAcasa    bool
		slowStarted    = make(chan struct{})
		slowCanceled   = make(chan struct{})
		blockSlowRoute atomic.Bool
	)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow-upload" && blockSlowRoute.Load() {
			close(slowStarted)
			<-r.Context().Done()
			close(slowCanceled)
			return
		}
		mu.Lock()
		lastPath = r.URL.Path
		lastCookie = r.Header.Get("Cookie")
		lastRealIP = r.Header.Get("X-Real-IP")
		leakedAcasa = false
		for k := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "x-acasa-") {
				leakedAcasa = true
			}
		}
		mu.Unlock()
		// Backend tries to inject X-Acasa-*, Alt-Svc, and hijack acasa_session cookie.
		w.Header().Set("X-Acasa-Evil", "1")
		w.Header().Set("Alt-Svc", `h3=":443"`)
		w.Header().Add("Set-Cookie", "acasa_session=hijacked; Path=/")
		w.Header().Add("Set-Cookie", "app_pref=dark; Path=/apps/immich")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "hello-from-immich")
	}))
	t.Cleanup(backend.Close)

	providerToken := rand.Text()
	auth := &fakeAuthorizer{
		allowed: map[string]map[string]bool{
			"alice": {"immich": true},
			"bob":   {},
		},
	}

	var trusted atomic.Bool
	trusted.Store(true)
	gw := New(Options{
		Authorizer: auth,
		TrustedProviderID: func(*http.Request) (string, bool) {
			if trusted.Load() {
				return "tailscale", true
			}
			return "", false
		},
	})

	// Reject bad targets & app IDs.
	for _, bad := range []AppRoute{
		{AppID: "bad", TargetURL: "http://192.168.1.10:8080"},
		{AppID: "bad", TargetURL: "http://127.0.0.1:00"},
		{AppID: "bad", TargetURL: "http://127.0.0.1:99999"},
		{AppID: "bad", TargetURL: "http://[::1%25eth0]:8080"},
		{AppID: "bad", TargetURL: "http://127.0.0.1:8080/subpath"},
		{AppID: "bad", TargetURL: "unix://evil/var/run/docker.sock"},
		{AppID: "bad", TargetURL: "unix:///"},
		{AppID: "BAD_ID", TargetURL: backend.URL},
	} {
		if err := gw.RegisterApp(bad); err == nil {
			t.Errorf("expected RegisterApp(%+v) to fail", bad)
		}
	}

	// Default AppRoute has AllowPublic=false (fail closed!).
	if err := gw.RegisterApp(AppRoute{AppID: "immich", TargetURL: backend.URL, StripPrefix: true}); err != nil {
		t.Fatalf("RegisterApp: %v", err)
	}
	if err := gw.SetProviderToken("tailscale", providerToken, true); err != nil {
		t.Fatal(err)
	}

	// 1. Exact /apps/immich redirects to /apps/immich/ preserving query string.
	rr := doReq(t, gw, "/apps/immich?tab=1", nil)
	if rr.Code != http.StatusPermanentRedirect || rr.Header().Get("Location") != "/apps/immich/?tab=1" {
		t.Fatalf("exact base redirect = %d loc=%q", rr.Code, rr.Header().Get("Location"))
	}

	// 2. Path traversal and double-slash rejected.
	if rr := doReq(t, gw, "/apps/immich/../other", nil); rr.Code != http.StatusBadRequest {
		t.Fatalf("traversal status = %d, want 400", rr.Code)
	}
	if rr := doReq(t, gw, "/apps/immich//evil.com", nil); rr.Code != http.StatusNotFound {
		t.Fatalf("double slash status = %d, want 404", rr.Code)
	}

	// 3. Unauthenticated request -> 401 with code "signed_out" (per api-contract.md).
	rr = doReq(t, gw, "/apps/immich/albums", nil)
	if rr.Code != http.StatusUnauthorized || !strings.Contains(rr.Body.String(), `"signed_out"`) {
		t.Fatalf("unauthenticated = %d %s, want 401 signed_out", rr.Code, rr.Body.String())
	}

	// 4. Unauthorized member -> 403.
	rr = doReq(t, gw, "/apps/immich/albums", map[string]string{"X-Test-User": "bob"})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("unauthorized member status = %d, want 403", rr.Code)
	}

	// 5. Authorized request: acasa_session cookie, X-Acasa-*, and X-Real-IP stripped;
	//    response strips X-Acasa-Evil, Alt-Svc, and Set-Cookie: acasa_session while keeping app_pref!
	rr = doReq(t, gw, "/apps/immich/albums", map[string]string{
		"X-Test-User":        "alice",
		"Cookie":             "acasa_session=secret123; __Host-acasa_session=secret456; app_sid=keepme",
		HeaderProvider:       "tailscale",
		HeaderGatewayToken:   providerToken,
		HeaderPeerRef:        "peer-maria",
		HeaderPublicationID:  "pub-1",
		"X-Acasa-Spoof-Role": "admin",
	})
	if rr.Code != http.StatusOK || rr.Body.String() != "hello-from-immich" {
		t.Fatalf("authorized request = %d %q", rr.Code, rr.Body.String())
	}
	mu.Lock()
	gotPath, gotCookie, gotRealIP, gotLeak := lastPath, lastCookie, lastRealIP, leakedAcasa
	mu.Unlock()
	if gotPath != "/albums" || gotLeak || gotRealIP != "" || strings.Contains(gotCookie, "acasa_session") || !strings.Contains(gotCookie, "app_sid=keepme") {
		t.Errorf("backend saw path=%q cookie=%q realIP=%q leakedAcasa=%v", gotPath, gotCookie, gotRealIP, gotLeak)
	}
	if rr.Header().Get("X-Acasa-Evil") != "" || rr.Header().Get("Alt-Svc") != "" {
		t.Errorf("response headers leaked: X-Acasa-Evil=%q Alt-Svc=%q", rr.Header().Get("X-Acasa-Evil"), rr.Header().Get("Alt-Svc"))
	}
	setCookies := strings.Join(rr.Header().Values("Set-Cookie"), "; ")
	if strings.Contains(setCookies, "acasa_session") || !strings.Contains(setCookies, "app_pref=dark") {
		t.Errorf("unexpected response Set-Cookie: %q", setCookies)
	}
	if auth.sawAcasaHeader() {
		t.Error("X-Acasa-* headers should be stripped before Authorizer")
	}
	if peer := auth.getLastPeer(); peer == nil || peer.ProviderID != "tailscale" || peer.PeerRef != "peer-maria" || peer.PublicationID != "pub-1" {
		t.Errorf("unexpected verified peer: %+v", peer)
	}

	// 6. Empty-first X-Forwarded-For bypass attempt MUST still drop network identity!
	reqBypass := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://acasa.local/apps/immich/albums", nil)
	reqBypass.Header.Set("X-Test-User", "alice")
	reqBypass.Header.Set(HeaderProvider, "tailscale")
	reqBypass.Header.Set(HeaderGatewayToken, providerToken)
	reqBypass.Header.Set(HeaderPeerRef, "peer-maria")
	reqBypass.Header.Add("X-Forwarded-For", "")
	reqBypass.Header.Add("X-Forwarded-For", "203.0.113.5")
	gw.ServeHTTP(httptest.NewRecorder(), reqBypass)
	if auth.getLastPeer() != nil {
		t.Errorf("empty-first X-Forwarded-For bypassed relay check: %+v", auth.getLastPeer())
	}

	// 7. Duplicate HeaderGatewayToken fails closed.
	reqDup := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://acasa.local/apps/immich/albums", nil)
	reqDup.Header.Set("X-Test-User", "alice")
	reqDup.Header.Add(HeaderGatewayToken, providerToken)
	reqDup.Header.Add(HeaderGatewayToken, "attacker")
	reqDup.Header.Set(HeaderPeerRef, "peer-maria")
	gw.ServeHTTP(httptest.NewRecorder(), reqDup)
	if auth.getLastPeer() != nil {
		t.Errorf("duplicate gateway token should fail closed: %+v", auth.getLastPeer())
	}

	// 8. EnterMaintenance cancels & drains in-flight upload before returning, refuses double-enter,
	//    and accepts health-check probes ONLY from local loopback with exact token.
	blockSlowRoute.Store(true)
	inFlightDone := make(chan struct{})
	go func() {
		defer close(inFlightDone)
		_ = doReq(t, gw, "/apps/immich/slow-upload", map[string]string{"X-Test-User": "alice"})
	}()
	<-slowStarted

	healthTok, err := gw.EnterMaintenance(t.Context(), "immich")
	if err != nil {
		t.Fatalf("EnterMaintenance: %v", err)
	}
	select {
	case <-slowCanceled:
	case <-time.After(time.Second):
		t.Fatal("in-flight upload was not canceled by EnterMaintenance")
	}
	<-inFlightDone
	blockSlowRoute.Store(false)

	if _, err := gw.EnterMaintenance(t.Context(), "immich"); !errors.Is(err, ErrAlreadyInMaintenance) {
		t.Fatalf("double EnterMaintenance err = %v, want ErrAlreadyInMaintenance", err)
	}
	rr = doReq(t, gw, "/apps/immich/albums", map[string]string{"X-Test-User": "alice"})
	if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), `"retry_after_seconds":5`) {
		t.Fatalf("during maintenance got %d %s", rr.Code, rr.Body.String())
	}
	// Remote client with health token is refused.
	remoteProbe := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://acasa.local/apps/immich/health", nil)
	remoteProbe.RemoteAddr = "198.51.100.10:44321"
	remoteProbe.Header.Set(HeaderHealthCheck, healthTok)
	remoteRR := httptest.NewRecorder()
	gw.ServeHTTP(remoteRR, remoteProbe)
	if remoteRR.Code != http.StatusServiceUnavailable {
		t.Fatalf("remote health probe got %d, want 503", remoteRR.Code)
	}
	// Local loopback probe with valid token succeeds and strips header.
	localProbe := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://acasa.local/apps/immich/health", nil)
	localProbe.RemoteAddr = "127.0.0.1:54321"
	localProbe.Header.Set(HeaderHealthCheck, healthTok)
	localRR := httptest.NewRecorder()
	gw.ServeHTTP(localRR, localProbe)
	if localRR.Code != http.StatusOK {
		t.Fatalf("local health probe got %d, want 200", localRR.Code)
	}

	gw.ExitMaintenance("immich")
	if rr := doReq(t, gw, "/apps/immich/albums", map[string]string{"X-Test-User": "alice"}); rr.Code != http.StatusOK {
		t.Fatalf("after ExitMaintenance got %d, want 200", rr.Code)
	}

	// 9. Unix socket backend with AllowPublic: true works cleanly.
	sockPath := filepath.Join(t.TempDir(), "app.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	unixSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "from-unix-socket")
	})}
	go func() { _ = unixSrv.Serve(ln) }()
	t.Cleanup(func() { _ = unixSrv.Close() })

	if err := gw.RegisterApp(AppRoute{AppID: "notes", TargetURL: "unix://" + sockPath, AllowPublic: true, StripPrefix: true}); err != nil {
		t.Fatalf("RegisterApp unix: %v", err)
	}
	rr = doReq(t, gw, "/apps/notes/", nil)
	if rr.Code != http.StatusOK || rr.Body.String() != "from-unix-socket" {
		t.Fatalf("unix backend = %d %q", rr.Code, rr.Body.String())
	}

	gw.UnregisterApp("notes")
	if rr := doReq(t, gw, "/apps/notes/", nil); rr.Code != http.StatusNotFound {
		t.Fatalf("after UnregisterApp got %d, want 404", rr.Code)
	}
}

func doReq(t *testing.T, h http.Handler, path string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://acasa.local"+path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

type fakeAuthorizer struct {
	mu       sync.Mutex
	allowed  map[string]map[string]bool
	lastPeer *VerifiedPeer
	sawAcasa bool
}

func (a *fakeAuthorizer) AuthorizeApp(_ context.Context, r *http.Request, appID string, peer *VerifiedPeer) (Principal, error) {
	a.mu.Lock()
	a.lastPeer = peer
	a.sawAcasa = false
	for k := range r.Header {
		if strings.HasPrefix(strings.ToLower(k), "x-acasa-") {
			a.sawAcasa = true
		}
	}
	a.mu.Unlock()
	user := r.Header.Get("X-Test-User")
	if user == "" {
		return Principal{}, ErrUnauthenticated
	}
	if !a.allowed[user][appID] {
		return Principal{}, ErrForbidden
	}
	return Principal{AccountID: user, Role: "member"}, nil
}

func (a *fakeAuthorizer) getLastPeer() *VerifiedPeer {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastPeer
}

func (a *fakeAuthorizer) sawAcasaHeader() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sawAcasa
}
