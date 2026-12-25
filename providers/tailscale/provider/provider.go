// Package provider implements the remote_access.v1alpha1 plugin contract for
// both Tailscale ("tailscale") and Headscale ("headscale") from one codebase,
// enforcing Dangers 1, 5, 6, and 7 from
// docs/design/2026-12-24-more-remote-access-providers.md.
package provider

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// Mode selects whether this plugin instance runs as Tailscale or Headscale.
// Capabilities never change while a provider runs (#49).
type Mode string

const (
	// ModeTailscale connects exclusively to Tailscale's official control server
	// with HTTPS enabled, fixed realm "tailscale", and optional Tailscale Services.
	ModeTailscale Mode = "tailscale"
	// ModeHeadscale connects to a self-hosted Headscale control server with
	// HTTPS disabled, no Tailscale Services, server-pinned realm, and must_match.
	ModeHeadscale Mode = "headscale"

	// OfficialTailscaleControlURL is the ONLY control server allowed for ModeTailscale (Danger 6).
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
	// PlacementDedicatedNode runs an isolated tsnet node for one app (ALWAYS used when shared_outside=true).
	PlacementDedicatedNode Placement = "dedicated_node"
)

// NodeStatus describes the live state of a tsnet/Tailscale node.
type NodeStatus struct {
	ControlURL   string // Actual control server URL in use (checked against Danger 6).
	ServerPubKey string // Control server public key (used in Headscale realm & cross-server pinning).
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
	ControlURL      string   // Control server this node is actually connected to (Danger 1 & 6).
}

// Backend abstracts the tsnet/Tailscale control-plane & node lifecycle so the
// provider can run against real tsnet in production and deterministic fakes in
// local unit/conformance tests without requiring a Tailscale account.
type Backend interface {
	ConnectMain(ctx context.Context, controlURL, hostname, authKey string) (NodeStatus, error)
	DisconnectMain(ctx context.Context) error
	PublishApp(ctx context.Context, pubID, name string, placement Placement, protocol v1alpha1.Protocol, port uint32) (NodeStatus, error)
	UnpublishApp(ctx context.Context, pubID string) error
	WhoIs(ctx context.Context, pubID string, remoteAddr netip.AddrPort) (WhoIsInfo, error)
}

// Config configures a Tailscale or Headscale Provider.
type Config struct {
	Mode Mode
	// Backend is REQUIRED (never silently defaults to a fake stub). Use
	// NewFakeBackend explicitly for --fake mode or tests.
	Backend Backend
	// HostTailscaledSockets overrides DefaultHostTailscaledSockets for testing.
	HostTailscaledSockets []string
	// DefaultHeadscaleURL provides a fallback Headscale URL when Connect omits control_url in tests.
	DefaultHeadscaleURL string
	// AllowLoopbackHTTP allows http:// loopback control_url for local Headscale tests only.
	AllowLoopbackHTTP bool
	// AllowUnknownSettings relaxes DisallowUnknownFields ONLY for the generic
	// sdk/remoteaccess/conformance harness which sends {"endpoint":"example"}.
	AllowUnknownSettings bool
}

type tailscaleConnectSettings struct {
	AuthKey     string `json:"auth_key"`
	Hostname    string `json:"hostname"`
	UseServices bool   `json:"use_services"`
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
}

type peerRecord struct {
	info WhoIsInfo
	seq  uint64
}

// Provider implements remoteaccess.Provider for Tailscale and Headscale.
type Provider struct {
	mode                 Mode
	backend              Backend
	hostSockets          []string
	defaultHeadscaleURL  string
	allowLoopbackHTTP    bool
	allowUnknownSettings bool
	gatewayToken         remoteaccess.GatewayToken

	lifecycleMu sync.Mutex

	mu                 sync.Mutex
	existingTailscaled bool
	state              v1alpha1.State
	errorCode          string
	actionURL          func() string // hidden behind closure so fmt never prints secret sign-in links
	controlURL         string
	serverPubKey       string
	realm              string
	useServices        bool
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
	return &Provider{
		mode:                 cfg.Mode,
		backend:              cfg.Backend,
		hostSockets:          slices.Clone(sockets),
		defaultHeadscaleURL:  cfg.DefaultHeadscaleURL,
		allowLoopbackHTTP:    cfg.AllowLoopbackHTTP,
		allowUnknownSettings: cfg.AllowUnknownSettings,
		existingTailscaled:   DetectExistingTailscaled(sockets),
		state:                v1alpha1.State_STATE_OFF,
		pubs:                 make(map[string]*pubEntry),
		peerRefs:             make(map[string]map[string]peerRecord),
		watchers:             make(map[chan struct{}]struct{}),
	}, nil
}

// Close disconnects the provider cleanly on process shutdown.
func (p *Provider) Close() error {
	_, err := p.Disconnect(context.Background(), &v1alpha1.DisconnectRequest{})
	return err
}

// DetectExistingTailscaled reports whether a host tailscaled daemon socket is
// present (Danger 6: acasa detects it and reports it, and ALWAYS runs its own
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

// GetCapabilities reports the immutable capabilities for tailscale or headscale.
func (p *Provider) GetCapabilities(context.Context, *v1alpha1.GetCapabilitiesRequest) (*v1alpha1.GetCapabilitiesResponse, error) {
	if p.mode == ModeHeadscale {
		return &v1alpha1.GetCapabilitiesResponse{
			Provider:         string(ModeHeadscale),
			SharesSingleApps: true,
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

// Connect parses and validates mode-specific settings, enforces Danger 6
// control-server pinning (including rejecting non-official TS_CONTROL_URL
// environment variables), connects acasa's main node via Backend, and notifies
// WatchStatus subscribers.
func (p *Provider) Connect(ctx context.Context, req *v1alpha1.ConnectRequest) (*v1alpha1.ConnectResponse, error) {
	var (
		controlURL  string
		hostname    string
		authKey     string
		useServices bool
	)

	if p.mode == ModeTailscale {
		// Danger 6: refuse tampered TS_CONTROL_URL environment variable on Tailscale mode.
		if envCtrl := strings.TrimSpace(os.Getenv("TS_CONTROL_URL")); envCtrl != "" {
			canonEnv, err := canonicalControlURL(envCtrl, false)
			if err != nil || canonEnv != OfficialTailscaleControlURL {
				return nil, status.Error(codes.FailedPrecondition, "TS_CONTROL_URL override refused for tailscale provider")
			}
		}
		var s tailscaleConnectSettings
		if err := decodeSettingsJSON(req.GetSettings(), &s, !p.allowUnknownSettings); err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		controlURL = OfficialTailscaleControlURL
		hostname = s.Hostname
		authKey = s.AuthKey
		useServices = s.UseServices
	} else {
		var s headscaleConnectSettings
		if err := decodeSettingsJSON(req.GetSettings(), &s, !p.allowUnknownSettings); err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		rawCtrl := strings.TrimSpace(s.ControlURL)
		if rawCtrl == "" {
			rawCtrl = p.defaultHeadscaleURL
		}
		cu, err := validateHeadscaleControlURL(rawCtrl, p.allowLoopbackHTTP)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		controlURL = cu
		hostname = s.Hostname
		authKey = s.AuthKey
	}

	hostname = strings.TrimSpace(strings.ToLower(hostname))
	if hostname == "" {
		hostname = "acasa"
	}
	if !hostnameRe.MatchString(hostname) {
		return nil, status.Error(codes.InvalidArgument, "invalid hostname")
	}

	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}

	detectedHost := DetectExistingTailscaled(p.hostSockets)
	st, err := p.backend.ConnectMain(ctx, controlURL, hostname, authKey)
	if err != nil {
		p.mu.Lock()
		p.existingTailscaled = detectedHost
		p.resetConnectionLocked(v1alpha1.State_STATE_FAILED, "connect_failed")
		p.mu.Unlock()
		return nil, status.Error(codes.Unavailable, "connect failed")
	}

	// Danger 6: verify the control server ACTUALLY used by tsnet matches expected controlURL!
	actualCtrl, ctrlErr := canonicalControlURL(st.ControlURL, p.mode == ModeHeadscale && p.allowLoopbackHTTP)
	if ctrlErr != nil || actualCtrl != controlURL {
		_ = p.backend.DisconnectMain(ctx)
		p.mu.Lock()
		p.existingTailscaled = detectedHost
		p.resetConnectionLocked(v1alpha1.State_STATE_FAILED, "control_server_mismatch")
		p.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "node connected to an unexpected control server")
	}

	realm := computeRealm(p.mode, actualCtrl, st.ServerPubKey, st.NodeID)
	if p.mode == ModeHeadscale && !st.NeedsAdmin && realm == "" {
		_ = p.backend.DisconnectMain(ctx)
		p.mu.Lock()
		p.existingTailscaled = detectedHost
		p.resetConnectionLocked(v1alpha1.State_STATE_FAILED, "missing_realm")
		p.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "headscale node ready without valid server key and node ID")
	}

	actionVal := st.ActionURL
	p.mu.Lock()
	p.existingTailscaled = detectedHost
	p.useServices = useServices
	p.controlURL = actualCtrl
	p.serverPubKey = strings.TrimSpace(st.ServerPubKey)
	p.realm = realm
	p.errorCode = ""
	p.actionURL = func() string { return actionVal }
	p.peerRefs = make(map[string]map[string]peerRecord)
	if st.NeedsAdmin {
		p.state = v1alpha1.State_STATE_NEEDS_ADMIN
	} else {
		p.state = v1alpha1.State_STATE_READY
	}
	p.notifyLocked()
	p.mu.Unlock()

	return &v1alpha1.ConnectResponse{}, nil
}

// Disconnect disconnects the main node, stops all published app nodes, clears
// all peer refs and publication URLs, and transitions status to STATE_OFF.
func (p *Provider) Disconnect(ctx context.Context, _ *v1alpha1.DisconnectRequest) (*v1alpha1.DisconnectResponse, error) {
	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()

	p.mu.Lock()
	pubIDs := make([]string, 0, len(p.pubs))
	for id := range p.pubs {
		pubIDs = append(pubIDs, id)
	}
	p.mu.Unlock()

	for _, id := range pubIDs {
		_ = p.backend.UnpublishApp(ctx, id)
	}
	_ = p.backend.DisconnectMain(ctx)

	p.mu.Lock()
	for _, pub := range p.pubs {
		pub.state = v1alpha1.State_STATE_OFF
		pub.urls = nil
		pub.actionURL = nil
		pub.controlURL = ""
		pub.serverPubKey = ""
	}
	p.resetConnectionLocked(v1alpha1.State_STATE_OFF, "")
	p.mu.Unlock()
	return &v1alpha1.DisconnectResponse{}, nil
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

// Publish exposes one private HTTP or TCP app, choosing placement strictly by
// docs/architecture/remote-access.md and #49:
//   - Tailscale with shared_outside=true: ALWAYS PlacementDedicatedNode (never a Service).
//   - Tailscale household (shared_outside=false): PlacementService if opt-in use_services=true, else PlacementMainNode.
//   - Headscale household (shared_outside=false): PlacementMainNode; outside: PlacementDedicatedNode.
//
// Invalidates all previously issued peer refs BEFORE calling Backend.PublishApp
// so even a partial or failed update never leaves stale peer refs active.
func (p *Provider) Publish(ctx context.Context, req *v1alpha1.PublishRequest) (*v1alpha1.PublishResponse, error) {
	if req.GetId() == "" {
		return nil, status.Error(codes.InvalidArgument, "publication id must not be empty")
	}
	if req.GetAudience() != v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK {
		return nil, status.Error(codes.InvalidArgument, "only private_network audience is supported")
	}
	if req.GetProtocol() != v1alpha1.Protocol_PROTOCOL_HTTP && req.GetProtocol() != v1alpha1.Protocol_PROTOCOL_TCP {
		return nil, status.Error(codes.InvalidArgument, "unsupported protocol")
	}
	if req.GetPort() > 65535 {
		return nil, status.Error(codes.InvalidArgument, "port out of range")
	}
	name := strings.TrimSpace(strings.ToLower(req.GetName()))
	if name == "" || !hostnameRe.MatchString(name) {
		return nil, status.Error(codes.InvalidArgument, "invalid publication name")
	}

	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}

	p.mu.Lock()
	// Immediately forget any old peer refs and bump generation BEFORE calling PublishApp!
	delete(p.peerRefs, req.GetId())
	if existing, ok := p.pubs[req.GetId()]; ok {
		p.pubGen++
		existing.gen = p.pubGen
	}
	placement := p.choosePlacementLocked(req.GetSharedOutside())
	p.mu.Unlock()

	st, err := p.backend.PublishApp(ctx, req.GetId(), name, placement, req.GetProtocol(), req.GetPort())
	if err != nil {
		return nil, status.Error(codes.Unavailable, "publish failed")
	}

	pubState := v1alpha1.State_STATE_READY
	if st.NeedsAdmin {
		pubState = v1alpha1.State_STATE_NEEDS_ADMIN
	}
	var urls []string
	dnsName := strings.TrimSuffix(strings.TrimSpace(st.DNSName), ".")
	if dnsName != "" {
		scheme := "http"
		if p.mode == ModeTailscale {
			scheme = "https"
		}
		if req.GetProtocol() == v1alpha1.Protocol_PROTOCOL_TCP {
			scheme = "tcp"
		}
		if req.GetPort() > 0 {
			urls = []string{fmt.Sprintf("%s://%s:%d", scheme, dnsName, req.GetPort())}
		} else {
			urls = []string{fmt.Sprintf("%s://%s", scheme, dnsName)}
		}
	}

	// Fail closed (C1): NEVER default an empty st.ControlURL to mainCtrl!
	pubCtrl, _ := canonicalControlURL(st.ControlURL, p.mode == ModeHeadscale && p.allowLoopbackHTTP)
	pubAction := st.ActionURL

	p.mu.Lock()
	p.pubGen++
	gen := p.pubGen
	delete(p.peerRefs, req.GetId())
	p.pubs[req.GetId()] = &pubEntry{
		id:            req.GetId(),
		gen:           gen,
		name:          name,
		protocol:      req.GetProtocol(),
		port:          req.GetPort(),
		target:        req.GetTarget(),
		audience:      req.GetAudience(),
		sharedOutside: req.GetSharedOutside(),
		placement:     placement,
		state:         pubState,
		urls:          urls,
		actionURL:     func() string { return pubAction },
		controlURL:    pubCtrl,
		serverPubKey:  strings.TrimSpace(st.ServerPubKey),
	}
	p.notifyLocked()
	p.mu.Unlock()
	return &v1alpha1.PublishResponse{}, nil
}

// Unpublish invalidates peer refs, tears down the backend app node, and
// notifies WatchStatus. Returns an error if Backend.UnpublishApp fails.
func (p *Provider) Unpublish(ctx context.Context, req *v1alpha1.UnpublishRequest) (*v1alpha1.UnpublishResponse, error) {
	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}

	p.mu.Lock()
	delete(p.peerRefs, req.GetId())
	if existing, ok := p.pubs[req.GetId()]; ok {
		p.pubGen++
		existing.gen = p.pubGen
	}
	p.mu.Unlock()

	if err := p.backend.UnpublishApp(ctx, req.GetId()); err != nil {
		return nil, status.Error(codes.Unavailable, "unpublish failed")
	}

	p.mu.Lock()
	delete(p.pubs, req.GetId())
	delete(p.peerRefs, req.GetId())
	p.notifyLocked()
	p.mu.Unlock()
	return &v1alpha1.UnpublishResponse{}, nil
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

// RegisterDirectPeer resolves a direct tsnet HTTP peer via WhoIs, enforces
// forwarding-header disqualification (C2), Dangers 1, 6, and 7, mints an
// opaque peer ref ONLY for eligible callers, and prepares forwarded HTTP
// headers using remoteaccess.GatewayToken.
func (p *Provider) RegisterDirectPeer(ctx context.Context, pubID string, remoteAddr netip.AddrPort, headers http.Header) (string, error) {
	if !remoteAddr.IsValid() {
		return "", errors.New("invalid remote address")
	}
	gen, err := p.checkPubForHTTP(pubID, false)
	if err != nil {
		return "", err
	}
	// C2: If the incoming request already carries forwarding headers, it gets NO identity!
	if hasForwardingHeaders(headers) {
		return p.forwardWithoutIdentity(headers)
	}
	who, err := p.backend.WhoIs(ctx, pubID, remoteAddr)
	if err != nil {
		return "", err
	}
	return p.recordVerifiedPeer(pubID, gen, who, headers)
}

// RegisterServicePeer enforces Danger 5 for Tailscale Services: asks WhoIs
// about BOTH the PROXY-protocol sender address AND the local connection peer
// address, issuing an identity ONLY if BOTH name the exact same valid NodeID,
// UserID, ControlURL, and untagged non-subnet/non-Funnel device!
// If forwarding headers are present or double-WhoIs disagrees, headers are still
// stripped and forwarded with empty peerRef (no identity).
func (p *Provider) RegisterServicePeer(ctx context.Context, pubID string, proxySender, localConnAddr netip.AddrPort, headers http.Header) (string, error) {
	if !proxySender.IsValid() || !localConnAddr.IsValid() {
		return "", errors.New("invalid service peer address")
	}
	gen, err := p.checkPubForHTTP(pubID, true)
	if err != nil {
		return "", err
	}
	if hasForwardingHeaders(headers) {
		return p.forwardWithoutIdentity(headers)
	}
	whoProxy, err := p.backend.WhoIs(ctx, pubID, proxySender)
	if err != nil {
		return "", err
	}
	whoLocal, err := p.backend.WhoIs(ctx, pubID, localConnAddr)
	if err != nil {
		return "", err
	}

	// Danger 5: BOTH WhoIs lookups MUST agree on non-empty/non-zero NodeID, UserID, and ControlURL!
	pNode := strings.TrimSpace(whoProxy.NodeID)
	lNode := strings.TrimSpace(whoLocal.NodeID)
	pCtrl, errP := canonicalControlURL(whoProxy.ControlURL, false)
	lCtrl, errL := canonicalControlURL(whoLocal.ControlURL, false)
	if pNode == "" || zeroIDRe.MatchString(pNode) || pNode != lNode ||
		strings.TrimSpace(whoProxy.UserID) != strings.TrimSpace(whoLocal.UserID) ||
		strings.TrimSpace(whoProxy.LoginName) != strings.TrimSpace(whoLocal.LoginName) ||
		errP != nil || errL != nil || pCtrl != lCtrl {
		_, _ = p.forwardWithoutIdentity(headers)
		return "", errors.New("tailscale service double-WhoIs device mismatch")
	}

	merged := whoProxy
	merged.ControlURL = pCtrl
	if len(whoLocal.Tags) > 0 {
		merged.Tags = append(slices.Clone(merged.Tags), whoLocal.Tags...)
	}
	merged.ViaSubnetRouter = merged.ViaSubnetRouter || whoLocal.ViaSubnetRouter
	merged.IsFunnel = merged.IsFunnel || whoLocal.IsFunnel
	return p.recordVerifiedPeer(pubID, gen, merged, headers)
}

func (p *Provider) checkPubForHTTP(pubID string, requireService bool) (uint64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pub, ok := p.pubs[pubID]
	if !ok {
		return 0, errors.New("unknown publication")
	}
	if pub.protocol != v1alpha1.Protocol_PROTOCOL_HTTP {
		return 0, errors.New("TCP publications do not carry HTTP identity")
	}
	if requireService && (p.mode != ModeTailscale || pub.placement != PlacementService) {
		return 0, errors.New("publication is not a Tailscale Service")
	}
	return pub.gen, nil
}

func (p *Provider) forwardWithoutIdentity(headers http.Header) (string, error) {
	if headers != nil {
		if err := p.gatewayToken.ForwardHeaders(headers, ""); err != nil {
			return "", err
		}
	}
	return "", nil
}

func (p *Provider) recordVerifiedPeer(pubID string, expectedGen uint64, who WhoIsInfo, headers http.Header) (string, error) {
	if headers != nil && !p.gatewayToken.Has() {
		return "", remoteaccess.ErrNoGatewayToken
	}

	// Pre-validate eligibility before allocating a peerRef so disqualified callers
	// (tagged devices, Funnel, subnet routers) consume ZERO map entries (C3).
	p.mu.Lock()
	pub, ok := p.pubs[pubID]
	if !ok || pub.gen != expectedGen || pub.protocol != v1alpha1.Protocol_PROTOCOL_HTTP {
		p.mu.Unlock()
		return "", errors.New("publication changed during WhoIs")
	}
	eligible := p.whoIsEligibleLocked(pub, who)
	p.mu.Unlock()

	if !eligible {
		return p.forwardWithoutIdentity(headers)
	}

	refBytes := make([]byte, 16)
	if _, err := rand.Read(refBytes); err != nil {
		return "", err
	}
	peerRef := hex.EncodeToString(refBytes)

	if headers != nil {
		if err := p.gatewayToken.ForwardHeaders(headers, peerRef); err != nil {
			return "", err
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	pubNow, stillOK := p.pubs[pubID]
	if !stillOK || pubNow.gen != expectedGen {
		return "", errors.New("publication changed before recording peerRef")
	}
	if p.peerRefs[pubID] == nil {
		p.peerRefs[pubID] = make(map[string]peerRecord)
	}
	// Evict ONLY the single oldest entry when at capacity (never wipe all active peers!).
	if len(p.peerRefs[pubID]) >= maxPeerRefsPerPub {
		evictOldestPeerRef(p.peerRefs[pubID])
	}
	p.peerSeq++
	p.peerRefs[pubID][peerRef] = peerRecord{info: who, seq: p.peerSeq}
	return peerRef, nil
}

func evictOldestPeerRef(m map[string]peerRecord) {
	var (
		oldestKey string
		oldestSeq uint64
		first     = true
	)
	for k, v := range m {
		if first || v.seq < oldestSeq {
			oldestKey = k
			oldestSeq = v.seq
			first = false
		}
	}
	if !first {
		delete(m, oldestKey)
	}
}

// IdentifyPeer resolves an opaque peer_ref minted for publication_id, strictly
// enforcing Dangers 1, 6, and 7 (fail-closed on every check).
func (p *Provider) IdentifyPeer(_ context.Context, req *v1alpha1.IdentifyPeerRequest) (*v1alpha1.IdentifyPeerResponse, error) {
	none := &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}

	p.mu.Lock()
	pub, ok := p.pubs[req.GetPublicationId()]
	if !ok || p.state != v1alpha1.State_STATE_READY || pub.state != v1alpha1.State_STATE_READY || pub.protocol != v1alpha1.Protocol_PROTOCOL_HTTP {
		p.mu.Unlock()
		return none, nil
	}
	rec, ok := p.peerRefs[req.GetPublicationId()][req.GetPeerRef()]
	if !ok || !p.whoIsEligibleLocked(pub, rec.info) {
		p.mu.Unlock()
		return none, nil
	}
	realm := p.realm
	p.mu.Unlock()

	uid := strings.TrimSpace(rec.info.UserID)
	mustMatch := ""
	if p.mode == ModeHeadscale {
		mustMatch = strings.TrimSpace(rec.info.LoginName)
	}

	return &v1alpha1.IdentifyPeerResponse{
		Kind:        v1alpha1.IdentityKind_IDENTITY_KIND_USER,
		Subject:     uid,
		DisplayName: strings.TrimSpace(rec.info.DisplayName),
		Email:       strings.TrimSpace(rec.info.Email),
		Realm:       realm,
		MustMatch:   mustMatch,
	}, nil
}

func (p *Provider) whoIsEligibleLocked(pub *pubEntry, info WhoIsInfo) bool {
	if p.state != v1alpha1.State_STATE_READY || pub.state != v1alpha1.State_STATE_READY || p.realm == "" || p.controlURL == "" {
		return false
	}
	// Danger 1 & 6: app node AND peer WhoIs MUST both report the EXACT same control server as acasa's main node!
	if pub.controlURL == "" || pub.controlURL != p.controlURL {
		return false
	}
	if p.mode == ModeTailscale && p.controlURL != OfficialTailscaleControlURL {
		return false
	}
	if p.mode == ModeHeadscale {
		if p.serverPubKey == "" || pub.serverPubKey == "" || pub.serverPubKey != p.serverPubKey {
			return false
		}
	}
	whoCtrl, err := canonicalControlURL(info.ControlURL, p.mode == ModeHeadscale && p.allowLoopbackHTTP)
	if err != nil || whoCtrl != p.controlURL {
		return false
	}
	// Danger 7: tagged devices NEVER get an identity!
	if len(info.Tags) > 0 {
		return false
	}
	if info.ViaSubnetRouter || info.IsFunnel {
		return false
	}
	uid := strings.TrimSpace(info.UserID)
	if uid == "" || zeroIDRe.MatchString(uid) || strings.ContainsAny(uid, "@\uff20\ufe6b") {
		return false
	}
	if p.mode == ModeHeadscale && strings.TrimSpace(info.LoginName) == "" {
		return false
	}
	return true
}

// MakeDevice is not supported by Tailscale/Headscale (manages_devices=false).
func (p *Provider) MakeDevice(context.Context, *v1alpha1.MakeDeviceRequest) (*v1alpha1.MakeDeviceResponse, error) {
	return nil, status.Error(codes.Unimplemented, "provider does not manage devices")
}

// SetDevices is not supported by Tailscale/Headscale (manages_devices=false).
func (p *Provider) SetDevices(context.Context, *v1alpha1.SetDevicesRequest) (*v1alpha1.SetDevicesResponse, error) {
	return nil, status.Error(codes.Unimplemented, "provider does not manage devices")
}

func (p *Provider) choosePlacementLocked(sharedOutside bool) Placement {
	if sharedOutside {
		// Outside shares ALWAYS use a dedicated node (never a Service or main node).
		return PlacementDedicatedNode
	}
	if p.mode == ModeTailscale && p.useServices {
		return PlacementService
	}
	return PlacementMainNode
}

func (p *Provider) resetConnectionLocked(state v1alpha1.State, errCode string) {
	p.state = state
	p.errorCode = errCode
	p.actionURL = nil
	p.controlURL = ""
	p.serverPubKey = ""
	p.realm = ""
	p.peerRefs = make(map[string]map[string]peerRecord)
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

func computeRealm(mode Mode, controlURL, serverPubKey, nodeID string) string {
	if mode == ModeTailscale {
		return "tailscale"
	}
	pubKey := strings.TrimSpace(serverPubKey)
	nid := strings.TrimSpace(nodeID)
	if controlURL == "" || pubKey == "" || nid == "" || zeroIDRe.MatchString(nid) {
		return ""
	}
	return "hs|" + controlURL + "|" + pubKey + "|" + nid
}

func validateHeadscaleControlURL(raw string, allowLoopbackHTTP bool) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", errors.New("headscale requires control_url")
	}
	canon, err := canonicalControlURL(raw, allowLoopbackHTTP)
	if err != nil {
		return "", err
	}
	u, _ := url.Parse(canon)
	if u.Hostname() == officialTailscaleHost {
		return "", errors.New("headscale provider refuses official Tailscale control server")
	}
	return canon, nil
}

// canonicalControlURL validates and canonicalizes a control server URL:
//   - Requires https:// (or http:// ONLY when allowLoopbackHTTP AND host is loopback).
//   - Rejects userinfo, opaque URLs, queries, fragments, empty hostnames, and invalid ports.
//   - Lowercases scheme & host, strips trailing DNS dot, and omits default :443/:80.
func canonicalControlURL(raw string, allowLoopbackHTTP bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("empty control_url")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("invalid control_url")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return "", errors.New("control_url missing hostname")
	}
	switch scheme {
	case "https":
	case "http":
		if !allowLoopbackHTTP || !isLoopbackHost(host) {
			return "", errors.New("control_url must use https")
		}
	default:
		return "", errors.New("control_url must use https")
	}
	portStr := u.Port()
	if portStr != "" {
		port, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil || port == 0 {
			return "", errors.New("control_url port out of range")
		}
		if (scheme == "https" && port == 443) || (scheme == "http" && port == 80) {
			portStr = ""
		}
	}
	path := strings.TrimRight(u.Path, "/")
	if path != "" && path != "/" {
		return "", errors.New("control_url must not contain a path")
	}
	hostPort := host
	if strings.Contains(host, ":") {
		hostPort = "[" + host + "]"
	}
	if portStr != "" {
		hostPort = net.JoinHostPort(host, portStr)
	}
	return scheme + "://" + hostPort, nil
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

func decodeSettingsJSON(raw string, dst any, disallowUnknown bool) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if trimmed == "null" {
		return errors.New("settings must be a JSON object")
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	if disallowUnknown {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid settings JSON: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("trailing data in settings JSON")
	}
	return nil
}

// hasForwardingHeaders checks whether h already carries any proxy/forwarding
// header (matching underscores as hyphens, e.g. X_Forwarded_For). Per
// docs/architecture/network-identity.md, a Tailscale request carrying
// forwarding headers gets NO identity.
func hasForwardingHeaders(h http.Header) bool {
	for k, vals := range h {
		if len(vals) == 0 {
			continue
		}
		norm := strings.ToLower(strings.ReplaceAll(k, "_", "-"))
		if norm == "forwarded" || norm == "x-forwarded" || strings.HasPrefix(norm, "x-forwarded-") ||
			norm == "x-real-ip" || norm == "x-client-ip" || norm == "true-client-ip" ||
			norm == "cf-connecting-ip" || norm == "x-original-forwarded-for" || norm == "via" {
			return true
		}
	}
	return false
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
