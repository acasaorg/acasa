package remoteaccess_test

import (
	"context"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

	ra "github.com/acasaorg/acasa/internal/remoteaccess"
	sdk "github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

const (
	privateNetwork = v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK
	internet       = v1alpha1.Audience_AUDIENCE_INTERNET
	overHTTP       = v1alpha1.Protocol_PROTOCOL_HTTP
	overTCP        = v1alpha1.Protocol_PROTOCOL_TCP
	ready          = v1alpha1.State_STATE_READY
	failed         = v1alpha1.State_STATE_FAILED
)

// barePlugin is a plugin that doesn't use the server of the SDK. That one
// checks a lot itself, so behind it, nobody would notice that a check of the
// manager is missing. Each function replaces an answer; nil keeps the usual one.
type barePlugin struct {
	v1alpha1.UnimplementedRemoteAccessProviderServer

	mu      sync.Mutex
	name    string
	token   string
	tokens  int
	now     *v1alpha1.WatchStatusResponse
	changed chan struct{}

	capabilities func(context.Context)
	publish      func(context.Context, *v1alpha1.PublishRequest) error
	unpublish    func(context.Context, *v1alpha1.UnpublishRequest) error
	disconnect   func(context.Context) error
	identify     func() *v1alpha1.IdentifyPeerResponse
}

func newBarePlugin(name string) *barePlugin {
	return &barePlugin{
		name: name, changed: make(chan struct{}),
		now: &v1alpha1.WatchStatusResponse{State: ready, Realm: "home"},
		identify: func() *v1alpha1.IdentifyPeerResponse {
			return &v1alpha1.IdentifyPeerResponse{
				Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "1001", DisplayName: "Maria", Realm: "home", Device: "phone",
			}
		},
	}
}

func (p *barePlugin) GetCapabilities(ctx context.Context, _ *v1alpha1.GetCapabilitiesRequest) (*v1alpha1.GetCapabilitiesResponse, error) {
	if p.capabilities != nil {
		p.capabilities(ctx)
	}
	return &v1alpha1.GetCapabilitiesResponse{
		Provider: p.name, Audiences: []v1alpha1.Audience{privateNetwork, internet},
		Protocols: []v1alpha1.Protocol{overHTTP, overTCP}, BestIdentity: v1alpha1.IdentityKind_IDENTITY_KIND_USER, ManagesDevices: true,
	}, nil
}

func (p *barePlugin) SetGatewayToken(_ context.Context, req *v1alpha1.SetGatewayTokenRequest) (*v1alpha1.SetGatewayTokenResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.token = req.GetToken()
	p.tokens++
	return &v1alpha1.SetGatewayTokenResponse{}, nil
}

func (p *barePlugin) Connect(context.Context, *v1alpha1.ConnectRequest) (*v1alpha1.ConnectResponse, error) {
	return &v1alpha1.ConnectResponse{}, nil
}

func (p *barePlugin) Disconnect(ctx context.Context, _ *v1alpha1.DisconnectRequest) (*v1alpha1.DisconnectResponse, error) {
	if p.disconnect != nil {
		return &v1alpha1.DisconnectResponse{}, p.disconnect(ctx)
	}
	return &v1alpha1.DisconnectResponse{}, nil
}

func (p *barePlugin) WatchStatus(_ *v1alpha1.WatchStatusRequest, stream grpc.ServerStreamingServer[v1alpha1.WatchStatusResponse]) error {
	for {
		p.mu.Lock()
		now, changed := p.now, p.changed
		p.mu.Unlock()
		if err := stream.Send(now); err != nil {
			return err
		}
		select {
		case <-changed:
		case <-stream.Context().Done():
			return stream.Context().Err()
		}
	}
}

func (p *barePlugin) Publish(ctx context.Context, req *v1alpha1.PublishRequest) (*v1alpha1.PublishResponse, error) {
	if p.publish != nil {
		return &v1alpha1.PublishResponse{}, p.publish(ctx, req)
	}
	return &v1alpha1.PublishResponse{}, nil
}

func (p *barePlugin) Unpublish(ctx context.Context, req *v1alpha1.UnpublishRequest) (*v1alpha1.UnpublishResponse, error) {
	if p.unpublish != nil {
		return &v1alpha1.UnpublishResponse{}, p.unpublish(ctx, req)
	}
	return &v1alpha1.UnpublishResponse{}, nil
}

func (p *barePlugin) IdentifyPeer(context.Context, *v1alpha1.IdentifyPeerRequest) (*v1alpha1.IdentifyPeerResponse, error) {
	return p.identify(), nil
}

func (p *barePlugin) says(status *v1alpha1.WatchStatusResponse) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.now = status
	close(p.changed)
	p.changed = make(chan struct{})
}

func (p *barePlugin) gotTokens() (last string, times int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.token, p.tokens
}

// serve lets the plugin listen until the test ends or stop is called.
func (p *barePlugin) serve(t *testing.T, socket string) (stop func()) {
	t.Helper()
	ln, err := sdk.ListenUnix(t.Context(), socket, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	v1alpha1.RegisterRemoteAccessProviderServer(srv, p)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)
	return srv.Stop
}

func openPlugin(t *testing.T, p *barePlugin, cfg ra.Config) *ra.Manager {
	t.Helper()
	if cfg.SocketPath == "" {
		cfg.SocketPath = filepath.Join(t.TempDir(), "plugin.sock")
		p.serve(t, cfg.SocketPath)
	}
	cfg.Provider = p.name
	m, err := ra.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	eventually(t, "the first status", func() bool { return m.Status().State != v1alpha1.State_STATE_UNSPECIFIED })
	return m
}

func eventually(t *testing.T, what string, is func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !is(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited in vain for %s", what)
		}
	}
}

func publishTo(t *testing.T, m *ra.Manager, id string, audience v1alpha1.Audience, protocol v1alpha1.Protocol) {
	t.Helper()
	if err := m.Publish(t.Context(), ra.PublishSpec{ID: id, Name: id, Audience: audience, Protocol: protocol}); err != nil {
		t.Fatal(err)
	}
}

// visit is a request to an app through the plugin.
func visit(t *testing.T, m *ra.Manager, p *barePlugin, id string) ra.VerifiedCaller {
	t.Helper()
	token, _ := p.gotTokens()
	caller, err := m.VerifyRequest(t.Context(), id, http.Header{sdk.HeaderGatewayToken: {token}, sdk.HeaderPeerRef: {"ref"}})
	if err != nil {
		t.Fatal(err)
	}
	return caller
}

func signsIn(c ra.VerifiedCaller) bool { _, ok := c.AccountPeer(); return ok }
