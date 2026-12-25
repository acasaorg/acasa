package provider

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	"github.com/acasaorg/acasa/sdk/remoteaccess/conformance"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

func TestConformancePangolin(t *testing.T) {
	conformance.Run(t, func(t *testing.T) remoteaccess.Provider {
		p, err := New(Config{
			Fake:                   true,
			AllowInsecureServerURL: true,
			AllowUnknownSettings:   true,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = p.Disconnect(context.Background(), &v1alpha1.DisconnectRequest{}) })
		return p
	}, nil)
}

func TestNewRequiresExplicitAPIOrFake(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("New(Config{}) succeeded without API or Fake=true")
	}
	p, err := New(Config{Fake: true})
	if err != nil || p == nil {
		t.Fatalf("New(Fake: true) failed: %v", err)
	}
}

type verifyCall struct {
	orgID      string
	resourceID string
	localPort  uint16
	userID     string
	clientAddr netip.Addr
}

type fakePangolinAPI struct {
	mu           sync.Mutex
	newtVersion  string
	connectErr   error
	ensureErr    error
	deleteErr    error
	emptyResID   bool
	check        AccessCheck
	checkErr     error
	onVerify     func()
	verifyCalls  atomic.Int32
	lastVerify   verifyCall
	deleteCalled atomic.Int32
	discCalled   atomic.Int32
}

func (f *fakePangolinAPI) Connect(context.Context, string, string, string, string, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.connectErr != nil {
		return "", f.connectErr
	}
	return f.newtVersion, nil
}

func (f *fakePangolinAPI) Disconnect(context.Context) error {
	f.discCalled.Add(1)
	return nil
}

func (f *fakePangolinAPI) EnsureResource(_ context.Context, pubID, name string, _ v1alpha1.Protocol, _ v1alpha1.Audience, _ uint16) (ResourceStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ensureErr != nil {
		return ResourceStatus{}, f.ensureErr
	}
	if f.emptyResID {
		return ResourceStatus{ResourceID: "", URL: "https://" + name + ".myhome.org"}, nil
	}
	return ResourceStatus{ResourceID: "res-" + pubID, URL: "https://" + name + ".myhome.org"}, nil
}

func (f *fakePangolinAPI) DeleteResource(context.Context, string, string) error {
	f.deleteCalled.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.deleteErr
}

func (f *fakePangolinAPI) VerifyAccess(_ context.Context, orgID, resourceID string, localPort uint16, userID string, clientAddr netip.Addr) (AccessCheck, error) {
	f.verifyCalls.Add(1)
	f.mu.Lock()
	f.lastVerify = verifyCall{
		orgID:      orgID,
		resourceID: resourceID,
		localPort:  localPort,
		userID:     userID,
		clientAddr: clientAddr,
	}
	hook := f.onVerify
	chk, err := f.check, f.checkErr
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return chk, err
}

func validProdSettings(orgID string) string {
	return `{"server_url":"https://pangolin.myhome.org","org_id":"` + orgID + `","newt_id":"site-1","newt_secret":"sec-1","api_token":"tok-1"}`
}

func TestVerifyNewtVersionBoundaries(t *testing.T) {
	good := []string{"1.19.0", "v1.19.0", " 1.22.2 ", "2.0.0"}
	for _, v := range good {
		if err := VerifyNewtVersion(v); err != nil {
			t.Errorf("VerifyNewtVersion(%q) unexpected error: %v", v, err)
		}
	}
	bad := []string{
		"", "1.18.9", "0.99.0", "1.19.0-rc1", "1.19.0+meta", "1.19",
		"1.19.99999999999999999999999999999",
	}
	for _, v := range bad {
		if err := VerifyNewtVersion(v); err == nil {
			t.Errorf("VerifyNewtVersion(%q) succeeded, want error", v)
		}
	}
}

func TestPangolinDangers239NewtVersionPortIsolationAndLiveReverify(t *testing.T) {
	ctx := context.Background()
	api := &fakePangolinAPI{newtVersion: "1.18.9"}
	p, err := New(Config{API: api})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = p.Disconnect(ctx, &v1alpha1.DisconnectRequest{}) })

	// Danger 2: Newt < 1.19.0 MUST be refused with FailedPrecondition and trigger Disconnect!
	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{Settings: validProdSettings("home")}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("Connect with Newt 1.18.9 got %v, want FailedPrecondition", err)
	}
	if api.discCalled.Load() == 0 {
		t.Fatal("expected Disconnect rollback after rejected Newt version")
	}

	// Upgrade Newt to 1.22.2 and connect cleanly.
	api.mu.Lock()
	api.newtVersion = "1.22.2"
	api.mu.Unlock()
	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{Settings: validProdSettings("home")}); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if _, err := p.SetGatewayToken(ctx, &v1alpha1.SetGatewayTokenRequest{Token: "gw-secret-token"}); err != nil {
		t.Fatalf("SetGatewayToken: %v", err)
	}

	// Danger 2: Publish one PRIVATE and one PUBLIC resource + one TCP resource.
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id:       "pub-priv",
		Name:     "immich",
		Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatalf("Publish private: %v", err)
	}
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id:       "pub-pub",
		Name:     "blog",
		Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Audience: v1alpha1.Audience_AUDIENCE_INTERNET,
	}); err != nil {
		t.Fatalf("Publish public: %v", err)
	}
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id:       "pub-tcp",
		Name:     "ssh-app",
		Protocol: v1alpha1.Protocol_PROTOCOL_TCP,
		Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatalf("Publish tcp: %v", err)
	}

	privPort, ok1 := p.LocalPortOf("pub-priv")
	pubPort, ok2 := p.LocalPortOf("pub-pub")
	tcpPort, ok3 := p.LocalPortOf("pub-tcp")
	if !ok1 || !ok2 || !ok3 || privPort == pubPort || privPort == tcpPort || privPort == 0 || pubPort == 0 {
		t.Fatalf("expected distinct dedicated loopback ports, got priv=%d pub=%d tcp=%d", privPort, pubPort, tcpPort)
	}

	// Port mismatch and TCP publications MUST be rejected by RegisterForwardedRequest.
	hdrBadPort := http.Header{"Remote-User-Id": {"usr-1"}, "X-Acasa-Gateway-Token": {"forged"}}
	if _, err := p.RegisterForwardedRequest("pub-priv", pubPort, netip.MustParseAddr("10.0.0.6"), hdrBadPort); err == nil {
		t.Fatal("port mismatch should be rejected")
	}
	if hdrBadPort.Get("Remote-User-Id") != "" || hdrBadPort.Get("X-Acasa-Gateway-Token") != "" {
		t.Fatalf("headers must be stripped on error, got %+v", hdrBadPort)
	}
	hdrTCP := http.Header{"Remote-User-Id": {"usr-1"}}
	if _, err := p.RegisterForwardedRequest("pub-tcp", tcpPort, netip.MustParseAddr("10.0.0.6"), hdrTCP); err == nil {
		t.Fatal("TCP RegisterForwardedRequest must be rejected")
	}

	// Register a request arriving on the PUBLIC port with Remote-User-Id set -> MUST downgrade to NAME_ONLY!
	pubHdrs := http.Header{
		"Remote-User-Id":        {"usr-maria-001"},
		"Remote-Name":           {"Maria"},
		"Remote-Email":          {"maria@example.org"},
		"X-Acasa-Gateway-Token": {"forged"},
	}
	pubRef, err := p.RegisterForwardedRequest("pub-pub", pubPort, netip.MustParseAddr("203.0.113.5"), pubHdrs)
	if err != nil {
		t.Fatalf("RegisterForwardedRequest(pub): %v", err)
	}
	if pubHdrs.Get(remoteaccess.HeaderGatewayToken) != "gw-secret-token" || pubHdrs.Get("Remote-User-Id") != "" {
		t.Fatalf("expected stripped Remote-* and real gateway token, got %+v", pubHdrs)
	}
	pubIDRes, err := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-pub", PeerRef: pubRef})
	if err != nil || pubIDRes.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY || pubIDRes.GetSubject() != "" {
		t.Fatalf("public resource must NEVER yield USER; got %+v err=%v", pubIDRes, err)
	}

	// Register a request on the PRIVATE port with IPv4-mapped IPv6 -> unmapped cleanly & verified LIVE.
	privHdrs := http.Header{
		"Remote-User-Id": {"usr-maria-001"},
		"Remote-Name":    {"Maria"},
		"Remote-Email":   {"maria@example.org"},
	}
	privRef, err := p.RegisterForwardedRequest("pub-priv", privPort, netip.MustParseAddr("::ffff:10.0.0.6"), privHdrs)
	if err != nil {
		t.Fatalf("RegisterForwardedRequest(priv): %v", err)
	}

	api.mu.Lock()
	api.check = AccessCheck{
		Allowed:             true,
		OnlyExpectedPrivate: true,
		NativeAccount:       true,
		DisplayName:         "Maria",
		Email:               "maria@example.org",
	}
	api.mu.Unlock()
	resNative, err := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-priv", PeerRef: privRef})
	if err != nil || resNative.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_USER ||
		resNative.GetSubject() != "usr-maria-001" || resNative.GetRealm() != "pangolin:https://pangolin.myhome.org:home" {
		t.Fatalf("native private user got %+v err=%v", resNative, err)
	}
	// Verify all 5 arguments were passed accurately to VerifyAccess (including unmapped IPv4!).
	api.mu.Lock()
	gotCall := api.lastVerify
	api.mu.Unlock()
	if gotCall.orgID != "home" || gotCall.resourceID != "res-pub-priv" || gotCall.localPort != privPort ||
		gotCall.userID != "usr-maria-001" || gotCall.clientAddr != netip.MustParseAddr("10.0.0.6") {
		t.Fatalf("VerifyAccess received wrong args: %+v", gotCall)
	}

	// Danger 3: OIDC IdP with mutable "email" or empty claim -> NAME_ONLY; "sub" or "oid" -> USER!
	for _, tc := range []struct {
		name  string
		check AccessCheck
		want  v1alpha1.IdentityKind
	}{
		{"email claim", AccessCheck{Allowed: true, OnlyExpectedPrivate: true, IDPSubjectClaim: "email", DisplayName: "Maria"}, v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY},
		{"empty claim", AccessCheck{Allowed: true, OnlyExpectedPrivate: true, IDPSubjectClaim: "", DisplayName: "Maria"}, v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY},
		{"contradictory native+claim", AccessCheck{Allowed: true, OnlyExpectedPrivate: true, NativeAccount: true, IDPSubjectClaim: "email", DisplayName: "Maria"}, v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY},
		{"sub claim", AccessCheck{Allowed: true, OnlyExpectedPrivate: true, IDPSubjectClaim: "sub", DisplayName: "Maria"}, v1alpha1.IdentityKind_IDENTITY_KIND_USER},
		{"oid claim", AccessCheck{Allowed: true, OnlyExpectedPrivate: true, IDPSubjectClaim: "oid", DisplayName: "Maria"}, v1alpha1.IdentityKind_IDENTITY_KIND_USER},
		{"not allowed", AccessCheck{Allowed: false, OnlyExpectedPrivate: true, NativeAccount: true, DisplayName: "Maria"}, v1alpha1.IdentityKind_IDENTITY_KIND_NONE},
		{"shared port", AccessCheck{Allowed: true, OnlyExpectedPrivate: false, NativeAccount: true, DisplayName: "Maria"}, v1alpha1.IdentityKind_IDENTITY_KIND_NONE},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api.mu.Lock()
			api.check = tc.check
			api.checkErr = nil
			api.mu.Unlock()
			got, err := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-priv", PeerRef: privRef})
			if err != nil || got.GetKind() != tc.want {
				t.Fatalf("%s: got %+v err=%v, want kind %v", tc.name, got, err, tc.want)
			}
		})
	}

	// Danger 9: API error on live re-verification -> NONE (zero stale cache!).
	api.mu.Lock()
	api.check = AccessCheck{Allowed: true, OnlyExpectedPrivate: true, NativeAccount: true}
	api.checkErr = errors.New("token expired")
	api.mu.Unlock()
	resErr, err := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-priv", PeerRef: privRef})
	if err != nil || resErr.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("API error got %+v, want NONE", resErr)
	}
	if api.verifyCalls.Load() != 9 {
		t.Fatalf("expected 9 live VerifyAccess calls, got %d", api.verifyCalls.Load())
	}
}

func TestDanger2AudienceChangePortRotationAndHalfwayFailedPublish(t *testing.T) {
	ctx := context.Background()
	api := &fakePangolinAPI{
		newtVersion: "1.22.2",
		check:       AccessCheck{Allowed: true, OnlyExpectedPrivate: true, NativeAccount: true, DisplayName: "Maria"},
	}
	p, err := New(Config{API: api})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = p.Disconnect(ctx, &v1alpha1.DisconnectRequest{}) })

	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{Settings: validProdSettings("home")}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SetGatewayToken(ctx, &v1alpha1.SetGatewayTokenRequest{Token: "gw-tok"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "app1", Name: "immich", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}
	port1, ok := p.LocalPortOf("app1")
	if !ok {
		t.Fatal("missing initial port")
	}
	ref1, err := p.RegisterForwardedRequest("app1", port1, netip.MustParseAddr("10.0.0.9"), http.Header{
		"Remote-User-Id": {"usr-1"}, "Remote-Name": {"Maria"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Halfway-failed transition from PRIVATE -> INTERNET must STILL invalidate old ref,
	// close the old private port, and tighten audience to INTERNET!
	api.mu.Lock()
	api.ensureErr = errors.New("network timeout after remote update")
	api.mu.Unlock()
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "app1", Name: "immich", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_INTERNET,
	}); status.Code(err) != codes.Unavailable {
		t.Fatalf("failed Publish got %v, want Unavailable", err)
	}
	if _, ok := p.LocalPortOf("app1"); ok {
		t.Fatal("old private port must be closed after failed audience transition")
	}
	resOld, err := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "app1", PeerRef: ref1})
	if err != nil || resOld.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("old ref survived failed audience change: %+v", resOld)
	}

	// Succeeding transition to INTERNET assigns a brand-new port and only yields NAME_ONLY.
	api.mu.Lock()
	api.ensureErr = nil
	api.mu.Unlock()
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "app1", Name: "immich", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_INTERNET,
	}); err != nil {
		t.Fatal(err)
	}
	port2, ok := p.LocalPortOf("app1")
	if !ok || port2 == port1 {
		t.Fatalf("expected rotated port, got port1=%d port2=%d", port1, port2)
	}

	// Empty ResourceID from EnsureResource must be refused.
	api.mu.Lock()
	api.emptyResID = true
	api.mu.Unlock()
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "app2", Name: "notes", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); status.Code(err) != codes.Internal {
		t.Fatalf("empty ResourceID got %v, want Internal", err)
	}
}

func TestDanger3SubjectChecksNFKCAndAuthoritativeAPI(t *testing.T) {
	ctx := context.Background()
	api := &fakePangolinAPI{newtVersion: "1.22.2"}
	p, err := New(Config{API: api})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = p.Disconnect(ctx, &v1alpha1.DisconnectRequest{}) })

	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{Settings: validProdSettings("home")}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SetGatewayToken(ctx, &v1alpha1.SetGatewayTokenRequest{Token: "gw-tok"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "app1", Name: "files", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}
	port, _ := p.LocalPortOf("app1")

	cases := []struct {
		name  string
		hdrs  http.Header
		check AccessCheck
		want  v1alpha1.IdentityKind
	}{
		{
			name:  "empty uid yields NONE (not NAME_ONLY)",
			hdrs:  http.Header{"Remote-Name": {"Maria"}},
			check: AccessCheck{Allowed: true, OnlyExpectedPrivate: true, NativeAccount: true, DisplayName: "Maria"},
			want:  v1alpha1.IdentityKind_IDENTITY_KIND_NONE,
		},
		{
			name:  "zero uid yields NONE",
			hdrs:  http.Header{"Remote-User-Id": {"0"}, "Remote-Name": {"Maria"}},
			check: AccessCheck{Allowed: true, OnlyExpectedPrivate: true, NativeAccount: true, DisplayName: "Maria"},
			want:  v1alpha1.IdentityKind_IDENTITY_KIND_NONE,
		},
		{
			name:  "hyphenated nil UUID yields NONE",
			hdrs:  http.Header{"Remote-User-Id": {"00000000-0000-0000-0000-000000000000"}, "Remote-Name": {"Maria"}},
			check: AccessCheck{Allowed: true, OnlyExpectedPrivate: true, NativeAccount: true, DisplayName: "Maria"},
			want:  v1alpha1.IdentityKind_IDENTITY_KIND_NONE,
		},
		{
			name:  "unhyphenated nil UUID yields NONE",
			hdrs:  http.Header{"Remote-User-Id": {"00000000000000000000000000000000"}, "Remote-Name": {"Maria"}},
			check: AccessCheck{Allowed: true, OnlyExpectedPrivate: true, NativeAccount: true, DisplayName: "Maria"},
			want:  v1alpha1.IdentityKind_IDENTITY_KIND_NONE,
		},
		{
			name:  "email uid downgrades to NAME_ONLY after VerifyAccess",
			hdrs:  http.Header{"Remote-User-Id": {"maria@example.org"}, "Remote-Name": {"Maria"}},
			check: AccessCheck{Allowed: true, OnlyExpectedPrivate: true, NativeAccount: true, DisplayName: "Maria"},
			want:  v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY,
		},
		{
			name:  "fullwidth at-sign uid downgrades via NFKC",
			hdrs:  http.Header{"Remote-User-Id": {"maria\uff20example.org"}, "Remote-Name": {"Maria"}},
			check: AccessCheck{Allowed: true, OnlyExpectedPrivate: true, NativeAccount: true, DisplayName: "Maria"},
			want:  v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY,
		},
		{
			name:  "NFD uid matching NFC API DisplayName downgrades to NAME_ONLY",
			hdrs:  http.Header{"Remote-User-Id": {"Jose\u0301"}},
			check: AccessCheck{Allowed: true, OnlyExpectedPrivate: true, NativeAccount: true, DisplayName: "Jos\u00e9"},
			want:  v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY,
		},
		{
			name:  "uid matching authoritative API DisplayName when header omitted downgrades",
			hdrs:  http.Header{"Remote-User-Id": {"maria"}},
			check: AccessCheck{Allowed: true, OnlyExpectedPrivate: true, NativeAccount: true, DisplayName: "Maria"},
			want:  v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY,
		},
		{
			name:  "uid matching Remote-User header downgrades",
			hdrs:  http.Header{"Remote-User-Id": {"maria_k"}, "Remote-User": {"MARIA_K"}, "Remote-Name": {"Maria"}},
			check: AccessCheck{Allowed: true, OnlyExpectedPrivate: true, NativeAccount: true, DisplayName: "Maria"},
			want:  v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY,
		},
		{
			name:  "revoked user with email uid yields NONE (never leaks NAME_ONLY before VerifyAccess)",
			hdrs:  http.Header{"Remote-User-Id": {"maria@example.org"}, "Remote-Name": {"Maria"}},
			check: AccessCheck{Allowed: false, OnlyExpectedPrivate: true, NativeAccount: true, DisplayName: "Maria"},
			want:  v1alpha1.IdentityKind_IDENTITY_KIND_NONE,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hdrs := tc.hdrs.Clone()
			ref, err := p.RegisterForwardedRequest("app1", port, netip.MustParseAddr("10.0.0.10"), hdrs)
			if err != nil {
				t.Fatalf("RegisterForwardedRequest: %v", err)
			}
			api.mu.Lock()
			api.check = tc.check
			api.checkErr = nil
			api.mu.Unlock()
			got, err := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "app1", PeerRef: ref})
			if err != nil || got.GetKind() != tc.want {
				t.Fatalf("got %+v err=%v, want %v", got, err, tc.want)
			}
		})
	}
}

func TestDanger4LocalPeerAuthListenerAndProxy(t *testing.T) {
	ctx := context.Background()
	api := &fakePangolinAPI{
		newtVersion: "1.22.2",
		check:       AccessCheck{Allowed: true, OnlyExpectedPrivate: true, NativeAccount: true, DisplayName: "Maria"},
	}

	// Start a mock acasad gateway on a Unix socket to capture forwarded headers.
	sockPath := filepath.Join(t.TempDir(), "gateway.sock")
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
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "ok")
		}),
	}
	go func() { _ = gwSrv.Serve(gwLn) }()
	t.Cleanup(func() { _ = gwSrv.Close() })

	p, err := New(Config{API: api})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = p.Disconnect(ctx, &v1alpha1.DisconnectRequest{}) })

	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{Settings: validProdSettings("home")}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SetGatewayToken(ctx, &v1alpha1.SetGatewayTokenRequest{Token: "gw-live-tok"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "app1", Name: "photos", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Target: sockPath, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}
	port, ok := p.LocalPortOf("app1")
	if !ok {
		t.Fatal("missing port")
	}

	// Same-process HTTP request to the LocalPeerAuth-wrapped loopback listener succeeds!
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconvItoa(int(port))+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Real-Ip", "10.0.0.42")
	req.Header.Set("Remote-User-Id", "usr-real-42")
	req.Header.Set("Remote-Name", "Maria")
	req.Header.Set("X-Acasa-Gateway-Token", "forged")

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("same-process request to LocalPeerAuth listener failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	gotHdr := <-seenCh
	if gotHdr.Get(remoteaccess.HeaderGatewayToken) != "gw-live-tok" {
		t.Fatalf("gateway token mismatch: %q", gotHdr.Get(remoteaccess.HeaderGatewayToken))
	}
	if gotHdr.Get("Remote-User-Id") != "" {
		t.Fatalf("forged/raw Remote-User-Id leaked to gateway: %+v", gotHdr)
	}
	peerRef := gotHdr.Get(remoteaccess.HeaderPeerRef)
	idRes, err := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "app1", PeerRef: peerRef})
	if err != nil || idRes.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_USER || idRes.GetSubject() != "usr-real-42" {
		t.Fatalf("IdentifyPeer via live loopback proxy got %+v err=%v", idRes, err)
	}

	// Foreign PID (LocalPeerAuth configured with impossible SelfPID) MUST reject loopback connections!
	foreignP, err := New(Config{
		API:           api,
		LocalPeerAuth: &remoteaccess.LocalPeerAuth{SelfPID: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = foreignP.Disconnect(ctx, &v1alpha1.DisconnectRequest{}) })
	c1, c2 := net.Pipe()
	t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })
	if err := foreignP.CheckLocalConn(c1); err == nil {
		t.Fatal("CheckLocalConn accepted unsupported/foreign conn")
	}
}

func TestDanger9ClientAddrValidationAndTOCTOURace(t *testing.T) {
	ctx := context.Background()
	api := &fakePangolinAPI{
		newtVersion: "1.22.2",
		check:       AccessCheck{Allowed: true, OnlyExpectedPrivate: true, NativeAccount: true, DisplayName: "Maria"},
	}
	p, err := New(Config{API: api})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = p.Disconnect(ctx, &v1alpha1.DisconnectRequest{}) })

	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{Settings: validProdSettings("home")}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SetGatewayToken(ctx, &v1alpha1.SetGatewayTokenRequest{Token: "gw-tok"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "app1", Name: "immich", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}
	port, _ := p.LocalPortOf("app1")

	badAddrs := []netip.Addr{
		{},
		netip.MustParseAddr("0.0.0.0"),
		netip.MustParseAddr("::"),
		netip.MustParseAddr("127.0.0.1"),
		netip.MustParseAddr("::1"),
		netip.MustParseAddr("224.0.0.1"),
		netip.MustParseAddr("fe80::1%eth0"),
	}
	for _, addr := range badAddrs {
		hdrs := http.Header{"Remote-User-Id": {"usr-1"}}
		if _, err := p.RegisterForwardedRequest("app1", port, addr, hdrs); err == nil {
			t.Errorf("RegisterForwardedRequest accepted invalid clientAddr %v", addr)
		}
	}

	// TOCTOU race: Disconnect while VerifyAccess is in flight -> IdentifyPeer MUST return NONE!
	ref, err := p.RegisterForwardedRequest("app1", port, netip.MustParseAddr("10.0.0.5"), http.Header{"Remote-User-Id": {"usr-1"}})
	if err != nil {
		t.Fatal(err)
	}
	api.mu.Lock()
	api.onVerify = func() {
		_, _ = p.Disconnect(ctx, &v1alpha1.DisconnectRequest{})
	}
	api.mu.Unlock()
	res, err := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "app1", PeerRef: ref})
	if err != nil || res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("IdentifyPeer racing with Disconnect got %+v, want NONE", res)
	}
}

func TestPeerRefsFIFOEvictionAndGatewayTokenOrdering(t *testing.T) {
	ctx := context.Background()
	api := &fakePangolinAPI{
		newtVersion: "1.22.2",
		check:       AccessCheck{Allowed: true, OnlyExpectedPrivate: true, NativeAccount: true},
	}
	p, err := New(Config{API: api})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = p.Disconnect(ctx, &v1alpha1.DisconnectRequest{}) })

	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{Settings: validProdSettings("home")}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "app1", Name: "immich", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}
	port, _ := p.LocalPortOf("app1")

	// Before SetGatewayToken: RegisterForwardedRequest MUST fail, strip headers, and store ZERO refs.
	hdrs := http.Header{"Remote-User-Id": {"usr-1"}, "X-Acasa-Peer-Ref": {"forged"}}
	if _, err := p.RegisterForwardedRequest("app1", port, netip.MustParseAddr("10.0.0.1"), hdrs); err == nil {
		t.Fatal("expected error before SetGatewayToken")
	}
	if hdrs.Get("Remote-User-Id") != "" || hdrs.Get("X-Acasa-Peer-Ref") != "" {
		t.Fatalf("headers not stripped on gateway token error: %+v", hdrs)
	}
	p.mu.Lock()
	if store := p.peerRefs["app1"]; store != nil && len(store.records) != 0 {
		t.Fatalf("peerRefs mutated before gateway token was set: %d", len(store.records))
	}
	p.mu.Unlock()

	if _, err := p.SetGatewayToken(ctx, &v1alpha1.SetGatewayTokenRequest{Token: "gw-tok"}); err != nil {
		t.Fatal(err)
	}

	// Duplicate Remote-User-Id header MUST be rejected and strip headers.
	dupHdrs := http.Header{"Remote-User-Id": {"usr-1", "usr-2"}}
	if _, err := p.RegisterForwardedRequest("app1", port, netip.MustParseAddr("10.0.0.1"), dupHdrs); err == nil {
		t.Fatal("duplicate Remote-User-Id must be rejected")
	}
	if len(dupHdrs.Values("Remote-User-Id")) != 0 {
		t.Fatalf("duplicate header not stripped: %+v", dupHdrs)
	}

	// FIFO eviction: insert maxPeerRefsPerPub + 5 refs -> ONLY oldest 5 evicted, newest survive!
	var firstRef, sixthRef, lastRef string
	for i := range maxPeerRefsPerPub + 5 {
		ref, err := p.RegisterForwardedRequest("app1", port, netip.MustParseAddr("10.0.0.2"), http.Header{
			"Remote-User-Id": {"usr-" + strconvItoa(i)},
		})
		if err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
		switch i {
		case 0:
			firstRef = ref
		case 5:
			sixthRef = ref
		case maxPeerRefsPerPub + 4:
			lastRef = ref
		}
	}
	rFirst, _ := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "app1", PeerRef: firstRef})
	if rFirst.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("oldest ref should be evicted, got %+v", rFirst)
	}
	rSixth, _ := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "app1", PeerRef: sixthRef})
	if rSixth.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_USER || rSixth.GetSubject() != "usr-5" {
		t.Fatalf("6th ref should survive FIFO eviction, got %+v", rSixth)
	}
	rLast, _ := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "app1", PeerRef: lastRef})
	if rLast.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_USER {
		t.Fatalf("newest ref should survive, got %+v", rLast)
	}
}

func TestSettingsCanonicalizationReconnectAndLifecycle(t *testing.T) {
	ctx := context.Background()
	api := &fakePangolinAPI{
		newtVersion: "1.22.2",
		check:       AccessCheck{Allowed: true, OnlyExpectedPrivate: true, NativeAccount: true},
	}
	p, err := New(Config{API: api})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = p.Disconnect(ctx, &v1alpha1.DisconnectRequest{}) })

	// Invalid settings rejected in production mode.
	badSettings := []string{
		`null`,
		`{"server_url":"https://a.example","org_id":"o","newt_id":"n","newt_secret":"s","api_token":"t","unknown":1}`,
		`{"server_url":"https://a.example","org_id":"o","newt_id":"n","newt_secret":"s","api_token":"t"}{}`,
		`{"server_url":"http://a.example","org_id":"o","newt_id":"n","newt_secret":"s","api_token":"t"}`,
		`{"server_url":"https://a.example?q=1","org_id":"o","newt_id":"n","newt_secret":"s","api_token":"t"}`,
		`{"server_url":"https://a.example#frag","org_id":"o","newt_id":"n","newt_secret":"s","api_token":"t"}`,
		`{"server_url":"https://:443","org_id":"o","newt_id":"n","newt_secret":"s","api_token":"t"}`,
		`{"server_url":"https://a.example:99999","org_id":"o","newt_id":"n","newt_secret":"s","api_token":"t"}`,
		`{"server_url":"https://` + `alice@` + `a.example","org_id":"o","newt_id":"n","newt_secret":"s","api_token":"t"}`,
		`{"server_url":"https://a.example","org_id":"o","newt_id":"","newt_secret":"s","api_token":"t"}`,
	}
	for _, raw := range badSettings {
		if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{Settings: raw}); status.Code(err) != codes.InvalidArgument {
			t.Errorf("Connect(%s) got %v, want InvalidArgument", raw, err)
		}
	}

	// Canonical URL: HTTPS uppercase + :443 default port + trailing DNS dot + trailing slash
	// MUST yield the exact canonical realm "pangolin:https://pangolin.myhome.org:org-a".
	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{
		Settings: `{"server_url":"HTTPS://Pangolin.MyHome.org.:443/","org_id":"org-a","newt_id":"n","newt_secret":"s","api_token":"t"}`,
	}); err != nil {
		t.Fatalf("canonical Connect failed: %v", err)
	}
	if _, err := p.SetGatewayToken(ctx, &v1alpha1.SetGatewayTokenRequest{Token: "gw-tok"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "app1", Name: "immich", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}
	portA, _ := p.LocalPortOf("app1")
	refA, err := p.RegisterForwardedRequest("app1", portA, netip.MustParseAddr("10.0.0.3"), http.Header{"Remote-User-Id": {"usr-a"}})
	if err != nil {
		t.Fatal(err)
	}
	idA, _ := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "app1", PeerRef: refA})
	if idA.GetRealm() != "pangolin:https://pangolin.myhome.org:org-a" {
		t.Fatalf("unexpected canonical realm: %q", idA.GetRealm())
	}

	// Reconnect to org-b MUST clear org-a peerRefs and close old listeners!
	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{Settings: validProdSettings("org-b")}); err != nil {
		t.Fatal(err)
	}
	idAfterReconnect, _ := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "app1", PeerRef: refA})
	if idAfterReconnect.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("org-a ref survived reconnect to org-b: %+v", idAfterReconnect)
	}

	// Unpublish on non-existent pub must NOT call DeleteResource.
	beforeDel := api.deleteCalled.Load()
	if _, err := p.Unpublish(ctx, &v1alpha1.UnpublishRequest{Id: "does-not-exist"}); err != nil {
		t.Fatalf("Unpublish unknown: %v", err)
	}
	if api.deleteCalled.Load() != beforeDel {
		t.Fatal("DeleteResource should not be called for unknown publication")
	}

	// Unpublish with DeleteResource failure closes local port and returns Unavailable.
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "app2", Name: "notes", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}
	api.mu.Lock()
	api.deleteErr = errors.New("upstream 500")
	api.mu.Unlock()
	if _, err := p.Unpublish(ctx, &v1alpha1.UnpublishRequest{Id: "app2"}); status.Code(err) != codes.Unavailable {
		t.Fatalf("Unpublish with API error got %v, want Unavailable", err)
	}
	if _, ok := p.LocalPortOf("app2"); ok {
		t.Fatal("local port must be closed even when DeleteResource fails")
	}

	// Canceled ctx changes nothing in Connect/Publish/Unpublish; WatchStatus returns ctx.Err().
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := p.Publish(gone, &v1alpha1.PublishRequest{
		Id: "app3", Name: "cal", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); status.Code(err) != codes.Canceled {
		t.Fatalf("canceled Publish got %v, want Canceled", err)
	}
	if _, err := p.Unpublish(gone, &v1alpha1.UnpublishRequest{Id: "app2"}); status.Code(err) != codes.Canceled {
		t.Fatalf("canceled Unpublish got %v, want Canceled", err)
	}
	watchCtx, watchCancel := context.WithCancel(ctx)
	err = p.WatchStatus(watchCtx, nil, func(_ *v1alpha1.WatchStatusResponse) error {
		watchCancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("WatchStatus returned %v, want context.Canceled", err)
	}

	// Error redaction: Connect API failure must not echo raw upstream error/secrets.
	api.mu.Lock()
	api.connectErr = errors.New("failed with secret=super-secret-value")
	api.mu.Unlock()
	_, err = p.Connect(ctx, &v1alpha1.ConnectRequest{Settings: validProdSettings("org-c")})
	if status.Code(err) != codes.Unavailable || strings.Contains(err.Error(), "super-secret-value") {
		t.Fatalf("Connect error leaked upstream detail: %v", err)
	}
}

func strconvItoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
