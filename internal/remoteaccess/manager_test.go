package remoteaccess_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/accounts"
	ra "github.com/acasaorg/acasa/internal/remoteaccess"
	sdk "github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

type stubProvider struct {
	mu           sync.Mutex
	providerName string
	audiences    []v1alpha1.Audience
	bestIdentity v1alpha1.IdentityKind
	managesDevs  bool
	state        v1alpha1.State
	realm        string
	actionURL    string
	token        string
	publishErr   error
	identifyResp *v1alpha1.IdentifyPeerResponse
	identifyErr  error
	onIdentify   func()
	watchers     map[chan struct{}]struct{}
	tokenCount   atomic.Int32
}

func newStubProvider(name string, audiences ...v1alpha1.Audience) *stubProvider {
	return &stubProvider{
		providerName: name,
		audiences:    audiences,
		bestIdentity: v1alpha1.IdentityKind_IDENTITY_KIND_USER,
		state:        v1alpha1.State_STATE_OFF,
		watchers:     make(map[chan struct{}]struct{}),
	}
}

func (s *stubProvider) GetCapabilities(context.Context, *v1alpha1.GetCapabilitiesRequest) (*v1alpha1.GetCapabilitiesResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &v1alpha1.GetCapabilitiesResponse{
		Provider:         s.providerName,
		SharesSingleApps: true,
		ProvidesHttps:    true,
		Audiences:        s.audiences,
		Protocols:        []v1alpha1.Protocol{v1alpha1.Protocol_PROTOCOL_HTTP, v1alpha1.Protocol_PROTOCOL_TCP},
		BestIdentity:     s.bestIdentity,
		SettingsSchema:   `{"type":"object"}`,
		ManagesDevices:   s.managesDevs,
	}, nil
}

func (s *stubProvider) SetGatewayToken(_ context.Context, req *v1alpha1.SetGatewayTokenRequest) (*v1alpha1.SetGatewayTokenResponse, error) {
	s.mu.Lock()
	s.token = req.GetToken()
	s.mu.Unlock()
	s.tokenCount.Add(1)
	return &v1alpha1.SetGatewayTokenResponse{}, nil
}

func (s *stubProvider) Connect(context.Context, *v1alpha1.ConnectRequest) (*v1alpha1.ConnectResponse, error) {
	s.mu.Lock()
	s.state = v1alpha1.State_STATE_READY
	s.realm = s.providerName + ":home.net"
	s.notifyLocked()
	s.mu.Unlock()
	return &v1alpha1.ConnectResponse{}, nil
}

func (s *stubProvider) Disconnect(context.Context, *v1alpha1.DisconnectRequest) (*v1alpha1.DisconnectResponse, error) {
	s.mu.Lock()
	s.state = v1alpha1.State_STATE_OFF
	s.realm = ""
	s.notifyLocked()
	s.mu.Unlock()
	return &v1alpha1.DisconnectResponse{}, nil
}

func (s *stubProvider) WatchStatus(ctx context.Context, _ *v1alpha1.WatchStatusRequest, send func(*v1alpha1.WatchStatusResponse) error) error {
	ch := make(chan struct{}, 1)
	s.mu.Lock()
	s.watchers[ch] = struct{}{}
	snap := &v1alpha1.WatchStatusResponse{State: s.state, Realm: s.realm, ActionUrl: s.actionURL}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.watchers, ch)
		s.mu.Unlock()
	}()
	if err := send(snap); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
			s.mu.Lock()
			next := &v1alpha1.WatchStatusResponse{State: s.state, Realm: s.realm, ActionUrl: s.actionURL}
			s.mu.Unlock()
			if err := send(next); err != nil {
				return err
			}
		}
	}
}

func (s *stubProvider) Publish(context.Context, *v1alpha1.PublishRequest) (*v1alpha1.PublishResponse, error) {
	s.mu.Lock()
	err := s.publishErr
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &v1alpha1.PublishResponse{}, nil
}

func (s *stubProvider) Unpublish(context.Context, *v1alpha1.UnpublishRequest) (*v1alpha1.UnpublishResponse, error) {
	return &v1alpha1.UnpublishResponse{}, nil
}

func (s *stubProvider) IdentifyPeer(context.Context, *v1alpha1.IdentifyPeerRequest) (*v1alpha1.IdentifyPeerResponse, error) {
	s.mu.Lock()
	resp, err, hook := s.identifyResp, s.identifyErr, s.onIdentify
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}, nil
	}
	return resp, nil
}

func (s *stubProvider) MakeDevice(context.Context, *v1alpha1.MakeDeviceRequest) (*v1alpha1.MakeDeviceResponse, error) {
	s.mu.Lock()
	ok := s.managesDevs
	s.mu.Unlock()
	if !ok {
		return nil, status.Error(codes.Unimplemented, "no devices")
	}
	return &v1alpha1.MakeDeviceResponse{Subject: "dev-1", Settings: "[Interface]"}, nil
}

func (s *stubProvider) SetDevices(context.Context, *v1alpha1.SetDevicesRequest) (*v1alpha1.SetDevicesResponse, error) {
	s.mu.Lock()
	ok := s.managesDevs
	s.mu.Unlock()
	if !ok {
		return nil, status.Error(codes.Unimplemented, "no devices")
	}
	return &v1alpha1.SetDevicesResponse{}, nil
}

func (s *stubProvider) notifyLocked() {
	for ch := range s.watchers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (s *stubProvider) currentToken() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token
}

func startStub(t *testing.T, sock string, p sdk.Provider) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = sdk.ServeWithOptions(ctx, sock, p, sdk.ServeConfig{StopTimeout: 200 * time.Millisecond})
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return func() {
		cancel()
		<-done
	}
}

func openWithRetry(t *testing.T, cfg ra.Config) *ra.Manager {
	t.Helper()
	var mgr *ra.Manager
	var err error
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(15 * time.Millisecond) {
		mgr, err = ra.Open(t.Context(), cfg)
		if err == nil {
			t.Cleanup(func() { _ = mgr.Close() })
			return mgr
		}
	}
	t.Fatalf("Open: %v", err)
	return nil
}

func TestManagerLifecycleVerifyRequestRealmAndAudienceGuards(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "provider.sock")
	stub := newStubProvider("pangolin",
		v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
		v1alpha1.Audience_AUDIENCE_INTERNET,
	)
	startStub(t, sock, stub)

	readyCh := make(chan ra.StatusSnapshot, 8)
	mgr := openWithRetry(t, ra.Config{
		SocketPath: sock,
		Provider:   "pangolin",
		OnStatus: func(s ra.StatusSnapshot) {
			if s.State == v1alpha1.State_STATE_READY {
				select {
				case readyCh <- s:
				default:
				}
			}
		},
	})

	// C2: First-time Publish(PRIVATE_NETWORK) that FAILS must NOT insert PRIVATE_NETWORK into m.pubs!
	stub.mu.Lock()
	stub.publishErr = status.Error(codes.Unavailable, "boom")
	stub.mu.Unlock()
	if err := mgr.Publish(t.Context(), ra.PublishSpec{
		ID: "failed-app", Name: "failed", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err == nil {
		t.Fatal("expected Publish error")
	}
	stub.mu.Lock()
	stub.publishErr = nil
	stub.identifyResp = &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "usr-42", DisplayName: "Maria", Realm: "pangolin:home.net",
	}
	stub.mu.Unlock()
	gotFailed, err := mgr.VerifyRequest(t.Context(), "failed-app", http.Header{
		sdk.HeaderGatewayToken: {stub.currentToken()},
		sdk.HeaderPeerRef:      {"ref-1"},
	})
	if err != nil || gotFailed.Kind != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("failed first Publish still trusted caller: %+v err=%v", gotFailed, err)
	}

	// Publish immich BEFORE Connect (WatchStatus has STATE_OFF and empty Realm) -> C1 MUST fail closed (NONE)!
	if err := mgr.Publish(t.Context(), ra.PublishSpec{
		ID: "immich", Name: "immich", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	beforeReady, err := mgr.VerifyRequest(t.Context(), "immich", http.Header{
		sdk.HeaderGatewayToken: {stub.currentToken()},
		sdk.HeaderPeerRef:      {"ref-before-ready"},
	})
	if err != nil || beforeReady.Kind != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("C1: VerifyRequest trusted caller before STATE_READY/Realm: %+v", beforeReady)
	}

	// Connect and wait for WatchStatus READY + Realm.
	if err := mgr.Connect(t.Context(), `{}`); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	select {
	case st := <-readyCh:
		if st.Realm != "pangolin:home.net" {
			t.Fatalf("realm = %q", st.Realm)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("did not observe READY status via WatchStatus")
	}

	// 1. Forged token & underscore headers MUST fail and strip everything!
	badHdrs := http.Header{
		sdk.HeaderGatewayToken: {"forged-token"},
		sdk.HeaderPeerRef:      {"ref-1"},
		"Remote_User":          {"attacker"},
		"X-Forwarded-For":      {"1.2.3.4"},
	}
	if _, err := mgr.VerifyRequest(t.Context(), "immich", badHdrs); !errors.Is(err, ra.ErrUntrustedRequest) {
		t.Fatalf("forged token got %v, want ErrUntrustedRequest", err)
	}
	if len(badHdrs) != 0 {
		t.Fatalf("headers not stripped on error: %+v", badHdrs)
	}

	// 2. Valid gateway token + matching Realm -> accounts.Peer!
	okHdrs := http.Header{
		sdk.HeaderGatewayToken: {stub.currentToken()},
		sdk.HeaderPeerRef:      {"ref-live"},
		"Remote-User":          {"spoofed"},
	}
	caller, err := mgr.VerifyRequest(t.Context(), "immich", okHdrs)
	if err != nil {
		t.Fatalf("VerifyRequest: %v", err)
	}
	if len(okHdrs) != 0 {
		t.Fatalf("headers leaked to app: %+v", okHdrs)
	}
	peer, canSignIn := caller.AccountPeer()
	if !canSignIn || peer.Kind != accounts.User || peer.Subject != "usr-42" || peer.Realm != "pangolin:home.net" || peer.Provider != "pangolin" {
		t.Fatalf("unexpected AccountPeer: %+v ok=%t", peer, canSignIn)
	}

	// 3. Mismatched realm from IdentifyPeer -> NONE!
	stub.mu.Lock()
	stub.identifyResp = &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "usr-42", Realm: "pangolin:other.net",
	}
	stub.mu.Unlock()
	wrongRealm, _ := mgr.VerifyRequest(t.Context(), "immich", http.Header{
		sdk.HeaderGatewayToken: {stub.currentToken()},
		sdk.HeaderPeerRef:      {"ref-live"},
	})
	if wrongRealm.Kind != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("wrong realm accepted: %+v", wrongRealm)
	}

	// 4. I1: Email-like or nil-UUID subject MUST NOT sign in!
	stub.mu.Lock()
	stub.identifyResp = &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "00000000-0000-0000-0000-000000000000", DisplayName: "Maria", Realm: "pangolin:home.net",
	}
	stub.mu.Unlock()
	nilUUID, _ := mgr.VerifyRequest(t.Context(), "immich", http.Header{
		sdk.HeaderGatewayToken: {stub.currentToken()}, sdk.HeaderPeerRef: {"ref"},
	})
	if nilUUID.Kind != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("nil-UUID subject got %+v, want NONE", nilUUID)
	}

	stub.mu.Lock()
	stub.identifyResp = &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "maria@example.org", DisplayName: "Maria", Realm: "pangolin:home.net",
	}
	stub.mu.Unlock()
	emailSub, _ := mgr.VerifyRequest(t.Context(), "immich", http.Header{
		sdk.HeaderGatewayToken: {stub.currentToken()}, sdk.HeaderPeerRef: {"ref"},
	})
	if emailSub.Kind != v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY {
		t.Fatalf("email subject got %+v, want NAME_ONLY", emailSub)
	}

	// 5. Halfway-failed transition PRIVATE -> INTERNET immediately downgrades signing identity!
	stub.mu.Lock()
	stub.identifyResp = &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "usr-42", DisplayName: "Maria", Realm: "pangolin:home.net",
	}
	stub.publishErr = status.Error(codes.Unavailable, "api timeout")
	stub.mu.Unlock()
	if err := mgr.Publish(t.Context(), ra.PublishSpec{
		ID: "immich", Name: "immich", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_INTERNET,
	}); err == nil {
		t.Fatal("expected Publish error")
	}
	downgraded, err := mgr.VerifyRequest(t.Context(), "immich", http.Header{
		sdk.HeaderGatewayToken: {stub.currentToken()}, sdk.HeaderPeerRef: {"ref-live"},
	})
	if err != nil || downgraded.Kind != v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY {
		t.Fatalf("expected NAME_ONLY after failed audience downgrade, got %+v err=%v", downgraded, err)
	}

	// 6. I2: Unpublish racing with IdentifyPeer MUST return NONE (never NAME_ONLY)!
	stub.mu.Lock()
	stub.publishErr = nil
	stub.mu.Unlock()
	if err := mgr.Publish(t.Context(), ra.PublishSpec{
		ID: "notes", Name: "notes", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}
	stub.mu.Lock()
	stub.onIdentify = func() {
		_ = mgr.Unpublish(t.Context(), "notes")
	}
	stub.mu.Unlock()
	afterUnpub, _ := mgr.VerifyRequest(t.Context(), "notes", http.Header{
		sdk.HeaderGatewayToken: {stub.currentToken()}, sdk.HeaderPeerRef: {"ref-live"},
	})
	if afterUnpub.Kind != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("Unpublish during IdentifyPeer got %+v, want NONE", afterUnpub)
	}
}

func TestManagerReconnectRotatesTokenClearsStalePubsAndRedactsActionURL(t *testing.T) {
	// I4: ActionURL redaction check.
	snap := ra.StatusSnapshot{
		Connected: true,
		Provider:  "tailscale",
		ActionURL: "https://login.tailscale.com/a/super-secret-signin",
		Publications: []ra.PublicationStatus{
			{ID: "app1", ActionURL: "https://login.tailscale.com/a/pub-secret"},
		},
	}
	if s := fmt.Sprintf("%v %+v", snap, snap); strings.Contains(s, "super-secret") || strings.Contains(s, "pub-secret") {
		t.Fatalf("ActionURL leaked via fmt: %s", s)
	}
	if s := snap.LogValue().String(); strings.Contains(s, "super-secret") {
		t.Fatalf("ActionURL leaked via slog: %s", s)
	}

	// Reserved provider name rejected on Open (I1).
	badSock := filepath.Join(t.TempDir(), "reserved.sock")
	startStub(t, badSock, newStubProvider("password", v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK))
	time.Sleep(50 * time.Millisecond)
	if _, err := ra.Open(t.Context(), ra.Config{SocketPath: badSock, Provider: "password"}); err == nil {
		t.Fatal("accepted reserved provider name 'password'")
	}

	// BestIdentity ceiling + Device management + Reconnect rotation.
	sock := filepath.Join(t.TempDir(), "reconn.sock")
	stub1 := newStubProvider("wireguard", v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK)
	stub1.bestIdentity = v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE
	stub1.managesDevs = true
	stop1 := startStub(t, sock, stub1)

	mgr := openWithRetry(t, ra.Config{
		SocketPath:     sock,
		Provider:       "wireguard",
		ReconnectDelay: 30 * time.Millisecond,
	})
	if err := mgr.Connect(t.Context(), `{}`); err != nil {
		t.Fatal(err)
	}
	// Never widens reach.
	if err := mgr.Publish(t.Context(), ra.PublishSpec{
		ID: "blog", Name: "blog", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_INTERNET,
	}); !errors.Is(err, ra.ErrUnsupportedFeature) {
		t.Fatalf("unsupported audience got %v, want ErrUnsupportedFeature", err)
	}
	if _, err := mgr.MakeDevice(t.Context(), 1); err != nil {
		t.Fatalf("MakeDevice: %v", err)
	}
	if err := mgr.Publish(t.Context(), ra.PublishSpec{
		ID: "app1", Name: "app1", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}

	// Wait until WatchStatus delivers realm, then verify BestIdentity=DEVICE blocks USER!
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(15 * time.Millisecond) {
		if mgr.Status().Realm != "" {
			break
		}
	}
	stub1.mu.Lock()
	stub1.identifyResp = &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "usr-1", DisplayName: "Bob", Realm: "wireguard:home.net",
	}
	stub1.mu.Unlock()
	capped, _ := mgr.VerifyRequest(t.Context(), "app1", http.Header{
		sdk.HeaderGatewayToken: {stub1.currentToken()}, sdk.HeaderPeerRef: {"ref"},
	})
	if capped.Kind != v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY {
		t.Fatalf("BestIdentity=DEVICE allowed USER: %+v", capped)
	}

	token1 := stub1.currentToken()
	stop1()
	stub2 := newStubProvider("wireguard", v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK)
	stub2.bestIdentity = v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE
	stub2.managesDevs = true
	startStub(t, sock, stub2)

	reconnected := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		if stub2.tokenCount.Load() > 0 && mgr.Status().Connected {
			reconnected = true
			break
		}
	}
	if !reconnected {
		t.Fatal("Manager did not reconnect after plugin restart")
	}
	token2 := stub2.currentToken()
	if token2 == "" || token2 == token1 {
		t.Fatalf("expected rotated gateway token, got token1=%q token2=%q", token1, token2)
	}
	// C4: Reconnect cleared stale status Realm & stale m.pubs!
	if mgr.Status().Realm != "" {
		t.Fatalf("stale Realm survived reconnect: %q", mgr.Status().Realm)
	}
	if _, err := mgr.VerifyRequest(t.Context(), "app1", http.Header{sdk.HeaderGatewayToken: {token1}}); !errors.Is(err, ra.ErrUntrustedRequest) {
		t.Fatalf("stale pre-restart token accepted: %v", err)
	}

	// Double Close is safe and idempotent.
	if err := mgr.Close(); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Close(); err != nil {
		t.Fatal(err)
	}
}
