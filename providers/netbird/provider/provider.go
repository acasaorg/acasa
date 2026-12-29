// Package provider implements the remote_access.v1alpha1 plugin contract for
// NetBird using embedded userspace peers (github.com/netbirdio/netbird/client/embed),
// enforcing Dangers 1, 3, 8, and 9 from
// docs/design/2026-12-24-more-remote-access-providers.md:
//   - Danger 1: Realm is "netbird:" + canonicalManagementURL + ":" + ownPeerPubKey.
//   - Per-app peer isolation: each published app runs its own embedded NetBird
//     peer with its own hostname/FQDN so browsers never share cookies across apps.
//   - Danger 3: Permanent USER identity requires a read-only API token, a
//     non-routing user-enrolled peer, NetBird Cloud or explicit admin
//     confirm_immutable_user_ids=true for self-hosted servers, and an ID that
//     does not contain '@' or match the user's email/name (NFKC normalized).
//   - Danger 8: With an API token, routing peers (/api/routes and
//     /api/networks/routers) get no identity.
//   - Danger 9: Every IdentifyPeer verifies live with our own connection's
//     PeerIdentityForIP and (when an API token is configured) live against the
//     NetBird REST API (exact single IP match + full name check; API error or
//     expired token yields NONE, never falling back to DEVICE_KEY).
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

const (
	// ProviderName is the registered remote_access.v1alpha1 provider identifier.
	ProviderName = "netbird"

	// DefaultManagementURL is NetBird Cloud's management server address.
	DefaultManagementURL = "https://api.netbird.io"

	cleanupTimeout = 10 * time.Second
)

const settingsSchema = `{
  "type": "object",
  "required": ["setup_key"],
  "properties": {
    "management_url": {
      "type": "string",
      "description": "HTTPS URL of your NetBird management server (default https://api.netbird.io)"
    },
    "setup_key": {
      "type": "string",
      "description": "Reusable NetBird setup key for acasa and per-app peers (never logged)"
    },
    "device_name": {
      "type": "string",
      "description": "Base device name for acasa in NetBird (default acasa)"
    },
    "api_token": {
      "type": "string",
      "description": "Optional read-only NetBird API token for permanent user identity and routing-peer checks (never logged)"
    },
    "api_url": {
      "type": "string",
      "description": "Optional HTTPS base URL of the NetBird REST API if different from management_url"
    },
    "confirm_immutable_user_ids": {
      "type": "boolean",
      "description": "For self-hosted NetBird servers: confirm that your identity provider uses an immutable sub or oid claim as user_id"
    },
    "expose_domain": {
      "type": "string",
      "description": "Optional custom domain for public internet Expose publications"
    }
  },
  "additionalProperties": false
}`

var (
	nameRe   = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	domainRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$`)
)

// Config configures a NetBird Provider.
type Config struct {
	// Backend drives embedded NetBird peers. Required (never silently falls back to a stub).
	Backend Backend
	// API queries the NetBird REST API when an api_token is configured.
	// Defaults to &HTTPManagementAPI{}.
	API ManagementAPI
	// AllowInsecureURLs permits http:// loopback URLs and empty setup_key in
	// offline tests only.
	AllowInsecureURLs bool
	// AllowUnknownSettings relaxes unknown JSON field rejection for the generic
	// SDK conformance suite. Production callers must leave this false.
	AllowUnknownSettings bool
	// AllowLoopbackPeers permits loopback caller IPs in local in-process tests only.
	AllowLoopbackPeers bool
}

type connectSettings struct {
	ManagementURL           string `json:"management_url"`
	SetupKey                string `json:"setup_key"`
	DeviceName              string `json:"device_name"`
	APIToken                string `json:"api_token"`
	APIURL                  string `json:"api_url"`
	ConfirmImmutableUserIDs bool   `json:"confirm_immutable_user_ids"`
	ExposeDomain            string `json:"expose_domain"`
}

type pubEntry struct {
	id            string
	name          string
	protocol      v1alpha1.Protocol
	port          uint16
	target        string
	audience      v1alpha1.Audience
	managementURL string
	runner        *pubRunner
	urls          []string
	state         v1alpha1.State
	gen           uint64
}

// Provider implements remoteaccess.Provider for NetBird.
type Provider struct {
	backend            Backend
	api                ManagementAPI
	allowInsecure      bool
	allowUnknown       bool
	allowLoopbackPeers bool
	gatewayToken       remoteaccess.GatewayToken

	lifecycleMu sync.Mutex

	mu                      sync.Mutex
	state                   v1alpha1.State
	errorCode               string
	managementURL           string
	apiURL                  string
	deviceName              string
	exposeDomain            string
	confirmImmutableUserIDs bool
	apiToken                func() string // function so fmt never prints the token
	realm                   string
	pubs                    map[string]*pubEntry
	peerRefs                map[string]*peerStore
	watchers                map[chan struct{}]struct{}
}

// New constructs a NetBird Provider. Backend is required so production callers
// can never silently fall back to an offline stub.
func New(cfg Config) (*Provider, error) {
	if cfg.Backend == nil {
		return nil, errors.New("netbird: Backend is required")
	}
	api := cfg.API
	if api == nil {
		api = &HTTPManagementAPI{}
	}
	return &Provider{
		backend:            cfg.Backend,
		api:                api,
		allowInsecure:      cfg.AllowInsecureURLs,
		allowUnknown:       cfg.AllowUnknownSettings,
		allowLoopbackPeers: cfg.AllowLoopbackPeers,
		state:              v1alpha1.State_STATE_OFF,
		pubs:               make(map[string]*pubEntry),
		peerRefs:           make(map[string]*peerStore),
		watchers:           make(map[chan struct{}]struct{}),
	}, nil
}

// Close disconnects the NetBird provider and stops all active peers.
func (p *Provider) Close() error {
	_, err := p.Disconnect(context.Background(), &v1alpha1.DisconnectRequest{})
	return err
}

// GetCapabilities reports NetBird's immutable capabilities: per-app peers,
// HTTP + TCP, private network + internet Expose, and permanent user identity
// when configured with a read-only API token.
func (p *Provider) GetCapabilities(context.Context, *v1alpha1.GetCapabilitiesRequest) (*v1alpha1.GetCapabilitiesResponse, error) {
	return &v1alpha1.GetCapabilitiesResponse{
		Provider:         ProviderName,
		SharesSingleApps: true,
		ProvidesHttps:    false,
		Audiences: []v1alpha1.Audience{
			v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
			v1alpha1.Audience_AUDIENCE_INTERNET,
		},
		Protocols: []v1alpha1.Protocol{
			v1alpha1.Protocol_PROTOCOL_HTTP,
			v1alpha1.Protocol_PROTOCOL_TCP,
		},
		BestIdentity:   v1alpha1.IdentityKind_IDENTITY_KIND_USER,
		SettingsSchema: settingsSchema,
		ManagesDevices: false,
	}, nil
}

// SetGatewayToken replaces the in-memory gateway forwarding secret.
func (p *Provider) SetGatewayToken(_ context.Context, req *v1alpha1.SetGatewayTokenRequest) (*v1alpha1.SetGatewayTokenResponse, error) {
	if err := p.gatewayToken.Set(req.GetToken()); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &v1alpha1.SetGatewayTokenResponse{}, nil
}

// Connect validates settings, tears down any prior session, connects acasa's
// main embedded NetBird peer, and sets Realm = "netbird:" + managementURL + ":" + pubKey.
func (p *Provider) Connect(ctx context.Context, req *v1alpha1.ConnectRequest) (*v1alpha1.ConnectResponse, error) {
	s, err := parseConnectSettings(req.GetSettings(), p.allowUnknown)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	mgmtURL, apiURL, deviceName, exposeDomain, err := validateConnectSettings(s, p.allowInsecure)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}

	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}

	p.mu.Lock()
	wasConnected := p.state == v1alpha1.State_STATE_READY
	oldRunners := p.blockAllRunnersLocked(v1alpha1.State_STATE_WORKING, "")
	p.mu.Unlock()
	for _, r := range oldRunners {
		r.block()
	}
	if wasConnected {
		discCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		discErr := p.backend.DisconnectMain(discCtx)
		cancel()
		if discErr == nil {
			for _, r := range oldRunners {
				r.stop()
			}
			p.mu.Lock()
			p.clearRunnersLocked(oldRunners)
			p.mu.Unlock()
		}
	}

	info, err := p.backend.ConnectMain(ctx, mgmtURL, deviceName, strings.TrimSpace(s.SetupKey))
	if err != nil {
		p.mu.Lock()
		p.markFailedLocked("connect_failed")
		p.mu.Unlock()
		return nil, status.Error(codes.Unavailable, "netbird connect failed")
	}

	pubKey := strings.TrimSpace(info.PubKey)
	if pubKey == "" {
		discCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		_ = p.backend.DisconnectMain(discCtx)
		cancel()
		p.mu.Lock()
		stopRunners := p.teardownLocked(v1alpha1.State_STATE_FAILED, "missing_peer_key")
		p.mu.Unlock()
		for _, r := range stopRunners {
			r.stop()
		}
		return nil, status.Error(codes.Internal, "netbird peer returned empty public key")
	}

	// Verify actual management URL matches configured canonical URL (Danger 1).
	if info.ManagementURL != "" {
		actualMgmt, canonErr := canonicalURL(info.ManagementURL, p.allowInsecure)
		if canonErr != nil || actualMgmt != mgmtURL {
			discCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
			_ = p.backend.DisconnectMain(discCtx)
			cancel()
			p.mu.Lock()
			stopRunners := p.teardownLocked(v1alpha1.State_STATE_FAILED, "management_url_mismatch")
			p.mu.Unlock()
			for _, r := range stopRunners {
				r.stop()
			}
			return nil, status.Error(codes.FailedPrecondition, "netbird connected to unexpected management server")
		}
	}

	tokCopy := strings.TrimSpace(s.APIToken)
	var tokFn func() string
	if tokCopy != "" {
		tokFn = func() string { return tokCopy }
	}

	p.mu.Lock()
	stopRunners := p.collectRunnersLocked()
	p.pubs = make(map[string]*pubEntry)
	p.managementURL = mgmtURL
	p.apiURL = apiURL
	p.deviceName = deviceName
	p.exposeDomain = exposeDomain
	p.confirmImmutableUserIDs = s.ConfirmImmutableUserIDs
	p.apiToken = tokFn
	p.realm = "netbird:" + mgmtURL + ":" + pubKey
	p.state = v1alpha1.State_STATE_READY
	p.errorCode = ""
	p.peerRefs = make(map[string]*peerStore)
	p.notifyLocked()
	p.mu.Unlock()
	for _, r := range stopRunners {
		r.stop()
	}
	return &v1alpha1.ConnectResponse{}, nil
}

// Disconnect blocks all publication listeners immediately (closing all open
// WebSockets and TCP connections), tears down all app peers and the main peer,
// and moves status to STATE_OFF. If teardown fails, the provider and its
// publications stay STATE_FAILED with all runners blocked.
func (p *Provider) Disconnect(ctx context.Context, _ *v1alpha1.DisconnectRequest) (*v1alpha1.DisconnectResponse, error) {
	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()

	p.mu.Lock()
	runners := p.collectRunnersLocked()
	for _, pub := range p.pubs {
		pub.gen++
		pub.urls = nil
	}
	p.peerRefs = make(map[string]*peerStore)
	p.mu.Unlock()
	for _, r := range runners {
		r.block()
	}

	discCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	err := p.backend.DisconnectMain(discCtx)
	cancel()
	if err != nil {
		p.mu.Lock()
		p.state = v1alpha1.State_STATE_FAILED
		p.errorCode = "disconnect_failed"
		p.realm = ""
		p.apiToken = nil
		p.peerRefs = make(map[string]*peerStore)
		for _, pub := range p.pubs {
			pub.state = v1alpha1.State_STATE_FAILED
			pub.urls = nil
		}
		p.notifyLocked()
		p.mu.Unlock()
		return nil, status.Error(codes.Unavailable, "netbird disconnect failed")
	}

	p.mu.Lock()
	stopRunners := p.teardownLocked(v1alpha1.State_STATE_OFF, "")
	p.mu.Unlock()
	for _, r := range stopRunners {
		r.stop()
	}
	return &v1alpha1.DisconnectResponse{}, nil
}

// WatchStatus streams the current status snapshot first, then every change.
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

// Publish starts one dedicated embedded NetBird peer for pubID (preventing
// cross-app cookie sharing) and listens for HTTP or TCP traffic, optionally
// exposing it publicly via NetBird Expose for AUDIENCE_INTERNET.
func (p *Provider) Publish(ctx context.Context, req *v1alpha1.PublishRequest) (*v1alpha1.PublishResponse, error) {
	pubID := strings.TrimSpace(req.GetId())
	if pubID == "" {
		return nil, status.Error(codes.InvalidArgument, "publication id is required")
	}
	name := strings.TrimSpace(strings.ToLower(req.GetName()))
	if !nameRe.MatchString(name) {
		return nil, status.Error(codes.InvalidArgument, "invalid publication name")
	}
	proto := req.GetProtocol()
	if proto != v1alpha1.Protocol_PROTOCOL_HTTP && proto != v1alpha1.Protocol_PROTOCOL_TCP {
		return nil, status.Error(codes.InvalidArgument, "unsupported protocol")
	}
	aud := req.GetAudience()
	if aud != v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK && aud != v1alpha1.Audience_AUDIENCE_INTERNET {
		return nil, status.Error(codes.InvalidArgument, "unsupported audience")
	}
	if req.GetPort() > 65535 {
		return nil, status.Error(codes.InvalidArgument, "port out of range")
	}

	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}

	var (
		nextGen      uint64 = 1
		runnerToStop *pubRunner
		devicePrefix string
		exposeDomain string
		mgmtURL      string
	)
	p.mu.Lock()
	if p.state != v1alpha1.State_STATE_READY {
		p.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "provider is not connected")
	}
	devicePrefix = p.deviceName
	exposeDomain = p.exposeDomain
	mgmtURL = p.managementURL
	if old, exists := p.pubs[pubID]; exists {
		delete(p.peerRefs, pubID)
		old.gen++
		nextGen = old.gen + 1
		changing := old.audience != aud || old.protocol != proto
		if aud == v1alpha1.Audience_AUDIENCE_INTERNET {
			old.audience = v1alpha1.Audience_AUDIENCE_INTERNET
		}
		if proto == v1alpha1.Protocol_PROTOCOL_TCP {
			old.protocol = v1alpha1.Protocol_PROTOCOL_TCP
		}
		if changing {
			runnerToStop = old.runner
			old.runner = nil
		}
	}
	p.mu.Unlock()
	if runnerToStop != nil {
		runnerToStop.stop()
	}

	port := effectivePort(proto, req.GetPort())
	peerName := appPeerDeviceName(devicePrefix, name)
	info, ln, err := p.backend.StartAppPeer(ctx, pubID, peerName, proto, aud, port, exposeDomain)
	if err != nil {
		var prevRunner *pubRunner
		p.mu.Lock()
		if old, exists := p.pubs[pubID]; exists {
			prevRunner = old.runner
			old.runner = nil
			old.urls = nil
			old.state = v1alpha1.State_STATE_FAILED
			old.gen = nextGen
		} else {
			p.pubs[pubID] = &pubEntry{
				id:            pubID,
				name:          name,
				protocol:      proto,
				port:          port,
				target:        req.GetTarget(),
				audience:      aud,
				managementURL: mgmtURL,
				state:         v1alpha1.State_STATE_FAILED,
				gen:           nextGen,
			}
		}
		delete(p.peerRefs, pubID)
		p.notifyLocked()
		p.mu.Unlock()
		if prevRunner != nil {
			prevRunner.stop()
		}
		return nil, status.Error(codes.Unavailable, "start netbird app peer failed")
	}

	actualMgmt := mgmtURL
	if info.ManagementURL != "" {
		if canon, canonErr := canonicalURL(info.ManagementURL, p.allowInsecure); canonErr == nil {
			actualMgmt = canon
		}
	}

	urls := formatPubURLs(info, proto, aud, port)
	var runner *pubRunner
	if ln != nil {
		runner = p.startRunner(pubID, proto, req.GetTarget(), ln)
	}

	var prevRunner *pubRunner
	p.mu.Lock()
	if old, exists := p.pubs[pubID]; exists {
		prevRunner = old.runner
	}
	delete(p.peerRefs, pubID)
	p.pubs[pubID] = &pubEntry{
		id:            pubID,
		name:          name,
		protocol:      proto,
		port:          port,
		target:        req.GetTarget(),
		audience:      aud,
		managementURL: actualMgmt,
		runner:        runner,
		urls:          urls,
		state:         v1alpha1.State_STATE_READY,
		gen:           nextGen,
	}
	p.notifyLocked()
	p.mu.Unlock()
	if prevRunner != nil {
		prevRunner.stop()
	}
	return &v1alpha1.PublishResponse{}, nil
}

// Unpublish immediately blocks the peer's listener (closing all open HTTP,
// WebSocket, and TCP connections), forgets all peer refs, and stops the app's
// dedicated NetBird peer. If stopping fails, the publication stays STATE_FAILED
// with its runner blocked so no visitor reaches the gateway.
func (p *Provider) Unpublish(ctx context.Context, req *v1alpha1.UnpublishRequest) (*v1alpha1.UnpublishResponse, error) {
	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}

	pubID := req.GetId()
	p.mu.Lock()
	old := p.pubs[pubID]
	if old == nil {
		delete(p.peerRefs, pubID)
		p.mu.Unlock()
		return &v1alpha1.UnpublishResponse{}, nil
	}
	runner := old.runner
	old.gen++
	delete(p.peerRefs, pubID)
	p.mu.Unlock()

	if runner != nil {
		runner.block()
	}

	if err := p.backend.StopAppPeer(ctx, pubID); err != nil {
		p.mu.Lock()
		if cur, exists := p.pubs[pubID]; exists {
			cur.state = v1alpha1.State_STATE_FAILED
			cur.urls = nil
		}
		p.notifyLocked()
		p.mu.Unlock()
		return nil, status.Error(codes.Unavailable, "stop netbird app peer failed")
	}

	p.mu.Lock()
	var stopRunner *pubRunner
	if cur, exists := p.pubs[pubID]; exists {
		stopRunner = cur.runner
		delete(p.pubs, pubID)
	}
	delete(p.peerRefs, pubID)
	p.notifyLocked()
	p.mu.Unlock()
	if stopRunner != nil {
		stopRunner.stop()
	}
	return &v1alpha1.UnpublishResponse{}, nil
}

// MakeDevice is unsupported by NetBird (manages_devices=false).
func (p *Provider) MakeDevice(context.Context, *v1alpha1.MakeDeviceRequest) (*v1alpha1.MakeDeviceResponse, error) {
	return nil, status.Error(codes.Unimplemented, "provider does not manage devices")
}

// SetDevices is unsupported by NetBird (manages_devices=false).
func (p *Provider) SetDevices(context.Context, *v1alpha1.SetDevicesRequest) (*v1alpha1.SetDevicesResponse, error) {
	return nil, status.Error(codes.Unimplemented, "provider does not manage devices")
}

func (p *Provider) collectRunnersLocked() []*pubRunner {
	runners := make([]*pubRunner, 0, len(p.pubs))
	for _, pub := range p.pubs {
		if pub.runner != nil {
			runners = append(runners, pub.runner)
		}
	}
	return runners
}

func (p *Provider) blockAllRunnersLocked(newState v1alpha1.State, errCode string) []*pubRunner {
	runners := p.collectRunnersLocked()
	for _, pub := range p.pubs {
		pub.urls = nil
		pub.state = v1alpha1.State_STATE_OFF
		pub.gen++
	}
	p.state = newState
	p.errorCode = errCode
	p.managementURL = ""
	p.apiURL = ""
	p.apiToken = nil
	p.realm = ""
	p.peerRefs = make(map[string]*peerStore)
	p.notifyLocked()
	return runners
}

func (p *Provider) clearRunnersLocked(stopped []*pubRunner) {
	byPtr := make(map[*pubRunner]struct{}, len(stopped))
	for _, r := range stopped {
		byPtr[r] = struct{}{}
	}
	for _, pub := range p.pubs {
		if _, ok := byPtr[pub.runner]; ok {
			pub.runner = nil
		}
	}
}

func (p *Provider) markFailedLocked(errCode string) {
	for _, pub := range p.pubs {
		pub.urls = nil
		if pub.runner != nil {
			pub.state = v1alpha1.State_STATE_FAILED
		} else {
			pub.state = v1alpha1.State_STATE_OFF
		}
		pub.gen++
	}
	p.state = v1alpha1.State_STATE_FAILED
	p.errorCode = errCode
	p.managementURL = ""
	p.apiURL = ""
	p.apiToken = nil
	p.realm = ""
	p.peerRefs = make(map[string]*peerStore)
	p.notifyLocked()
}

func (p *Provider) teardownLocked(newState v1alpha1.State, errCode string) []*pubRunner {
	runners := p.collectRunnersLocked()
	for _, pub := range p.pubs {
		pub.runner = nil
		pub.urls = nil
		pub.state = v1alpha1.State_STATE_OFF
		pub.gen++
	}
	p.state = newState
	p.errorCode = errCode
	p.managementURL = ""
	p.apiURL = ""
	p.apiToken = nil
	p.realm = ""
	p.peerRefs = make(map[string]*peerStore)
	p.notifyLocked()
	return runners
}

func (p *Provider) snapshotLocked() *v1alpha1.WatchStatusResponse {
	pubs := make([]*v1alpha1.Publication, 0, len(p.pubs))
	for _, pub := range p.pubs {
		pubs = append(pubs, &v1alpha1.Publication{
			Id:    pub.id,
			State: pub.state,
			Urls:  slices.Clone(pub.urls),
		})
	}
	slices.SortFunc(pubs, func(a, b *v1alpha1.Publication) int {
		return strings.Compare(a.GetId(), b.GetId())
	})
	return &v1alpha1.WatchStatusResponse{
		State:        p.state,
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

func parseConnectSettings(raw string, allowUnknown bool) (connectSettings, error) {
	var s connectSettings
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return s, nil
	}
	if !strings.HasPrefix(trimmed, "{") {
		return s, errors.New("settings must be a JSON object")
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	if !allowUnknown {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(&s); err != nil {
		return s, fmt.Errorf("invalid settings JSON: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return s, errors.New("trailing data after settings JSON")
	}
	return s, nil
}

func validateConnectSettings(s connectSettings, allowInsecure bool) (mgmtURL, apiURL, deviceName, exposeDomain string, err error) {
	rawMgmt := strings.TrimSpace(s.ManagementURL)
	if rawMgmt == "" {
		rawMgmt = DefaultManagementURL
	}
	mgmtURL, err = canonicalURL(rawMgmt, allowInsecure)
	if err != nil {
		return "", "", "", "", fmt.Errorf("invalid management_url: %w", err)
	}

	rawAPI := strings.TrimSpace(s.APIURL)
	if rawAPI == "" {
		apiURL = mgmtURL
	} else {
		apiURL, err = canonicalURL(rawAPI, allowInsecure)
		if err != nil {
			return "", "", "", "", fmt.Errorf("invalid api_url: %w", err)
		}
	}

	if !allowInsecure && strings.TrimSpace(s.SetupKey) == "" {
		return "", "", "", "", errors.New("netbird requires setup_key")
	}

	deviceName = strings.TrimSpace(strings.ToLower(s.DeviceName))
	if deviceName == "" {
		deviceName = "acasa"
	}
	if !nameRe.MatchString(deviceName) {
		return "", "", "", "", errors.New("invalid device_name")
	}

	exposeDomain = strings.TrimSuffix(strings.TrimSpace(strings.ToLower(s.ExposeDomain)), ".")
	if exposeDomain != "" && !domainRe.MatchString(exposeDomain) {
		return "", "", "", "", errors.New("invalid expose_domain")
	}

	return mgmtURL, apiURL, deviceName, exposeDomain, nil
}

func canonicalURL(raw string, allowInsecure bool) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("malformed URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && (!allowInsecure || scheme != "http") {
		return "", errors.New("URL must use https")
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return "", errors.New("missing host")
	}
	port := u.Port()
	if port != "" {
		pNum, err := strconv.Atoi(port)
		if err != nil || pNum <= 0 || pNum > 65535 {
			return "", errors.New("invalid port")
		}
		if (scheme == "https" && pNum == 443) || (scheme == "http" && pNum == 80) {
			port = ""
		} else {
			port = strconv.Itoa(pNum)
		}
	}
	u.Scheme = scheme
	switch {
	case port != "":
		u.Host = net.JoinHostPort(host, port)
	case strings.Contains(host, ":"):
		u.Host = "[" + host + "]"
	default:
		u.Host = host
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

func isNetBirdCloudURL(canonicalMgmtURL string) bool {
	return canonicalMgmtURL == DefaultManagementURL
}

func effectivePort(proto v1alpha1.Protocol, reqPort uint32) uint16 {
	if reqPort > 0 && reqPort <= 65535 {
		return uint16(reqPort)
	}
	if proto == v1alpha1.Protocol_PROTOCOL_TCP {
		return 8080
	}
	return 80
}

func appPeerDeviceName(prefix, appName string) string {
	full := prefix + "-" + appName
	if len(full) <= 63 {
		return full
	}
	return strings.TrimRight(full[:63], "-")
}

func formatPubURLs(info PeerInfo, proto v1alpha1.Protocol, aud v1alpha1.Audience, port uint16) []string {
	if aud == v1alpha1.Audience_AUDIENCE_INTERNET {
		if u := strings.TrimSpace(info.PublicURL); u != "" {
			return []string{u}
		}
		return nil
	}
	host := trimFQDN(info.FQDN)
	if host == "" {
		host = strings.TrimSpace(info.IP)
	}
	if host == "" {
		return nil
	}
	if proto == v1alpha1.Protocol_PROTOCOL_TCP {
		return []string{fmt.Sprintf("tcp://%s:%d", host, port)}
	}
	if port == 80 {
		return []string{"http://" + host}
	}
	return []string{fmt.Sprintf("http://%s:%d", host, port)}
}
