package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

type stubBackend struct {
	mu            sync.Mutex
	mainInfo      PeerInfo
	mainErr       error
	appErr        error
	appMgmtURL    string
	appPeers      map[string]string // pubID -> deviceName
	peerIdent     map[netip.Addr]RemotePeerIdentity
	disconnectCnt atomic.Int32
}

func newStubBackend() *stubBackend {
	return &stubBackend{
		mainInfo: PeerInfo{
			PubKey: "main-pubkey-v1",
			FQDN:   "acasa.netbird.internal.",
			IP:     "100.64.0.1",
		},
		appPeers:  make(map[string]string),
		peerIdent: make(map[netip.Addr]RemotePeerIdentity),
	}
}

func (s *stubBackend) ConnectMain(_ context.Context, mgmtURL, _, _ string) (PeerInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mainErr != nil {
		return PeerInfo{}, s.mainErr
	}
	info := s.mainInfo
	if info.ManagementURL == "" {
		info.ManagementURL = mgmtURL
	}
	return info, nil
}

func (s *stubBackend) DisconnectMain(context.Context) error {
	s.disconnectCnt.Add(1)
	return nil
}

func (s *stubBackend) StartAppPeer(_ context.Context, pubID, deviceName string, proto v1alpha1.Protocol, aud v1alpha1.Audience, _ uint16, exposeDomain string) (PeerInfo, net.Listener, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.appErr != nil {
		return PeerInfo{}, nil, s.appErr
	}
	s.appPeers[pubID] = deviceName
	info := PeerInfo{
		ManagementURL: s.appMgmtURL,
		PubKey:        "app-key-" + pubID,
		FQDN:          deviceName + ".netbird.internal.",
		IP:            "100.64.0.20",
	}
	if aud == v1alpha1.Audience_AUDIENCE_INTERNET {
		domain := exposeDomain
		if domain == "" {
			domain = deviceName + ".netbird.cloud"
		}
		if proto == v1alpha1.Protocol_PROTOCOL_HTTP {
			info.PublicURL = "https://" + domain
		} else {
			info.PublicURL = "tcp://" + domain + ":8080"
		}
	}
	return info, nil, nil
}

func (s *stubBackend) StopAppPeer(_ context.Context, pubID string) error {
	s.mu.Lock()
	delete(s.appPeers, pubID)
	s.mu.Unlock()
	return nil
}

func (s *stubBackend) PeerIdentityForIP(_ string, ip netip.Addr) (RemotePeerIdentity, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.peerIdent[ip.Unmap()]
	return id, ok
}

type mockNetBirdAPIServer struct {
	mu           sync.Mutex
	expectedTok  string
	statusCode   int
	peers        []apiPeer
	routes       []apiRoute
	netRouters   []apiNetworkRouter
	users        []apiUser
	onRequest    func()
	requestCount atomic.Int32
}

func newMockNetBirdAPIServer(t *testing.T) (*mockNetBirdAPIServer, *httptest.Server) {
	t.Helper()
	m := &mockNetBirdAPIServer{
		expectedTok: "ro-secret-token",
		statusCode:  http.StatusOK,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.requestCount.Add(1)
		m.mu.Lock()
		hook := m.onRequest
		tok := m.expectedTok
		code := m.statusCode
		peers := append([]apiPeer(nil), m.peers...)
		routes := append([]apiRoute(nil), m.routes...)
		netRouters := append([]apiNetworkRouter(nil), m.netRouters...)
		users := append([]apiUser(nil), m.users...)
		m.mu.Unlock()

		if hook != nil {
			hook()
		}
		if r.Header.Get("Authorization") != "Token "+tok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if code != http.StatusOK {
			http.Error(w, "api error", code)
			return
		}
		switch r.URL.Path {
		case "/api/peers":
			if q := r.URL.Query().Get("ip"); q != "" {
				// Simulate NetBird's substring matching on ?ip= (Danger 9).
				var filtered []apiPeer
				for _, peer := range peers {
					if strings.Contains(peer.IP, q) {
						filtered = append(filtered, peer)
					}
				}
				peers = filtered
			}
			_ = json.NewEncoder(w).Encode(peers)
		case "/api/routes":
			_ = json.NewEncoder(w).Encode(routes)
		case "/api/networks/routers":
			_ = json.NewEncoder(w).Encode(netRouters)
		case "/api/users":
			_ = json.NewEncoder(w).Encode(users)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return m, srv
}

func TestNewRequiresBackend(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("New(Config{}) succeeded without Backend")
	}
}

func TestNetBirdDangers1389AndHTTPManagementAPI(t *testing.T) {
	ctx := context.Background()
	sb := newStubBackend()
	callerIP := netip.MustParseAddr("100.64.0.5")
	sb.peerIdent[callerIP] = RemotePeerIdentity{
		PubKey: "caller-wg-key-5",
		FQDN:   "laptop.netbird.internal.",
	}
	mockAPI, apiSrv := newMockNetBirdAPIServer(t)
	serviceTrue := true
	peerID := "peer-laptop"
	groupID := "grp-routers"

	p, err := New(Config{
		Backend:           sb,
		API:               &HTTPManagementAPI{Client: apiSrv.Client()},
		AllowInsecureURLs: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })

	// Danger 1: Management URL mismatch on Connect MUST fail with FailedPrecondition.
	sb.mu.Lock()
	sb.mainInfo.ManagementURL = "https://evil.example.org"
	sb.mu.Unlock()
	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{
		Settings: `{"management_url":"` + apiSrv.URL + `","setup_key":"sk-1"}`,
	}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("mismatched management URL got %v, want FailedPrecondition", err)
	}
	sb.mu.Lock()
	sb.mainInfo.ManagementURL = ""
	sb.mu.Unlock()

	// Danger 3: Self-hosted server WITHOUT confirm_immutable_user_ids MUST NOT return USER (returns DEVICE).
	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{
		Settings: `{"management_url":"` + apiSrv.URL + `","setup_key":"sk-1","api_token":"ro-secret-token"}`,
	}); err != nil {
		t.Fatalf("Connect self-hosted unconfirmed: %v", err)
	}
	if _, err := p.SetGatewayToken(ctx, &v1alpha1.SetGatewayTokenRequest{Token: "gw-secret"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "app1", Name: "immich", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}
	ref, err := p.RegisterForwardedRequest("app1", callerIP, http.Header{})
	if err != nil {
		t.Fatal(err)
	}

	mockAPI.mu.Lock()
	mockAPI.peers = []apiPeer{
		// Substring trap (100.64.0.50 contains "100.64.0.5"!) — Danger 9 must pick exact match only.
		{ID: "peer-other", IP: "100.64.0.50", Name: "other.netbird.internal", DNSLabel: "other", Connected: true, UserID: "usr-other"},
		{ID: peerID, IP: "100.64.0.5", Name: "laptop.netbird.internal", DNSLabel: "laptop", Connected: true, UserID: "auth0|immutable-42", Groups: []apiGroupMin{{ID: groupID}}},
	}
	mockAPI.users = []apiUser{
		{ID: "auth0|immutable-42", Name: "Maria", Email: "maria@example.internal"},
	}
	mockAPI.mu.Unlock()

	resUnconfirmed, err := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "app1", PeerRef: ref})
	if err != nil || resUnconfirmed.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE ||
		resUnconfirmed.GetSubject() != "caller-wg-key-5" ||
		resUnconfirmed.GetRealm() != "netbird:"+apiSrv.URL+":main-pubkey-v1" {
		t.Fatalf("unconfirmed self-hosted got %+v err=%v, want DEVICE", resUnconfirmed, err)
	}

	// Reconnect to self-hosted WITH confirm_immutable_user_ids=true -> permanent USER!
	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{
		Settings: `{"management_url":"` + apiSrv.URL + `","setup_key":"sk-1","api_token":"ro-secret-token","confirm_immutable_user_ids":true}`,
	}); err != nil {
		t.Fatalf("Connect confirmed: %v", err)
	}
	// Old peerRef from before reconnect MUST be invalidated.
	oldAfterReconnect, _ := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "app1", PeerRef: ref})
	if oldAfterReconnect.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("old ref survived reconnect: %+v", oldAfterReconnect)
	}
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "app1", Name: "immich", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}
	ref, err = p.RegisterForwardedRequest("app1", callerIP, http.Header{})
	if err != nil {
		t.Fatal(err)
	}
	resUser, err := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "app1", PeerRef: ref})
	if err != nil || resUser.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_USER ||
		resUser.GetSubject() != "auth0|immutable-42" || resUser.GetDisplayName() != "Maria" ||
		resUser.GetEmail() != "maria@example.internal" {
		t.Fatalf("confirmed user got %+v err=%v", resUser, err)
	}

	// Danger 8: Routing peers via /api/routes (direct or peer_groups) OR /api/networks/routers -> NONE!
	for _, tc := range []struct {
		name       string
		routes     []apiRoute
		netRouters []apiNetworkRouter
		want       v1alpha1.IdentityKind
	}{
		{"disabled route still allowed", []apiRoute{{Enabled: false, Peer: &peerID}}, nil, v1alpha1.IdentityKind_IDENTITY_KIND_USER},
		{"direct /api/routes router", []apiRoute{{Enabled: true, Peer: &peerID}}, nil, v1alpha1.IdentityKind_IDENTITY_KIND_NONE},
		{"group /api/routes router", []apiRoute{{Enabled: true, PeerGroups: &[]string{groupID}}}, nil, v1alpha1.IdentityKind_IDENTITY_KIND_NONE},
		{"direct /api/networks/routers router", nil, []apiNetworkRouter{{Enabled: true, Peer: &peerID}}, v1alpha1.IdentityKind_IDENTITY_KIND_NONE},
		{"group /api/networks/routers router", nil, []apiNetworkRouter{{Enabled: true, PeerGroups: &[]string{groupID}}}, v1alpha1.IdentityKind_IDENTITY_KIND_NONE},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mockAPI.mu.Lock()
			mockAPI.routes = tc.routes
			mockAPI.netRouters = tc.netRouters
			mockAPI.mu.Unlock()
			got, err := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "app1", PeerRef: ref})
			if err != nil || got.GetKind() != tc.want {
				t.Fatalf("%s: got %+v err=%v, want %v", tc.name, got, err, tc.want)
			}
		})
	}
	mockAPI.mu.Lock()
	mockAPI.routes = nil
	mockAPI.netRouters = nil
	mockAPI.mu.Unlock()

	// Danger 3 & 9 edge cases: setup-key peer, email/NFKC/zero user_id, blocked/service user,
	// FQDN mismatch, duplicate exact IP, substring-only IP, expired login, expired API token!
	for _, tc := range []struct {
		name       string
		statusCode int
		peers      []apiPeer
		users      []apiUser
		want       v1alpha1.IdentityKind
	}{
		{
			name:       "setup-key peer (empty user_id) -> DEVICE",
			statusCode: http.StatusOK,
			peers:      []apiPeer{{ID: peerID, IP: "100.64.0.5", Name: "laptop.netbird.internal", DNSLabel: "laptop", Connected: true, UserID: ""}},
			want:       v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE,
		},
		{
			name:       "email user_id -> NAME_ONLY",
			statusCode: http.StatusOK,
			peers:      []apiPeer{{ID: peerID, IP: "100.64.0.5", Name: "laptop.netbird.internal", Connected: true, UserID: "maria@example.internal"}},
			users:      []apiUser{{ID: "maria@example.internal", Name: "Maria", Email: "maria@example.internal"}},
			want:       v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY,
		},
		{
			name:       "fullwidth at-sign NFKC -> NAME_ONLY",
			statusCode: http.StatusOK,
			peers:      []apiPeer{{ID: peerID, IP: "100.64.0.5", Name: "laptop.netbird.internal", Connected: true, UserID: "maria\uff20example.internal"}},
			users:      []apiUser{{ID: "maria\uff20example.internal", Name: "Maria", Email: "other@example.internal"}},
			want:       v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY,
		},
		{
			name:       "NFD user_id matching NFC user Name -> NAME_ONLY",
			statusCode: http.StatusOK,
			peers:      []apiPeer{{ID: peerID, IP: "100.64.0.5", Name: "laptop.netbird.internal", Connected: true, UserID: "Jose\u0301"}},
			users:      []apiUser{{ID: "Jose\u0301", Name: "Jos\u00e9", Email: "jose@example.internal"}},
			want:       v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY,
		},
		{
			name:       "zero user_id -> NONE",
			statusCode: http.StatusOK,
			peers:      []apiPeer{{ID: peerID, IP: "100.64.0.5", Name: "laptop.netbird.internal", Connected: true, UserID: "00000000-0000-0000-0000-000000000000"}},
			users:      []apiUser{{ID: "00000000-0000-0000-0000-000000000000", Name: "Maria"}},
			want:       v1alpha1.IdentityKind_IDENTITY_KIND_NONE,
		},
		{
			name:       "blocked user -> NONE",
			statusCode: http.StatusOK,
			peers:      []apiPeer{{ID: peerID, IP: "100.64.0.5", Name: "laptop.netbird.internal", Connected: true, UserID: "usr-1"}},
			users:      []apiUser{{ID: "usr-1", Name: "Maria", IsBlocked: true}},
			want:       v1alpha1.IdentityKind_IDENTITY_KIND_NONE,
		},
		{
			name:       "service user -> NONE",
			statusCode: http.StatusOK,
			peers:      []apiPeer{{ID: peerID, IP: "100.64.0.5", Name: "laptop.netbird.internal", Connected: true, UserID: "svc-1"}},
			users:      []apiUser{{ID: "svc-1", Name: "CI Bot", IsServiceUser: &serviceTrue}},
			want:       v1alpha1.IdentityKind_IDENTITY_KIND_NONE,
		},
		{
			name:       "substring-only IP (no exact match) -> NONE",
			statusCode: http.StatusOK,
			peers:      []apiPeer{{ID: "p50", IP: "100.64.0.50", Name: "laptop.netbird.internal", Connected: true, UserID: "usr-1"}},
			users:      []apiUser{{ID: "usr-1", Name: "Maria"}},
			want:       v1alpha1.IdentityKind_IDENTITY_KIND_NONE,
		},
		{
			name:       "two peers with same exact IP -> NONE",
			statusCode: http.StatusOK,
			peers: []apiPeer{
				{ID: "p1", IP: "100.64.0.5", Name: "laptop.netbird.internal", Connected: true, UserID: "usr-1"},
				{ID: "p2", IP: "100.64.0.5", Name: "laptop.netbird.internal", Connected: true, UserID: "usr-2"},
			},
			users: []apiUser{{ID: "usr-1", Name: "Maria"}},
			want:  v1alpha1.IdentityKind_IDENTITY_KIND_NONE,
		},
		{
			name:       "FQDN mismatch -> NONE",
			statusCode: http.StatusOK,
			peers:      []apiPeer{{ID: peerID, IP: "100.64.0.5", Name: "hijacked.netbird.internal", DNSLabel: "hijacked", Connected: true, UserID: "usr-1"}},
			users:      []apiUser{{ID: "usr-1", Name: "Maria"}},
			want:       v1alpha1.IdentityKind_IDENTITY_KIND_NONE,
		},
		{
			name:       "login expired -> NONE",
			statusCode: http.StatusOK,
			peers:      []apiPeer{{ID: peerID, IP: "100.64.0.5", Name: "laptop.netbird.internal", Connected: true, LoginExpired: true, UserID: "usr-1"}},
			users:      []apiUser{{ID: "usr-1", Name: "Maria"}},
			want:       v1alpha1.IdentityKind_IDENTITY_KIND_NONE,
		},
		{
			name:       "approval required -> NONE",
			statusCode: http.StatusOK,
			peers:      []apiPeer{{ID: peerID, IP: "100.64.0.5", Name: "laptop.netbird.internal", Connected: true, ApprovalRequired: true, UserID: "usr-1"}},
			users:      []apiUser{{ID: "usr-1", Name: "Maria"}},
			want:       v1alpha1.IdentityKind_IDENTITY_KIND_NONE,
		},
		{
			name:       "expired API token (401) -> NONE (NEVER falls back to DEVICE!)",
			statusCode: http.StatusUnauthorized,
			peers:      []apiPeer{{ID: peerID, IP: "100.64.0.5", Name: "laptop.netbird.internal", Connected: true, UserID: "usr-1"}},
			users:      []apiUser{{ID: "usr-1", Name: "Maria"}},
			want:       v1alpha1.IdentityKind_IDENTITY_KIND_NONE,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mockAPI.mu.Lock()
			mockAPI.statusCode = tc.statusCode
			mockAPI.peers = tc.peers
			mockAPI.users = tc.users
			mockAPI.mu.Unlock()
			got, err := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "app1", PeerRef: ref})
			if err != nil || got.GetKind() != tc.want {
				t.Fatalf("%s: got %+v err=%v, want %v", tc.name, got, err, tc.want)
			}
		})
	}

	// TOCTOU race: Disconnect while VerifyPeerByIP is in flight -> NONE!
	mockAPI.mu.Lock()
	mockAPI.statusCode = http.StatusOK
	mockAPI.peers = []apiPeer{{ID: peerID, IP: "100.64.0.5", Name: "laptop.netbird.internal", Connected: true, UserID: "usr-1"}}
	mockAPI.users = []apiUser{{ID: "usr-1", Name: "Maria"}}
	mockAPI.onRequest = func() {
		_, _ = p.Disconnect(ctx, &v1alpha1.DisconnectRequest{})
	}
	mockAPI.mu.Unlock()
	resRace, err := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "app1", PeerRef: ref})
	if err != nil || resRace.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("TOCTOU race got %+v, want NONE", resRace)
	}
}

func TestNetBirdInternetExposePerAppIsolationAndAudienceDowngrade(t *testing.T) {
	ctx := context.Background()
	sb := newStubBackend()
	callerIP := netip.MustParseAddr("100.64.0.9")
	sb.peerIdent[callerIP] = RemotePeerIdentity{PubKey: "caller-key-9", FQDN: "phone.netbird.internal."}

	p, err := New(Config{Backend: sb, AllowInsecureURLs: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })

	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{
		Settings: `{"management_url":"https://api.netbird.io","setup_key":"sk-1","device_name":"home"}`,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SetGatewayToken(ctx, &v1alpha1.SetGatewayTokenRequest{Token: "gw-tok"}); err != nil {
		t.Fatal(err)
	}

	// Publish two HTTP apps: each gets its own isolated NetBird peer and hostname (no shared cookies).
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "app-photos", Name: "immich", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "app-blog", Name: "blog", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_INTERNET,
	}); err != nil {
		t.Fatal(err)
	}

	sb.mu.Lock()
	peerPhotos := sb.appPeers["app-photos"]
	peerBlog := sb.appPeers["app-blog"]
	sb.mu.Unlock()
	if peerPhotos != "home-immich" || peerBlog != "home-blog" {
		t.Fatalf("expected distinct per-app peers, got photos=%q blog=%q", peerPhotos, peerBlog)
	}

	// Verify Expose URL is https:// for internet publication.
	var snap *v1alpha1.WatchStatusResponse
	watchCtx, cancel := context.WithCancel(ctx)
	_ = p.WatchStatus(watchCtx, nil, func(resp *v1alpha1.WatchStatusResponse) error {
		snap = resp
		cancel()
		return nil
	})
	var blogURLs []string
	for _, pub := range snap.GetPublications() {
		if pub.GetId() == "app-blog" {
			blogURLs = pub.GetUrls()
		}
	}
	if len(blogURLs) != 1 || !strings.HasPrefix(blogURLs[0], "https://") {
		t.Fatalf("internet Expose publication should return https URL, got %v", blogURLs)
	}

	// Internet publication NEVER yields an identity.
	pubRef, err := p.RegisterForwardedRequest("app-blog", callerIP, http.Header{})
	if err != nil {
		t.Fatal(err)
	}
	idInternet, err := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "app-blog", PeerRef: pubRef})
	if err != nil || idInternet.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("internet publication yielded identity %+v, want NONE", idInternet)
	}

	// Halfway-failed transition PRIVATE -> INTERNET invalidates old ref immediately.
	privRef, err := p.RegisterForwardedRequest("app-photos", callerIP, http.Header{})
	if err != nil {
		t.Fatal(err)
	}
	sb.mu.Lock()
	sb.appErr = errors.New("expose failed mid-transition")
	sb.mu.Unlock()
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "app-photos", Name: "immich", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_INTERNET,
	}); status.Code(err) != codes.Unavailable {
		t.Fatalf("failed transition got %v, want Unavailable", err)
	}
	idAfterFail, _ := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "app-photos", PeerRef: privRef})
	if idAfterFail.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("old ref survived halfway-failed audience transition: %+v", idAfterFail)
	}
}

func TestNetBirdSecurityHeadersSecretsPermissionsAndSettings(t *testing.T) {
	ctx := context.Background()
	sb := newStubBackend()

	p, err := New(Config{Backend: sb})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })

	// Production settings validation.
	badSettings := []string{
		`null`,
		`{"setup_key":"sk-1","unknown":true}`,
		`{"setup_key":"sk-1"}{}`,
		`{"management_url":"https://api.netbird.io"}`, // missing setup_key
		`{"management_url":"http://api.netbird.io","setup_key":"sk-1"}`,
		`{"management_url":"https://api.netbird.io?q=1","setup_key":"sk-1"}`,
		`{"management_url":"https://user@api.netbird.io","setup_key":"sk-1"}`,
		`{"api_url":"http://api.netbird.io","setup_key":"sk-1"}`,
		`{"setup_key":"sk-1","device_name":"BAD_NAME"}`,
		`{"setup_key":"sk-1","expose_domain":"https://bad"}`,
	}
	for _, raw := range badSettings {
		if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{Settings: raw}); status.Code(err) != codes.InvalidArgument {
			t.Errorf("Connect(%s) got %v, want InvalidArgument", raw, err)
		}
	}

	// Canonical URL normalizes default :443, uppercase host, trailing dot/slash.
	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{
		Settings: `{"management_url":"HTTPS://API.NetBird.IO.:443/","setup_key":"super-secret-setup-key","api_token":"super-secret-api-token"}`,
	}); err != nil {
		t.Fatalf("canonical Connect failed: %v", err)
	}

	// Secret redaction: neither setup_key nor api_token appears in struct formatting.
	dumped := fmt.Sprintf("%+v", p)
	if strings.Contains(dumped, "super-secret-setup-key") || strings.Contains(dumped, "super-secret-api-token") {
		t.Fatalf("secrets leaked in Provider formatting: %s", dumped)
	}

	// Refuses forwarding before SetGatewayToken and strips forged headers.
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "app1", Name: "files", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}
	hdrs := http.Header{
		"X-Acasa-Gateway-Token": {"forged"},
		"X-Forwarded-For":       {"100.64.0.99"},
		"X-Real-Ip":             {"100.64.0.99"},
		"Remote-User-Id":        {"admin"},
	}
	if _, err := p.RegisterForwardedRequest("app1", netip.MustParseAddr("100.64.0.5"), hdrs); err == nil {
		t.Fatal("expected refusal before SetGatewayToken")
	}
	if hdrs.Get("X-Acasa-Gateway-Token") != "" || hdrs.Get("X-Forwarded-For") != "" || hdrs.Get("Remote-User-Id") != "" {
		t.Fatalf("headers not stripped on refusal: %+v", hdrs)
	}

	// State directory permissions (0700 dirs, 0600 files).
	stateDir := filepath.Join(t.TempDir(), "netbird-state")
	eb, err := NewEmbedBackend(stateDir)
	if err != nil {
		t.Fatalf("NewEmbedBackend: %v", err)
	}
	st, err := os.Stat(stateDir)
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("stateDir perms = %o, want 0700 (err=%v)", st.Mode().Perm(), err)
	}
	cfgPath, statePath, err := eb.peerPaths("app-photos")
	if err != nil {
		t.Fatal(err)
	}
	dirSt, err := os.Stat(filepath.Dir(cfgPath))
	if err != nil || dirSt.Mode().Perm() != 0o700 {
		t.Fatalf("peer dir perms = %o, want 0700 (err=%v)", dirSt.Mode().Perm(), err)
	}
	if err := os.WriteFile(cfgPath, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := tightenPeerFiles(cfgPath, statePath); err != nil {
		t.Fatal(err)
	}
	fileSt, err := os.Stat(cfgPath)
	if err != nil || fileSt.Mode().Perm() != 0o600 {
		t.Fatalf("config file perms = %o, want 0600 (err=%v)", fileSt.Mode().Perm(), err)
	}

	// Verify live HTTP reverse proxy through gateway Unix socket strips forged headers.
	sockPath := filepath.Join(t.TempDir(), "gw.sock")
	var lc net.ListenConfig
	gwLn, err := lc.Listen(ctx, "unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	seenCh := make(chan http.Header, 1)
	gwSrv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seenCh <- r.Header.Clone()
			_, _ = io.WriteString(w, "ok")
		}),
	}
	go func() { _ = gwSrv.Serve(gwLn) }()
	t.Cleanup(func() { _ = gwSrv.Close() })

	if _, err := p.SetGatewayToken(ctx, &v1alpha1.SetGatewayTokenRequest{Token: "real-gw-tok"}); err != nil {
		t.Fatal(err)
	}
	overlayLn, err := lc.Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	runner := p.startRunner("app1", v1alpha1.Protocol_PROTOCOL_HTTP, sockPath, overlayLn)
	t.Cleanup(runner.stop)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+overlayLn.Addr().String()+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Acasa-Gateway-Token", "forged")
	req.Header.Set("X-Forwarded-For", "100.64.0.99")
	req.Header.Set("Remote-User-Id", "admin")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("proxy request failed: %v", err)
	}
	_ = resp.Body.Close()
	gotHdr := <-seenCh
	if gotHdr.Get(remoteaccess.HeaderGatewayToken) != "real-gw-tok" ||
		gotHdr.Get("X-Forwarded-For") != "" || gotHdr.Get("Remote-User-Id") != "" {
		t.Fatalf("gateway received unexpected headers: %+v", gotHdr)
	}
}
