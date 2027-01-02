// Package provider implements the remote_access.v1alpha1 plugin contract for
// both Tailscale ("tailscale") and Headscale ("headscale") from one codebase,
// enforcing Dangers 1, 5, 6, and 7 from
// docs/design/2026-12-24-more-remote-access-providers.md.
package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// Mode selects whether this plugin instance runs as Tailscale or Headscale.
// Capabilities never change while a provider runs.
type Mode string

const (
	// ModeTailscale connects exclusively to Tailscale's official control server
	// with HTTPS enabled, fixed realm "tailscale", and optional Tailscale Services.
	ModeTailscale Mode = "tailscale"
	// ModeHeadscale connects to a self-hosted Headscale control server with
	// HTTPS disabled, no Tailscale Services, server-pinned realm, and must_match.
	ModeHeadscale Mode = "headscale"

	// OfficialTailscaleControlURL is the only control server allowed for ModeTailscale (Danger 6).
	OfficialTailscaleControlURL = "https://controlplane.tailscale.com"
	officialTailscaleHost       = "controlplane.tailscale.com"

	maxPeerRefsPerPub = 4096
)

const tailscaleSettingsSchema = `{
  "type": "object",
  "properties": {
    "auth_key": {
      "type": "string",
      "description": "Optional Tailscale auth key (never logged)"
    },
    "hostname": {
      "type": "string",
      "description": "Hostname for acasa's main Tailscale node"
    },
    "use_services": {
      "type": "boolean",
      "default": false,
      "description": "Publish household apps via Tailscale Services (requires tagged node and admin approval)"
    },
    "advertise_tags": {
      "type": "array",
      "items": { "type": "string" },
      "description": "Optional ACL tags (e.g. tag:acasa) for hosting Tailscale Services"
    }
  },
  "additionalProperties": false
}`

const headscaleSettingsSchema = `{
  "type": "object",
  "properties": {
    "control_url": {
      "type": "string",
      "description": "HTTPS URL of your Headscale control server"
    },
    "auth_key": {
      "type": "string",
      "description": "Optional Headscale pre-auth key (never logged)"
    },
    "hostname": {
      "type": "string",
      "description": "Hostname for acasa's main Headscale node"
    }
  },
  "additionalProperties": false
}`

var (
	zeroIDRe   = regexp.MustCompile(`^(?:[+-]?0+|0[xX]0+|\{?0{8}-0{4}-0{4}-0{4}-0{12}\}?)$`)
	hostnameRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	tagRe      = regexp.MustCompile(`^tag:[a-zA-Z][a-zA-Z0-9-]*$`)

	// DefaultHostTailscaledSockets are checked to detect an existing host daemon (Danger 6).
	DefaultHostTailscaledSockets = []string{
		"/var/run/tailscale/tailscaled.sock",
		"/run/tailscale/tailscaled.sock",
	}
)

// Placement records how a publication is exposed on Tailscale/Headscale.
type Placement string

const (
	// PlacementMainNode serves a household app on acasa's main node.
	PlacementMainNode Placement = "main_node"
	// PlacementService serves a household app via a Tailscale Service (Tailscale only, opt-in).
	PlacementService Placement = "service"
	// PlacementDedicatedNode runs an isolated tsnet node for one app (always used when shared_outside=true).
	PlacementDedicatedNode Placement = "dedicated_node"
)

// NodeStatus describes the live state of a tsnet/Tailscale node.
type NodeStatus struct {
	ControlURL   string // Actual control server URL in use (checked against Danger 6).
	ServerPubKey string // Control server public key (used in Headscale realm and cross-server pinning).
	NodeID       string // Stable node registration ID (renewing an expired key keeps this).
	DNSName      string // Reachable MagicDNS or tailnet hostname (e.g. "acasa.tailnet.ts.net").
	ActionURL    string // Interactive login URL when STATE_NEEDS_ADMIN (secret, never logged).
	NeedsAdmin   bool
}

// WhoIsInfo describes the peer returned by tsnet's LocalClient.WhoIs.
type WhoIsInfo struct {
	NodeID          string   // Stable peer node ID (compared across double-WhoIs for Danger 5).
	UserID          string   // Permanent user ID (never email).
	LoginName       string   // Login name (sent as must_match for Headscale Danger 1).
	DisplayName     string   // Human display name (display only).
	Email           string   // Email address (display only, never matched).
	Tags            []string // Non-empty tags disqualify identity (Danger 7).
	ViaSubnetRouter bool     // Subnet-router traffic has no identity.
	IsFunnel        bool     // Public Funnel traffic has no identity.
	ControlURL      string   // Control server this node is actually connected to (Dangers 1 and 6).
}

// Backend abstracts the tsnet/Tailscale control-plane and node lifecycle so the
// provider can run against real tsnet in production and deterministic fakes in
// unit tests without requiring a Tailscale account.
type Backend interface {
	ConnectMain(ctx context.Context, controlURL, hostname, authKey string) (NodeStatus, error)
	DisconnectMain(ctx context.Context) error
	PublishApp(ctx context.Context, pubID, name string, placement Placement, protocol v1alpha1.Protocol, port uint32) (NodeStatus, error)
	UnpublishApp(ctx context.Context, pubID string) error
	WhoIs(ctx context.Context, pubID string, remoteAddr netip.AddrPort) (WhoIsInfo, error)
}

// AsyncConnector is optionally implemented by backends (like TSNetBackend) that
// stream intermediate status updates (such as STATE_NEEDS_ADMIN with an AuthURL)
// while connecting.
type AsyncConnector interface {
	ConnectMainAsync(ctx context.Context, controlURL, hostname, authKey string, onStatus func(NodeStatus)) (NodeStatus, error)
}

// Rejoiner is optionally implemented by backends whose network can put the main node
// out, because its key ends or somebody removes it.
type Rejoiner interface {
	// RejoinMain returns when the node is in again after it was out. Until then,
	// onStatus says what an admin has to do.
	RejoinMain(ctx context.Context, onStatus func(NodeStatus)) (NodeStatus, error)
}

// TaggedConnector is optionally implemented by backends that support ACL tags
// on the main node (required by Tailscale Services).
type TaggedConnector interface {
	ConnectMainWithTags(ctx context.Context, controlURL, hostname, authKey string, tags []string, onStatus func(NodeStatus)) (NodeStatus, error)
}

// ListenerProvider is optionally implemented by backends (like TSNetBackend) that
// return a real net.Listener for proxying HTTP/TCP traffic to acasad's Unix socket.
type ListenerProvider interface {
	ListenApp(ctx context.Context, pubID, name string, placement Placement, protocol v1alpha1.Protocol, port uint32, onStatus func(NodeStatus)) (NodeStatus, net.Listener, error)
}

// Config configures a Tailscale or Headscale Provider.
type Config struct {
	Mode Mode
	// Backend is required (never silently defaults to a fake stub). Use
	// NewTSNetBackend for live operation or NewFakeBackend for --fake mode/tests.
	Backend Backend
	// StateDir is the persistent state directory (used by TSNetBackend; 0700 dirs, 0600 files).
	StateDir string
	// HostTailscaledSockets overrides DefaultHostTailscaledSockets for testing.
	HostTailscaledSockets []string
	// DefaultHeadscaleURL provides a fallback Headscale URL when Connect omits control_url in tests.
	DefaultHeadscaleURL string
	// AllowLoopbackHTTP allows http:// loopback control_url for local Headscale tests only.
	AllowLoopbackHTTP bool
	// AllowUnknownSettings relaxes DisallowUnknownFields only for the generic
	// sdk/remoteaccess/conformance harness which sends {"endpoint":"example"}.
	AllowUnknownSettings bool
	// Approval is what an admin has proven to acasa-hostd. Connect refuses everything
	// else. nil allows everything, which is only for tests.
	Approval *Approval
	// TestControlURL overrides OfficialTailscaleControlURL for local testcontrol tests only.
	TestControlURL string
	// AllowInsecureTestHTTP uses plain TCP instead of ListenTLS for local testcontrol tests only.
	AllowInsecureTestHTTP bool
	// Out receives non-secret status notices (such as host tailscaled detection).
	Out io.Writer
}

type tailscaleConnectSettings struct {
	AuthKey       string   `json:"auth_key"`
	Hostname      string   `json:"hostname"`
	UseServices   bool     `json:"use_services"`
	AdvertiseTags []string `json:"advertise_tags"`
}

type headscaleConnectSettings struct {
	ControlURL string `json:"control_url"`
	AuthKey    string `json:"auth_key"`
	Hostname   string `json:"hostname"`
}

type pubEntry struct {
	id            string
	gen           uint64
	name          string
	protocol      v1alpha1.Protocol
	port          uint32
	target        string
	audience      v1alpha1.Audience
	sharedOutside bool
	placement     Placement
	state         v1alpha1.State
	urls          []string
	actionURL     func() string // hidden behind closure so fmt never prints secret sign-in links
	errorCode     string
	controlURL    string
	serverPubKey  string
	runner        *pubRunner
}

type peerRecord struct {
	info       WhoIsInfo
	remoteAddr netip.AddrPort
	seq        uint64
}

// Provider implements remoteaccess.Provider for Tailscale and Headscale.
type Provider struct {
	mode                  Mode
	backend               Backend
	hostSockets           []string
	approval              *Approval
	defaultHeadscaleURL   string
	allowLoopbackHTTP     bool
	allowUnknownSettings  bool
	testControlURL        string
	allowInsecureTestHTTP bool
	out                   io.Writer
	gatewayToken          remoteaccess.GatewayToken

	lifecycleMu sync.Mutex
	activateMu  sync.Mutex // lock order: lifecycleMu -> activateMu -> mu

	mu                 sync.Mutex
	existingTailscaled bool
	state              v1alpha1.State
	errorCode          string
	actionURL          func() string // hidden behind closure so fmt never prints secret sign-in links
	controlURL         string
	serverPubKey       string
	realm              string
	useServices        bool
	connectCancel      context.CancelFunc
	connectDone        chan struct{}
	connectGen         uint64
	pubs               map[string]*pubEntry
	peerRefs           map[string]map[string]peerRecord // pubID -> peerRef -> peerRecord
	peerSeq            uint64
	pubGen             uint64
	watchers           map[chan struct{}]struct{}
}

// New constructs a Tailscale or Headscale Provider. Requires a non-nil Backend.
func New(cfg Config) (*Provider, error) {
	if cfg.Mode != ModeTailscale && cfg.Mode != ModeHeadscale {
		return nil, fmt.Errorf("tailscale provider: invalid mode %q", cfg.Mode)
	}
	if cfg.Backend == nil {
		return nil, errors.New("tailscale provider: Backend is required (use NewFakeBackend for --fake mode)")
	}
	sockets := cfg.HostTailscaledSockets
	if sockets == nil {
		sockets = DefaultHostTailscaledSockets
	}
	var pinnedTestCtrl string
	if cfg.TestControlURL != "" {
		if cfg.Mode != ModeTailscale {
			return nil, errors.New("tailscale provider: TestControlURL is only valid in tailscale mode")
		}
		canon, err := canonicalControlURL(cfg.TestControlURL, cfg.AllowLoopbackHTTP)
		if err != nil {
			return nil, fmt.Errorf("tailscale provider: invalid TestControlURL: %w", err)
		}
		pinnedTestCtrl = canon
	}
	return &Provider{
		mode:                  cfg.Mode,
		backend:               cfg.Backend,
		hostSockets:           slices.Clone(sockets),
		defaultHeadscaleURL:   cfg.DefaultHeadscaleURL,
		approval:              cfg.Approval,
		allowLoopbackHTTP:     cfg.AllowLoopbackHTTP,
		allowUnknownSettings:  cfg.AllowUnknownSettings,
		testControlURL:        pinnedTestCtrl,
		allowInsecureTestHTTP: cfg.AllowInsecureTestHTTP,
		out:                   cfg.Out,
		existingTailscaled:    DetectExistingTailscaled(sockets),
		state:                 v1alpha1.State_STATE_OFF,
		pubs:                  make(map[string]*pubEntry),
		peerRefs:              make(map[string]map[string]peerRecord),
		watchers:              make(map[chan struct{}]struct{}),
	}, nil
}

// Close disconnects the provider cleanly on process shutdown.
func (p *Provider) Close() error {
	_, err := p.Disconnect(context.Background(), &v1alpha1.DisconnectRequest{})
	return err
}

// DetectExistingTailscaled reports whether a host tailscaled daemon socket is
// present (Danger 6: acasa detects it and reports it, and always runs its own
// isolated tsnet node beside it — never publishing through the host daemon).
func DetectExistingTailscaled(socketPaths []string) bool {
	for _, path := range socketPaths {
		if path == "" {
			continue
		}
		fi, err := os.Stat(path)
		if err == nil && fi.Mode()&os.ModeSocket != 0 {
			return true
		}
	}
	return false
}

// ExistingTailscaledDetected reports whether a host tailscaled daemon was found.
func (p *Provider) ExistingTailscaledDetected() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.existingTailscaled
}

func (p *Provider) expectedTailscaleControlURL() string {
	if p.testControlURL != "" {
		return p.testControlURL
	}
	return OfficialTailscaleControlURL
}

func (p *Provider) allowLoopbackForMode() bool {
	return p.allowLoopbackHTTP
}

// GetCapabilities reports the immutable capabilities for tailscale or headscale.
func (p *Provider) GetCapabilities(context.Context, *v1alpha1.GetCapabilitiesRequest) (*v1alpha1.GetCapabilitiesResponse, error) {
	if p.mode == ModeHeadscale {
		return &v1alpha1.GetCapabilitiesResponse{
			Provider:         string(ModeHeadscale),
			SharesSingleApps: false,
			ProvidesHttps:    false,
			Audiences:        []v1alpha1.Audience{v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK},
			Protocols:        []v1alpha1.Protocol{v1alpha1.Protocol_PROTOCOL_HTTP, v1alpha1.Protocol_PROTOCOL_TCP},
			BestIdentity:     v1alpha1.IdentityKind_IDENTITY_KIND_USER,
			SettingsSchema:   headscaleSettingsSchema,
			ManagesDevices:   false,
		}, nil
	}
	return &v1alpha1.GetCapabilitiesResponse{
		Provider:         string(ModeTailscale),
		SharesSingleApps: true,
		ProvidesHttps:    true,
		Audiences:        []v1alpha1.Audience{v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK},
		Protocols:        []v1alpha1.Protocol{v1alpha1.Protocol_PROTOCOL_HTTP, v1alpha1.Protocol_PROTOCOL_TCP},
		BestIdentity:     v1alpha1.IdentityKind_IDENTITY_KIND_USER,
		SettingsSchema:   tailscaleSettingsSchema,
		ManagesDevices:   false,
	}, nil
}

// SetGatewayToken replaces the in-memory gateway token used when forwarding
// HTTP requests to acasad.
func (p *Provider) SetGatewayToken(_ context.Context, req *v1alpha1.SetGatewayTokenRequest) (*v1alpha1.SetGatewayTokenResponse, error) {
	if err := p.gatewayToken.Set(req.GetToken()); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &v1alpha1.SetGatewayTokenResponse{}, nil
}

// WatchStatus streams the current snapshot first, then every subsequent state
// or publication change until ctx is canceled.
func (p *Provider) WatchStatus(ctx context.Context, _ *v1alpha1.WatchStatusRequest, send func(*v1alpha1.WatchStatusResponse) error) error {
	ch := make(chan struct{}, 1)
	p.mu.Lock()
	p.watchers[ch] = struct{}{}
	snap := p.snapshotLocked()
	p.mu.Unlock()

	defer func() {
		p.mu.Lock()
		delete(p.watchers, ch)
		p.mu.Unlock()
	}()

	if err := send(snap); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
			p.mu.Lock()
			next := p.snapshotLocked()
			p.mu.Unlock()
			if err := send(next); err != nil {
				return err
			}
		}
	}
}

// PlacementOf returns the active Placement chosen for pubID.
func (p *Provider) PlacementOf(pubID string) (Placement, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pub, ok := p.pubs[pubID]
	if !ok {
		return "", false
	}
	return pub.placement, true
}

// MakeDevice is not supported by Tailscale/Headscale (manages_devices=false).
func (p *Provider) MakeDevice(context.Context, *v1alpha1.MakeDeviceRequest) (*v1alpha1.MakeDeviceResponse, error) {
	return nil, status.Error(codes.Unimplemented, "provider does not manage devices")
}

// SetDevices is not supported by Tailscale/Headscale (manages_devices=false).
func (p *Provider) SetDevices(context.Context, *v1alpha1.SetDevicesRequest) (*v1alpha1.SetDevicesResponse, error) {
	return nil, status.Error(codes.Unimplemented, "provider does not manage devices")
}

func (p *Provider) resetConnectionLocked(state v1alpha1.State, errCode string) {
	p.state = state
	p.errorCode = errCode
	p.actionURL = nil
	p.controlURL = ""
	p.serverPubKey = ""
	p.realm = ""
	p.peerRefs = make(map[string]map[string]peerRecord)
	if state != v1alpha1.State_STATE_READY {
		for _, pub := range p.pubs {
			pub.urls = nil
			pub.actionURL = nil
			if pub.state != v1alpha1.State_STATE_FAILED {
				if state == v1alpha1.State_STATE_WORKING {
					pub.state = v1alpha1.State_STATE_WORKING
				} else {
					pub.state = v1alpha1.State_STATE_OFF
				}
			}
		}
	}
	p.notifyLocked()
}

func (p *Provider) snapshotLocked() *v1alpha1.WatchStatusResponse {
	pubs := make([]*v1alpha1.Publication, 0, len(p.pubs))
	for _, pub := range p.pubs {
		var pubAct string
		if pub.actionURL != nil {
			pubAct = pub.actionURL()
		}
		pubs = append(pubs, &v1alpha1.Publication{
			Id:        pub.id,
			State:     pub.state,
			Urls:      slices.Clone(pub.urls),
			ActionUrl: pubAct,
			ErrorCode: pub.errorCode,
		})
	}
	slices.SortFunc(pubs, func(a, b *v1alpha1.Publication) int {
		return strings.Compare(a.GetId(), b.GetId())
	})
	var mainAct string
	if p.actionURL != nil {
		mainAct = p.actionURL()
	}
	return &v1alpha1.WatchStatusResponse{
		State:        p.state,
		ActionUrl:    mainAct,
		ErrorCode:    p.errorCode,
		Publications: pubs,
		Realm:        p.realm,
	}
}

func (p *Provider) notifyLocked() {
	for ch := range p.watchers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (p *Provider) logNotice(msg string) {
	if p.out != nil {
		_, _ = fmt.Fprintln(p.out, msg)
	}
}

// NewFakeBackend constructs an in-memory stub Backend for explicit --fake mode
// or conformance/unit tests. Never used implicitly by New().
func NewFakeBackend(mode Mode) Backend {
	return &fakeStubBackend{mode: mode}
}

type fakeStubBackend struct {
	mode       Mode
	mu         sync.Mutex
	controlURL string
}

// Joined says whether it has connected once.
func (b *fakeStubBackend) Joined() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.controlURL != ""
}

func (b *fakeStubBackend) ConnectMain(_ context.Context, controlURL, hostname, _ string) (NodeStatus, error) {
	b.mu.Lock()
	b.controlURL = controlURL
	b.mu.Unlock()
	return NodeStatus{
		ControlURL:   controlURL,
		ServerPubKey: "mkey-fake-server",
		NodeID:       "node-main-1",
		DNSName:      hostname + ".tailnet.ts.net",
	}, nil
}

func (b *fakeStubBackend) DisconnectMain(context.Context) error { return nil }

func (b *fakeStubBackend) PublishApp(_ context.Context, _, name string, _ Placement, _ v1alpha1.Protocol, _ uint32) (NodeStatus, error) {
	b.mu.Lock()
	ctrl := b.controlURL
	b.mu.Unlock()
	if ctrl == "" {
		if b.mode == ModeTailscale {
			ctrl = OfficialTailscaleControlURL
		} else {
			ctrl = "https://headscale.example.internal"
		}
	}
	return NodeStatus{
		ControlURL:   ctrl,
		ServerPubKey: "mkey-fake-server",
		DNSName:      name + ".tailnet.ts.net",
	}, nil
}

func (b *fakeStubBackend) UnpublishApp(context.Context, string) error { return nil }

func (b *fakeStubBackend) WhoIs(context.Context, string, netip.AddrPort) (WhoIsInfo, error) {
	return WhoIsInfo{}, errors.New("not found")
}
