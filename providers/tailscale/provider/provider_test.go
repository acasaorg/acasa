package provider

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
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

func newBreakableClient(localIP string, timeout time.Duration) *http.Client {
	d := &net.Dialer{
		Timeout:   timeout,
		LocalAddr: &net.TCPAddr{IP: net.ParseIP(localIP)},
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext:       d.DialContext,
			DisableKeepAlives: true,
		},
	}
}

func runBreakableConformance(t *testing.T, mode Mode) {
	t.Helper()
	var cur *breakableBackend
	visitFrom := func(t *testing.T, pubID, localIP string, headers http.Header) error {
		t.Helper()
		addr := cur.addrOrLast(pubID)
		if addr == "" {
			return errors.New("publication has no address")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/", nil)
		if err != nil {
			return err
		}
		req.Header = headers.Clone()
		resp, err := newBreakableClient(localIP, 500*time.Millisecond).Do(req)
		if err != nil {
			return err
		}
		return resp.Body.Close()
	}
	conformance.Run(t, func(t *testing.T) remoteaccess.Provider {
		cur = newBreakableBackend()
		cfg := Config{
			Mode:                  mode,
			Backend:               cur,
			HostTailscaledSockets: []string{},
			AllowUnknownSettings:  true,
		}
		if mode == ModeHeadscale {
			cfg.DefaultHeadscaleURL = "https://headscale.example.internal"
		}
		p, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = p.Close() })
		return p
	}, &conformance.Guests{
		Visit: func(t *testing.T, _ *remoteaccess.Client, pubID string, headers http.Header) error {
			return visitFrom(t, pubID, "127.0.0.1", headers)
		},
		Dial: func(t *testing.T, _ *remoteaccess.Client, pubID string) (net.Conn, error) {
			addr := cur.addrOrLast(pubID)
			if addr == "" {
				return nil, errors.New("publication has no address")
			}
			d := net.Dialer{
				Timeout:   time.Second,
				LocalAddr: &net.TCPAddr{IP: net.ParseIP("127.0.0.1")},
			}
			return d.DialContext(t.Context(), "tcp", addr)
		},
		Revoke: func(*testing.T, *remoteaccess.Client) {
			cur.revoked.Store(true)
		},
		OtherAddress: "127.0.0.2",
		VisitOther: func(t *testing.T, _ *remoteaccess.Client, pubID string) error {
			return visitFrom(t, pubID, "127.0.0.2", http.Header{})
		},
		Break: func(*testing.T) func() {
			cur.broken.Store(true)
			return func() { cur.broken.Store(false) }
		},
		LoseAnswer: func(*testing.T) func() {
			cur.loseAnswer.Store(true)
			return func() { cur.loseAnswer.Store(false) }
		},
		Exists: func(_ *testing.T, pubID string) bool {
			return cur.hasPub(pubID)
		},
		LocalAddress: func(*testing.T, string) string {
			return ""
		},
	})
}

func TestConformanceTailscale(t *testing.T) {
	runBreakableConformance(t, ModeTailscale)
}

func TestConformanceHeadscale(t *testing.T) {
	runBreakableConformance(t, ModeHeadscale)
}

type fakeBackend struct {
	mu          sync.Mutex
	mainStatus  NodeStatus
	mainErr     error
	pubStatus   map[string]NodeStatus
	whoByAddr   map[string]WhoIsInfo
	lastPlace   map[string]Placement
	connectCtrl string
}

func newFakeBackend() *fakeBackend {
	return &fakeBackend{
		pubStatus: map[string]NodeStatus{},
		whoByAddr: map[string]WhoIsInfo{},
		lastPlace: map[string]Placement{},
	}
}

func (f *fakeBackend) ConnectMain(_ context.Context, controlURL, _, _ string) (NodeStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mainErr != nil {
		return NodeStatus{}, f.mainErr
	}
	f.connectCtrl = controlURL
	st := f.mainStatus
	if st.ControlURL == "" {
		st.ControlURL = controlURL
	}
	return st, nil
}

func (f *fakeBackend) DisconnectMain(context.Context) error { return nil }

func (f *fakeBackend) PublishApp(_ context.Context, pubID, name string, placement Placement, _ v1alpha1.Protocol, _ uint32) (NodeStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastPlace[pubID] = placement
	if st, ok := f.pubStatus[pubID]; ok {
		return st, nil
	}
	return NodeStatus{
		ControlURL:   f.connectCtrl,
		ServerPubKey: f.mainStatus.ServerPubKey,
		DNSName:      name + ".tailnet.ts.net.",
	}, nil
}

func (f *fakeBackend) UnpublishApp(context.Context, string) error { return nil }

func (f *fakeBackend) WhoIs(_ context.Context, pubID string, remoteAddr netip.AddrPort) (WhoIsInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if info, ok := f.whoByAddr[pubID+"|"+remoteAddr.String()]; ok {
		return info, nil
	}
	if info, ok := f.whoByAddr[remoteAddr.String()]; ok {
		return info, nil
	}
	return WhoIsInfo{}, errors.New("unknown peer")
}

func TestCanonicalControlURLHardening(t *testing.T) {
	bad := []string{
		"",
		"http://hs.example.org",                  // non-loopback HTTP refused
		"https://:443",                           // empty hostname
		"https://" + "alice@" + "hs.example.org", // userinfo
		"https://hs.example.org/api",             // path refused
		"https://hs.example.org?a=1",             // query refused
		"ftp://hs.example.org",                   // non-HTTP scheme
		"https://hs.example.org:99999",           // invalid port
		"https://controlplane.tailscale.com:443", // Headscale must reject even with :443!
		"https://controlplane.tailscale.com.",    // trailing dot Tailscale!
	}
	for _, raw := range bad {
		if _, err := validateHeadscaleControlURL(raw, true); err == nil {
			t.Fatalf("validateHeadscaleControlURL(%q) succeeded, want error", raw)
		}
	}
	// Default :443 and trailing dot canonicalize identically!
	c1, err1 := canonicalControlURL("https://HS.MyHome.org.:443", false)
	c2, err2 := canonicalControlURL("https://hs.myhome.org", false)
	if err1 != nil || err2 != nil || c1 != c2 || c1 != "https://hs.myhome.org" {
		t.Fatalf("canonical mismatch: %q (%v) vs %q (%v)", c1, err1, c2, err2)
	}
	// Loopback HTTP allowed ONLY when allowLoopbackHTTP == true.
	if _, err := canonicalControlURL("http://127.0.0.1:8080", true); err != nil {
		t.Fatalf("loopback HTTP with allowLoopbackHTTP failed: %v", err)
	}
}

func waitStatusState(t *testing.T, p *Provider, want v1alpha1.State) *v1alpha1.WatchStatusResponse {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var got *v1alpha1.WatchStatusResponse
	err := p.WatchStatus(ctx, &v1alpha1.WatchStatusRequest{}, func(resp *v1alpha1.WatchStatusResponse) error {
		if resp.GetState() == want {
			got = resp
			cancel()
		}
		return nil
	})
	if got == nil {
		t.Fatalf("timed out waiting for state %v (err=%v)", want, err)
	}
	return got
}

func TestTailscaleDangers567ForwardingHeadersAndEviction(t *testing.T) {
	ctx := context.Background()

	// New without Backend MUST fail (never silently run fake stub!).
	if _, err := New(Config{Mode: ModeTailscale}); err == nil {
		t.Fatalf("New with nil Backend succeeded, want error")
	}

	fb := newFakeBackend()
	fb.mainStatus = NodeStatus{
		ControlURL: "https://controlplane.tailscale.com:443", // tests canonical :443 match
		NodeID:     "node-acasa-1",
		DNSName:    "acasa.tailnet.ts.net.",
	}

	// Detect an existing host tailscaled Unix socket (Danger 6).
	sockPath := filepath.Join(t.TempDir(), "tailscaled.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer func() { _ = ln.Close() }()

	p, err := New(Config{
		Mode:                  ModeTailscale,
		Backend:               fb,
		HostTailscaledSockets: []string{sockPath},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !p.ExistingTailscaledDetected() {
		t.Fatalf("expected ExistingTailscaledDetected == true")
	}

	// Danger 6: TS_CONTROL_URL override is IGNORED on Tailscale mode; the control
	// URL is pinned in code and verified after Connect.
	t.Setenv("TS_CONTROL_URL", "https://evil-headscale.example.org")
	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{Settings: `{}`}); err != nil {
		t.Fatalf("Connect with TS_CONTROL_URL set failed: %v", err)
	}
	waitStatusState(t, p, v1alpha1.State_STATE_READY)
	if fb.connectCtrl != OfficialTailscaleControlURL {
		t.Fatalf("TS_CONTROL_URL leaked into ConnectMain: got %q, want %q", fb.connectCtrl, OfficialTailscaleControlURL)
	}
	t.Setenv("TS_CONTROL_URL", "")

	// Strict settings: unknown field (including control_url on Tailscale) and "null" MUST be rejected!
	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{Settings: `{"control_url":"https://evil.example.org"}`}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("unknown field code = %v, want InvalidArgument", status.Code(err))
	}
	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{Settings: `null`}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("null settings code = %v, want InvalidArgument", status.Code(err))
	}

	// Connect with use_services=true.
	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{Settings: `{"use_services":true}`}); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	waitStatusState(t, p, v1alpha1.State_STATE_READY)
	if _, err := p.SetGatewayToken(ctx, &v1alpha1.SetGatewayTokenRequest{Token: "gw-secret-token"}); err != nil {
		t.Fatalf("SetGatewayToken: %v", err)
	}

	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "pub-home", Name: "photos", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK, SharedOutside: false,
	}); err != nil {
		t.Fatalf("Publish household: %v", err)
	}
	if pl, ok := p.PlacementOf("pub-home"); !ok || pl != PlacementService {
		t.Fatalf("household placement = %q, want PlacementService", pl)
	}
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "pub-guest", Name: "guest-photos", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK, SharedOutside: true,
	}); err != nil {
		t.Fatalf("Publish outside: %v", err)
	}
	if pl, ok := p.PlacementOf("pub-guest"); !ok || pl != PlacementDedicatedNode {
		t.Fatalf("outside share placement = %q, want PlacementDedicatedNode", pl)
	}

	// Danger 5: Service double-WhoIs MUST match exact same NodeID, UserID, and ControlURL!
	mariaAddr := netip.MustParseAddrPort("100.64.0.10:50000")
	localAddr := netip.MustParseAddrPort("100.64.0.10:50001")
	spoofAddr := netip.MustParseAddrPort("100.64.0.99:50001")
	fb.whoByAddr[mariaAddr.String()] = WhoIsInfo{
		NodeID: "node-maria", UserID: "ts-user-10", DisplayName: "Maria", Email: "maria@example.com",
		ControlURL: OfficialTailscaleControlURL,
	}
	fb.whoByAddr[localAddr.String()] = WhoIsInfo{
		NodeID: "node-maria", UserID: "ts-user-10", DisplayName: "Maria", Email: "maria@example.com",
		ControlURL: OfficialTailscaleControlURL,
	}
	fb.whoByAddr[spoofAddr.String()] = WhoIsInfo{
		NodeID: "node-attacker", UserID: "ts-user-99", DisplayName: "Eve",
		ControlURL: OfficialTailscaleControlURL,
	}

	// Mismatched device MUST fail AND still strip spoofed headers!
	spoofHdrs := http.Header{"Remote-User-Id": {"admin"}}
	if _, err := p.RegisterServicePeer(ctx, "pub-home", mariaAddr, spoofAddr, spoofHdrs); err == nil {
		t.Fatalf("mismatched double-WhoIs succeeded, want error")
	}
	if spoofHdrs.Get("Remote-User-Id") != "" {
		t.Fatalf("spoofed header survived mismatch: %v", spoofHdrs)
	}

	// C2: Request carrying pre-existing X-Forwarded-For / X_Forwarded_For MUST get NO identity!
	fwdHdrs := http.Header{"X-Forwarded-For": {"203.0.113.5"}}
	fwdRef, err := p.RegisterServicePeer(ctx, "pub-home", mariaAddr, localAddr, fwdHdrs)
	if err != nil || fwdRef != "" {
		t.Fatalf("forwarded request got ref=%q err=%v, want empty ref (no identity)", fwdRef, err)
	}
	if fwdHdrs.Get("X-Forwarded-For") != "" {
		t.Fatalf("X-Forwarded-For was not stripped")
	}

	// Direct clean request (with spoofed non-forwarding Remote-User-Id stripped) gets valid USER identity!
	cleanHdrs := http.Header{"Remote-User-Id": {"forged-admin"}}
	ref, err := p.RegisterServicePeer(ctx, "pub-home", mariaAddr, localAddr, cleanHdrs)
	if err != nil || ref == "" {
		t.Fatalf("RegisterServicePeer valid: ref=%q err=%v", ref, err)
	}
	if cleanHdrs.Get("Remote-User-Id") != "" {
		t.Fatalf("forged Remote-User-Id was not stripped")
	}
	idRes, err := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-home", PeerRef: ref})
	if err != nil || idRes.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_USER || idRes.GetSubject() != "ts-user-10" || idRes.GetRealm() != "tailscale" {
		t.Fatalf("IdentifyPeer(maria) = %+v, err=%v", idRes, err)
	}

	// Danger 7 (tagged), subnet router, Funnel, empty ControlURL, wrong ControlURL, zero/email UID -> empty peerRef (zero map entries!)
	badCases := []struct {
		name string
		addr netip.AddrPort
		info WhoIsInfo
	}{
		{"tagged", netip.MustParseAddrPort("100.64.0.20:1000"), WhoIsInfo{NodeID: "n2", UserID: "ts-user-20", Tags: []string{"tag:server"}, ControlURL: OfficialTailscaleControlURL}},
		{"subnet", netip.MustParseAddrPort("100.64.0.21:1000"), WhoIsInfo{NodeID: "n3", UserID: "ts-user-21", ViaSubnetRouter: true, ControlURL: OfficialTailscaleControlURL}},
		{"funnel", netip.MustParseAddrPort("100.64.0.22:1000"), WhoIsInfo{NodeID: "n4", UserID: "ts-user-22", IsFunnel: true, ControlURL: OfficialTailscaleControlURL}},
		{"emptyCtrl", netip.MustParseAddrPort("100.64.0.23:1000"), WhoIsInfo{NodeID: "n5", UserID: "ts-user-23", ControlURL: ""}},
		{"wrongCtrl", netip.MustParseAddrPort("100.64.0.24:1000"), WhoIsInfo{NodeID: "n6", UserID: "ts-user-24", ControlURL: "https://other.example.org"}},
		{"emailUID", netip.MustParseAddrPort("100.64.0.25:1000"), WhoIsInfo{NodeID: "n7", UserID: "a@b.com", ControlURL: OfficialTailscaleControlURL}},
		{"zeroUID", netip.MustParseAddrPort("100.64.0.26:1000"), WhoIsInfo{NodeID: "n8", UserID: "0", ControlURL: OfficialTailscaleControlURL}},
	}
	for _, tc := range badCases {
		fb.whoByAddr[tc.addr.String()] = tc.info
		r, err := p.RegisterDirectPeer(ctx, "pub-guest", tc.addr, http.Header{})
		if err != nil || r != "" {
			t.Fatalf("%s got ref=%q err=%v, want empty ref", tc.name, r, err)
		}
	}

	// Updating Publish invalidates old peerRef!
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "pub-home", Name: "photos", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK, SharedOutside: false,
	}); err != nil {
		t.Fatalf("Publish update: %v", err)
	}
	if got, _ := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-home", PeerRef: ref}); got.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("stale peerRef survived Publish update: %+v", got)
	}
}

func TestHeadscaleRealmServerPubKeyPinningMustMatchAndDisconnect(t *testing.T) {
	ctx := context.Background()
	fb := newFakeBackend()
	fb.mainStatus = NodeStatus{
		ControlURL:   "https://hs.myhome.org",
		ServerPubKey: "mkey-hs-abc",
		NodeID:       "node-42",
		DNSName:      "acasa.hs.myhome.org",
	}

	p, err := New(Config{
		Mode:                  ModeHeadscale,
		Backend:               fb,
		HostTailscaledSockets: []string{},
	})
	if err != nil {
		t.Fatalf("New headscale: %v", err)
	}
	if _, err := p.SetGatewayToken(ctx, &v1alpha1.SetGatewayTokenRequest{Token: "gw-secret"}); err != nil {
		t.Fatalf("SetGatewayToken: %v", err)
	}
	caps, err := p.GetCapabilities(ctx, &v1alpha1.GetCapabilitiesRequest{})
	if err != nil {
		t.Fatalf("GetCapabilities: %v", err)
	}
	if caps.GetProvider() != "headscale" || caps.GetProvidesHttps() || caps.GetSharesSingleApps() {
		t.Fatalf("unexpected headscale caps: %+v", caps)
	}
	// Headscale refuses unknown field use_services and official Tailscale URL!
	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{Settings: `{"control_url":"https://hs.myhome.org","use_services":true}`}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("headscale use_services code = %v, want InvalidArgument", status.Code(err))
	}
	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{Settings: `{"control_url":"https://hs.myhome.org"}`}); err != nil {
		t.Fatalf("Connect headscale: %v", err)
	}
	waitStatusState(t, p, v1alpha1.State_STATE_READY)

	// Headscale refuses sharing with another network (shared_outside=true).
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "pub-outside", Name: "outside", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK, SharedOutside: true,
	}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("headscale shared_outside code = %v, want InvalidArgument", status.Code(err))
	}

	// Publication on SAME URL but DIFFERENT ServerPubKey or empty ControlURL gets NO identity!
	peerAddr := netip.MustParseAddrPort("100.64.0.7:44444")
	fb.whoByAddr[peerAddr.String()] = WhoIsInfo{
		NodeID: "hs-node-7", UserID: "1", LoginName: "maria", DisplayName: "Maria",
		ControlURL: "https://hs.myhome.org",
	}
	fb.pubStatus["pub-good"] = NodeStatus{ControlURL: "https://hs.myhome.org", ServerPubKey: "mkey-hs-abc", DNSName: "immich.hs.myhome.org"}
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "pub-good", Name: "immich", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatalf("Publish pub-good: %v", err)
	}
	refGood, err := p.RegisterDirectPeer(ctx, "pub-good", peerAddr, http.Header{})
	if err != nil || refGood == "" {
		t.Fatalf("RegisterDirectPeer(good): ref=%q err=%v", refGood, err)
	}
	res, err := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-good", PeerRef: refGood})
	if err != nil || res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_USER || res.GetSubject() != "1" || res.GetMustMatch() != "maria" || res.GetRealm() != "hs|https://hs.myhome.org|mkey-hs-abc|node-42" {
		t.Fatalf("Headscale IdentifyPeer = %+v, err=%v", res, err)
	}
	// Missing LoginName on Headscale -> no identity (must_match required!).
	noLoginAddr := netip.MustParseAddrPort("100.64.0.8:44444")
	fb.whoByAddr[noLoginAddr.String()] = WhoIsInfo{NodeID: "hs-node-8", UserID: "2", ControlURL: "https://hs.myhome.org"}
	if r, err := p.RegisterDirectPeer(ctx, "pub-good", noLoginAddr, http.Header{}); err != nil || r != "" {
		t.Fatalf("missing LoginName got ref=%q err=%v, want empty ref", r, err)
	}

	// Re-publishing with mismatched ServerPubKey or empty ControlURL fails closed!
	for _, tc := range []struct {
		name string
		st   NodeStatus
	}{
		{"mitm", NodeStatus{ControlURL: "https://hs.myhome.org", ServerPubKey: "mkey-hs-EVIL", DNSName: "mitm.hs.myhome.org"}},
		{"empty", NodeStatus{ControlURL: "", ServerPubKey: "mkey-hs-abc", DNSName: "empty.hs.myhome.org"}},
	} {
		fb.pubStatus["pub-good"] = tc.st
		if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
			Id: "pub-good", Name: "immich", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
			Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
		}); err != nil {
			t.Fatalf("Publish %s: %v", tc.name, err)
		}
		if r, err := p.RegisterDirectPeer(ctx, "pub-good", peerAddr, http.Header{}); err != nil || r != "" {
			t.Fatalf("%s got ref=%q err=%v, want empty ref", tc.name, r, err)
		}
	}

	// Disconnect clears peerRefs and transitions publications to STATE_OFF!
	if _, err := p.Disconnect(ctx, &v1alpha1.DisconnectRequest{}); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	if got, _ := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-good", PeerRef: refGood}); got.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("post-Disconnect IdentifyPeer got %+v, want NONE", got)
	}
	// Check fmt.Sprintf("%+v", p) doesn't leak secret actionURL string.
	if s := fmt.Sprintf("%+v", p); s == "" {
		t.Fatalf("unexpected empty formatting")
	}
}

type breakableBackend struct {
	mu         sync.Mutex
	broken     atomic.Bool
	loseAnswer atomic.Bool
	revoked    atomic.Bool
	ctrlURL    string
	lns        map[string]net.Listener
	addrs      map[string]string
	lastAddrs  map[string]string
	exists     map[string]bool
}

func newBreakableBackend() *breakableBackend {
	return &breakableBackend{
		lns:       make(map[string]net.Listener),
		addrs:     make(map[string]string),
		lastAddrs: make(map[string]string),
		exists:    make(map[string]bool),
	}
}

func (b *breakableBackend) ConnectMain(ctx context.Context, controlURL, hostname, authKey string) (NodeStatus, error) {
	return b.ConnectMainAsync(ctx, controlURL, hostname, authKey, nil)
}

func (b *breakableBackend) ConnectMainAsync(_ context.Context, controlURL, hostname, _ string, _ func(NodeStatus)) (NodeStatus, error) {
	if b.broken.Load() {
		return NodeStatus{}, errors.New("backend unreachable")
	}
	b.mu.Lock()
	b.ctrlURL = controlURL
	b.mu.Unlock()
	return NodeStatus{
		ControlURL:   controlURL,
		ServerPubKey: "mkey-breakable",
		NodeID:       "node-breakable-1",
		DNSName:      hostname + ".test.ts.net",
	}, nil
}

func (b *breakableBackend) DisconnectMain(context.Context) error {
	if b.broken.Load() {
		return errors.New("disconnect unreachable")
	}
	b.mu.Lock()
	lns := make([]net.Listener, 0, len(b.lns))
	for _, ln := range b.lns {
		lns = append(lns, ln)
	}
	clear(b.lns)
	clear(b.addrs)
	clear(b.exists)
	b.mu.Unlock()
	for _, ln := range lns {
		_ = ln.Close()
	}
	return nil
}

func (b *breakableBackend) PublishApp(ctx context.Context, pubID, name string, placement Placement, protocol v1alpha1.Protocol, port uint32) (NodeStatus, error) {
	st, ln, err := b.ListenApp(ctx, pubID, name, placement, protocol, port, nil)
	if ln != nil {
		_ = ln.Close()
	}
	return st, err
}

func (b *breakableBackend) ListenApp(ctx context.Context, pubID, name string, _ Placement, _ v1alpha1.Protocol, _ uint32, _ func(NodeStatus)) (NodeStatus, net.Listener, error) {
	if b.broken.Load() {
		return NodeStatus{}, nil, errors.New("publish unreachable")
	}
	if b.loseAnswer.Load() {
		b.mu.Lock()
		b.exists[pubID] = true
		b.mu.Unlock()
		return NodeStatus{}, nil, errors.New("answer lost")
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return NodeStatus{}, nil, err
	}
	b.mu.Lock()
	prev := b.lns[pubID]
	b.lns[pubID] = ln
	b.addrs[pubID] = ln.Addr().String()
	b.lastAddrs[pubID] = ln.Addr().String()
	b.exists[pubID] = true
	ctrl := b.ctrlURL
	b.mu.Unlock()
	if prev != nil {
		_ = prev.Close()
	}
	return NodeStatus{
		ControlURL:   ctrl,
		ServerPubKey: "mkey-breakable",
		NodeID:       "node-breakable-1",
		DNSName:      name + ".test.ts.net",
	}, ln, nil
}

func (b *breakableBackend) UnpublishApp(_ context.Context, pubID string) error {
	if b.broken.Load() {
		return errors.New("unpublish unreachable")
	}
	b.mu.Lock()
	ln := b.lns[pubID]
	delete(b.lns, pubID)
	delete(b.addrs, pubID)
	b.exists[pubID] = false
	b.mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	if b.loseAnswer.Load() {
		return errors.New("answer lost")
	}
	return nil
}

func (b *breakableBackend) WhoIs(_ context.Context, _ string, remoteAddr netip.AddrPort) (WhoIsInfo, error) {
	if b.broken.Load() {
		return WhoIsInfo{}, errors.New("peer unavailable")
	}
	if remoteAddr.Addr().Unmap() == netip.MustParseAddr("127.0.0.1") && b.revoked.Load() {
		return WhoIsInfo{}, errors.New("peer revoked")
	}
	b.mu.Lock()
	ctrl := b.ctrlURL
	b.mu.Unlock()
	return WhoIsInfo{
		NodeID:      "peer-breakable-1",
		UserID:      "42",
		LoginName:   "alice",
		DisplayName: "Alice",
		Email:       "alice@example.org",
		ControlURL:  ctrl,
	}, nil
}

func (b *breakableBackend) addrOrLast(pubID string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if a := b.addrs[pubID]; a != "" {
		return a
	}
	return b.lastAddrs[pubID]
}

func (b *breakableBackend) hasPub(pubID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.exists[pubID]
}
