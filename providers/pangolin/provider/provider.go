// Package provider implements the remote_access.v1alpha1 plugin contract for
// Pangolin + Newt, enforcing Dangers 1, 2, 3, 4, and 9 from
// docs/design/2026-12-24-more-remote-access-providers.md:
//   - Danger 1: Realm is "pangolin:" + canonicalServerURL + ":" + orgID.
//   - Danger 2: Each publication binds a dedicated random loopback port so
//     private vs public resources are strictly isolated by port; public
//     resources NEVER yield IDENTITY_KIND_USER (at most NAME_ONLY); Newt
//     versions below 1.19.0 are refused; Pangolin API verifies only the
//     expected private HTTP resource points to the private port; audience
//     changes tighten immediately before calling Pangolin and forget old refs.
//   - Danger 3: Permanent USER identity is returned ONLY for Pangolin native
//     accounts or OIDC IdPs confirmed by the API to match by immutable "sub"
//     or "oid" (never email/username/display-name, NFC/NFKC normalized);
//     unconfirmed IdPs downgrade to NAME_ONLY; empty/zero IDs yield NONE.
//   - Danger 4: Every loopback TCP listener is wrapped with
//     remoteaccess.LocalPeerAuth before reading bytes so only this plugin or
//     its Newt child may connect.
//   - Danger 9: Every IdentifyPeer call re-verifies LIVE with the Pangolin API
//     that the validated client address still belongs to the user and still has
//     resource access (zero stale cache; API error/expired token/TOCTOU -> NONE).
package provider

import (
	"container/list"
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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/unicode/norm"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

const (
	// ProviderName is the registered remote_access.v1alpha1 provider identifier.
	ProviderName = "pangolin"

	// MinNewtMajor is the minimum supported Newt major version (Danger 2).
	MinNewtMajor = 1
	// MinNewtMinor is the minimum supported Newt minor version (1.19.0+ sets Remote-User-Id).
	MinNewtMinor = 19

	maxPeerRefsPerPub    = 4096
	cleanupTimeout       = 5 * time.Second
	proxyReadHeaderDelay = 10 * time.Second
)

const settingsSchema = `{
  "type": "object",
  "required": ["server_url", "org_id", "newt_id", "newt_secret", "api_token"],
  "properties": {
    "server_url": {
      "type": "string",
      "description": "HTTPS URL of your Pangolin server"
    },
    "org_id": {
      "type": "string",
      "description": "Pangolin organization identifier"
    },
    "newt_id": {
      "type": "string",
      "description": "Newt site ID"
    },
    "newt_secret": {
      "type": "string",
      "description": "Newt site secret (never logged)"
    },
    "api_token": {
      "type": "string",
      "description": "Pangolin API token for verifying resources and user access (never logged)"
    }
  },
  "additionalProperties": false
}`

var (
	zeroIDRe   = regexp.MustCompile(`^(?:[+-]?0+|0[xX]0+|\{?0{8}-0{4}-0{4}-0{4}-0{12}\}?|0{32})$`)
	orgIDRe    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
	pubNameRe  = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	semverRe   = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)$`)
	allowedIDP = map[string]bool{"sub": true, "oid": true}
)

// AccessCheck describes the live Pangolin API verification result for one
// caller on a private resource (Dangers 2, 3, and 9).
type AccessCheck struct {
	Allowed             bool   // Client at clientAddr still belongs to UserID and may use resourceID.
	OnlyExpectedPrivate bool   // API confirmed ONLY this expected private HTTP resource targets localPort (Danger 2).
	NativeAccount       bool   // True for Pangolin's own built-in user accounts (Danger 3).
	IDPSubjectClaim     string // For OIDC IdPs: must be "sub" or "oid" to count as permanent (Danger 3).
	DisplayName         string
	Email               string
}

// ResourceStatus describes a Pangolin resource provisioned for one publication.
type ResourceStatus struct {
	ResourceID string
	URL        string
}

// API abstracts Pangolin's control-plane API and Newt process lifecycle so the
// provider runs cleanly in both production and offline local tests.
type API interface {
	Connect(ctx context.Context, serverURL, orgID, newtID, newtSecret, apiToken string) (newtVersion string, err error)
	Disconnect(ctx context.Context) error
	EnsureResource(ctx context.Context, pubID, name string, protocol v1alpha1.Protocol, audience v1alpha1.Audience, localPort uint16) (ResourceStatus, error)
	DeleteResource(ctx context.Context, pubID, resourceID string) error
	// VerifyAccess MUST perform a live check (no stale cache) verifying Danger 2
	// (only expected private HTTP resource targets localPort), Danger 3
	// (permanent native or sub/oid IdP), and Danger 9 (clientAddr still belongs
	// to userID and may still reach resourceID).
	VerifyAccess(ctx context.Context, orgID, resourceID string, localPort uint16, userID string, clientAddr netip.Addr) (AccessCheck, error)
}

// Config configures a Pangolin Provider.
type Config struct {
	// API is the Pangolin + Newt control-plane implementation. Required unless Fake is true.
	API API
	// Fake enables the offline in-memory stub API (for tests and --fake mode only).
	Fake bool
	// LocalPeerAuth verifies loopback connections come from this process or its
	// Newt child (Danger 4). Defaults to remoteaccess.NewLocalPeerAuth().
	LocalPeerAuth *remoteaccess.LocalPeerAuth
	// AllowInsecureServerURL permits http:// and default server_url/org_id/credentials
	// in local conformance/unit tests only.
	AllowInsecureServerURL bool
	// AllowUnknownSettings relaxes unknown JSON field rejection for the generic
	// SDK conformance suite. Production callers must leave this false.
	AllowUnknownSettings bool
}

type connectSettings struct {
	ServerURL  string `json:"server_url"`
	OrgID      string `json:"org_id"`
	NewtID     string `json:"newt_id"`
	NewtSecret string `json:"newt_secret"`
	APIToken   string `json:"api_token"`
}

type pubEntry struct {
	id         string
	name       string
	protocol   v1alpha1.Protocol
	port       uint32
	target     string
	audience   v1alpha1.Audience
	localPort  uint16
	runner     *pubRunner
	resourceID string
	urls       []string
	state      v1alpha1.State
	gen        uint64
}

type peerRecord struct {
	pubGen      uint64
	resourceID  string
	localPort   uint16
	audience    v1alpha1.Audience
	userID      string
	username    string
	displayName string
	email       string
	clientAddr  netip.Addr
	elem        *list.Element
}

type peerStore struct {
	records map[string]*peerRecord
	order   *list.List // front = oldest, back = newest; elements hold peerRef string
}

func newPeerStore() *peerStore {
	return &peerStore{
		records: make(map[string]*peerRecord),
		order:   list.New(),
	}
}

func (s *peerStore) add(ref string, rec peerRecord) {
	if existing, ok := s.records[ref]; ok {
		s.order.Remove(existing.elem)
		delete(s.records, ref)
	}
	for len(s.records) >= maxPeerRefsPerPub {
		oldest := s.order.Front()
		if oldest == nil {
			break
		}
		s.order.Remove(oldest)
		if key, ok := oldest.Value.(string); ok {
			delete(s.records, key)
		}
	}
	rec.elem = s.order.PushBack(ref)
	cp := rec
	s.records[ref] = &cp
}

func (s *peerStore) get(ref string) (peerRecord, bool) {
	if s == nil {
		return peerRecord{}, false
	}
	rec, ok := s.records[ref]
	if !ok {
		return peerRecord{}, false
	}
	return *rec, true
}

// Provider implements remoteaccess.Provider for Pangolin + Newt.
type Provider struct {
	api           API
	peerAuth      *remoteaccess.LocalPeerAuth
	allowInsecure bool
	allowUnknown  bool
	gatewayToken  remoteaccess.GatewayToken

	lifecycleMu sync.Mutex

	mu        sync.Mutex
	state     v1alpha1.State
	errorCode string
	serverURL string
	orgID     string
	realm     string
	pubs      map[string]*pubEntry
	peerRefs  map[string]*peerStore
	watchers  map[chan struct{}]struct{}
}

// New constructs a Pangolin Provider. It refuses to silently fall back to a
// fake API unless cfg.Fake is explicitly set.
func New(cfg Config) (*Provider, error) {
	api := cfg.API
	if api == nil {
		if !cfg.Fake {
			return nil, errors.New("pangolin: API client is required (set Fake or pass --fake for offline testing)")
		}
		api = &memoryAPI{}
	}
	auth := cfg.LocalPeerAuth
	if auth == nil {
		auth = remoteaccess.NewLocalPeerAuth()
	}
	return &Provider{
		api:           api,
		peerAuth:      auth,
		allowInsecure: cfg.AllowInsecureServerURL,
		allowUnknown:  cfg.AllowUnknownSettings,
		state:         v1alpha1.State_STATE_OFF,
		pubs:          make(map[string]*pubEntry),
		peerRefs:      make(map[string]*peerStore),
		watchers:      make(map[chan struct{}]struct{}),
	}, nil
}

// VerifyNewtVersion enforces Danger 2: Newt older than 1.19.0 (or malformed/
// prerelease strings) is refused because older Newt does not set identity headers.
func VerifyNewtVersion(ver string) error {
	trimmed := strings.TrimSpace(ver)
	m := semverRe.FindStringSubmatch(trimmed)
	if m == nil {
		return fmt.Errorf("invalid Newt version %q", trimmed)
	}
	major, err1 := strconv.Atoi(m[1])
	minor, err2 := strconv.Atoi(m[2])
	_, err3 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return fmt.Errorf("invalid Newt version %q", trimmed)
	}
	if major < MinNewtMajor || (major == MinNewtMajor && minor < MinNewtMinor) {
		return fmt.Errorf("newt %s is too old; minimum supported version is %d.%d.0", trimmed, MinNewtMajor, MinNewtMinor)
	}
	return nil
}

// GetCapabilities reports Pangolin's immutable capabilities: per-app sharing,
// HTTPS on user's domain, BOTH private_network and internet audiences, HTTP and TCP.
func (p *Provider) GetCapabilities(context.Context, *v1alpha1.GetCapabilitiesRequest) (*v1alpha1.GetCapabilitiesResponse, error) {
	return &v1alpha1.GetCapabilitiesResponse{
		Provider:         ProviderName,
		SharesSingleApps: true,
		ProvidesHttps:    true,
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

// Connect validates settings, tears down any prior session, connects to
// Pangolin/Newt, enforces Newt >= 1.19.0 (Danger 2), and establishes the
// organization-scoped realm (Danger 1).
func (p *Provider) Connect(ctx context.Context, req *v1alpha1.ConnectRequest) (*v1alpha1.ConnectResponse, error) {
	s, err := parseConnectSettings(req.GetSettings(), p.allowUnknown)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	srvURL, orgID, err := validateConnectSettings(s, p.allowInsecure)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}

	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}

	// Tear down any previous connection & peer references before connecting to
	// prevent cross-realm/cross-org identity reuse (Dangers 1 & 9).
	p.mu.Lock()
	wasConnected := p.state == v1alpha1.State_STATE_READY
	oldRunners := p.blockAllRunnersLocked(v1alpha1.State_STATE_WORKING, "")
	p.mu.Unlock()
	for _, r := range oldRunners {
		r.block()
	}
	if wasConnected {
		discCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		discErr := p.api.Disconnect(discCtx)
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

	newtVer, err := p.api.Connect(ctx, srvURL, orgID, s.NewtID, s.NewtSecret, s.APIToken)
	if err != nil {
		p.mu.Lock()
		p.markFailedLocked("connect_failed")
		p.mu.Unlock()
		return nil, status.Error(codes.Unavailable, "pangolin connect failed")
	}
	if err := VerifyNewtVersion(newtVer); err != nil {
		discCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		_ = p.api.Disconnect(discCtx)
		cancel()
		p.mu.Lock()
		stopRunners := p.teardownLocked(v1alpha1.State_STATE_FAILED, "newt_too_old")
		p.mu.Unlock()
		for _, r := range stopRunners {
			r.stop()
		}
		return nil, status.Errorf(codes.FailedPrecondition, "%v", err)
	}

	p.mu.Lock()
	stopRunners := p.collectRunnersLocked()
	p.pubs = make(map[string]*pubEntry)
	p.serverURL = srvURL
	p.orgID = orgID
	p.realm = "pangolin:" + srvURL + ":" + orgID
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

// Disconnect blocks all local publication listeners immediately (closing open
// WebSockets and TCP streams while holding the local ports until remote
// teardown succeeds), disconnects Newt, and moves status to STATE_OFF. If
// remote disconnect fails, the provider and its publications stay STATE_FAILED
// and keep holding their loopback ports in reject-only mode.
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
	err := p.api.Disconnect(discCtx)
	cancel()
	if err != nil {
		p.mu.Lock()
		p.state = v1alpha1.State_STATE_FAILED
		p.errorCode = "disconnect_failed"
		p.realm = ""
		p.peerRefs = make(map[string]*peerStore)
		for _, pub := range p.pubs {
			pub.state = v1alpha1.State_STATE_FAILED
			pub.urls = nil
		}
		p.notifyLocked()
		p.mu.Unlock()
		return nil, status.Error(codes.Unavailable, "pangolin disconnect failed")
	}

	p.mu.Lock()
	stopRunners := p.teardownLocked(v1alpha1.State_STATE_OFF, "")
	p.mu.Unlock()
	for _, r := range stopRunners {
		r.stop()
	}
	return &v1alpha1.DisconnectResponse{}, nil
}

// WatchStatus sends the current status snapshot first, then every change.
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

// Publish binds a dedicated random loopback port (127.0.0.1:0) wrapped with
// remoteaccess.LocalPeerAuth (Dangers 2 & 4) and registers/updates the Pangolin
// resource via API. Before updating an existing publication, all prior peer
// references are forgotten and any stricter audience/protocol takes effect
// immediately so a failed or in-flight transition can never widen trust.
func (p *Provider) Publish(ctx context.Context, req *v1alpha1.PublishRequest) (*v1alpha1.PublishResponse, error) {
	pubID := strings.TrimSpace(req.GetId())
	if pubID == "" {
		return nil, status.Error(codes.InvalidArgument, "publication id is required")
	}
	name := strings.TrimSpace(strings.ToLower(req.GetName()))
	if !pubNameRe.MatchString(name) {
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

	// Danger 2: Before calling Pangolin remotely, forget every existing peerRef
	// and tighten audience/protocol immediately if an update is in progress so
	// even an in-flight or halfway-failed change can never widen identity trust.
	var nextGen uint64 = 1
	var runnerToStop *pubRunner
	p.mu.Lock()
	if p.state != v1alpha1.State_STATE_READY {
		p.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "provider is not connected")
	}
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
			old.localPort = 0
		}
	}
	p.mu.Unlock()
	if runnerToStop != nil {
		runnerToStop.stop()
	}

	// Danger 2 & 4: Bind a dedicated random loopback port and wrap it with
	// LocalPeerAuth BEFORE accepting or reading any bytes.
	var lc net.ListenConfig
	rawLn, err := lc.Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, status.Errorf(codes.Internal, "bind loopback port: %v", err)
	}
	tcpAddr, ok := rawLn.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.Port <= 0 || tcpAddr.Port > 65535 {
		_ = rawLn.Close()
		return nil, status.Error(codes.Internal, "invalid loopback listener address")
	}
	localPort := uint16(tcpAddr.Port)
	authLn := p.peerAuth.Listener(rawLn)

	res, err := p.api.EnsureResource(ctx, pubID, name, proto, aud, localPort)
	if err != nil {
		// Hold the newly bound loopback port in reject-only mode and record the
		// publication as STATE_FAILED so that if the remote resource was created
		// (e.g. a lost answer), no visitor reaches the gateway and a subsequent
		// Unpublish cleans it up.
		held := newBlockedRunner(authLn)
		var prevRunner *pubRunner
		p.mu.Lock()
		if old, exists := p.pubs[pubID]; exists {
			prevRunner = old.runner
			old.runner = held
			old.localPort = 0
			old.urls = nil
			old.state = v1alpha1.State_STATE_FAILED
			old.gen = nextGen
		} else {
			p.pubs[pubID] = &pubEntry{
				id:       pubID,
				name:     name,
				protocol: proto,
				port:     req.GetPort(),
				target:   req.GetTarget(),
				audience: aud,
				runner:   held,
				state:    v1alpha1.State_STATE_FAILED,
				gen:      nextGen,
			}
		}
		delete(p.peerRefs, pubID)
		p.notifyLocked()
		p.mu.Unlock()
		if prevRunner != nil {
			prevRunner.stop()
		}
		return nil, status.Error(codes.Unavailable, "ensure pangolin resource failed")
	}
	resID := strings.TrimSpace(res.ResourceID)
	if resID == "" {
		_ = authLn.Close()
		return nil, status.Error(codes.Internal, "pangolin returned empty resource id")
	}

	var urls []string
	if res.URL != "" {
		urls = []string{res.URL}
	}
	runner := p.startRunner(pubID, localPort, proto, req.GetTarget(), authLn)

	var prevRunner *pubRunner
	p.mu.Lock()
	if old, exists := p.pubs[pubID]; exists {
		prevRunner = old.runner
	}
	delete(p.peerRefs, pubID)
	p.pubs[pubID] = &pubEntry{
		id:         pubID,
		name:       name,
		protocol:   proto,
		port:       req.GetPort(),
		target:     req.GetTarget(),
		audience:   aud,
		localPort:  localPort,
		runner:     runner,
		resourceID: resID,
		urls:       urls,
		state:      v1alpha1.State_STATE_READY,
		gen:        nextGen,
	}
	p.notifyLocked()
	p.mu.Unlock()
	if prevRunner != nil {
		prevRunner.stop()
	}
	return &v1alpha1.PublishResponse{}, nil
}

// Unpublish immediately blocks the local loopback listener (closing all open
// WebSocket/HTTP/TCP connections while keeping the port bound), forgets all
// peer refs, and deletes the remote Pangolin resource. If remote deletion
// fails, the publication stays STATE_FAILED with its port held in reject-only
// mode so no visitor gets through and no other program can bind the port until
// Unpublish succeeds.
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
	resID := old.resourceID
	runner := old.runner
	old.localPort = 0
	old.gen++
	delete(p.peerRefs, pubID)
	p.mu.Unlock()

	if runner != nil {
		runner.block()
	}

	if err := p.api.DeleteResource(ctx, pubID, resID); err != nil {
		p.mu.Lock()
		if cur, exists := p.pubs[pubID]; exists {
			cur.state = v1alpha1.State_STATE_FAILED
			cur.urls = nil
		}
		p.notifyLocked()
		p.mu.Unlock()
		return nil, status.Error(codes.Unavailable, "delete pangolin resource failed")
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

// LocalPortOf returns the dedicated loopback port assigned to pubID when ready.
func (p *Provider) LocalPortOf(pubID string) (uint16, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pub, ok := p.pubs[pubID]
	if !ok || pub.state != v1alpha1.State_STATE_READY || pub.localPort == 0 {
		return 0, false
	}
	return pub.localPort, true
}

// CheckLocalConn enforces Danger 4 before reading any bytes from a connection
// accepted on a publication's loopback listener.
func (p *Provider) CheckLocalConn(conn net.Conn) error {
	return p.peerAuth.Check(conn)
}

// RegisterForwardedRequest extracts Pangolin's Newt headers from an HTTP request
// arriving on pubID's dedicated loopback port (after LocalPeerAuth passed),
// mints an opaque peer ref bound strictly to that port & audience, strips all
// untrusted headers, attaches acasa's gateway token + peer ref, and ONLY THEN
// records the peer ref in FIFO-bounded storage.
func (p *Provider) RegisterForwardedRequest(pubID string, localPort uint16, clientAddr netip.Addr, headers http.Header) (string, error) {
	if headers == nil {
		return "", errors.New("headers required")
	}
	if localPort == 0 {
		remoteaccess.StripForwardHeaders(headers)
		return "", errors.New("invalid publication port")
	}
	if len(headers.Values("Remote-User-Id")) > 1 {
		remoteaccess.StripForwardHeaders(headers)
		return "", errors.New("duplicate Remote-User-Id header")
	}

	userID := strings.TrimSpace(headers.Get("Remote-User-Id"))
	username := strings.TrimSpace(headers.Get("Remote-User"))
	displayName := strings.TrimSpace(headers.Get("Remote-Name"))
	email := strings.TrimSpace(headers.Get("Remote-Email"))
	if clientAddr.IsValid() {
		clientAddr = clientAddr.Unmap()
	}

	p.mu.Lock()
	pub, ok := p.pubs[pubID]
	if !ok || p.state != v1alpha1.State_STATE_READY || pub.localPort != localPort {
		p.mu.Unlock()
		remoteaccess.StripForwardHeaders(headers)
		return "", errors.New("publication port mismatch")
	}
	if pub.protocol != v1alpha1.Protocol_PROTOCOL_HTTP {
		p.mu.Unlock()
		remoteaccess.StripForwardHeaders(headers)
		return "", errors.New("TCP publications do not carry HTTP identity")
	}
	if pub.audience == v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK && !validPeerAddr(clientAddr) {
		p.mu.Unlock()
		remoteaccess.StripForwardHeaders(headers)
		return "", errors.New("invalid client address for private publication")
	}
	expectedGen := pub.gen
	rec := peerRecord{
		pubGen:      expectedGen,
		resourceID:  pub.resourceID,
		localPort:   pub.localPort,
		audience:    pub.audience,
		userID:      userID,
		username:    username,
		displayName: displayName,
		email:       email,
		clientAddr:  clientAddr,
	}
	p.mu.Unlock()

	refBytes := make([]byte, 16)
	if _, err := rand.Read(refBytes); err != nil {
		remoteaccess.StripForwardHeaders(headers)
		return "", err
	}
	peerRef := hex.EncodeToString(refBytes)

	// Attach gateway token & strip all untrusted headers BEFORE storing peerRef.
	if err := p.gatewayToken.ForwardHeaders(headers, peerRef); err != nil {
		remoteaccess.StripForwardHeaders(headers)
		return "", err
	}

	p.mu.Lock()
	cur, ok := p.pubs[pubID]
	if !ok || p.state != v1alpha1.State_STATE_READY || cur.localPort != localPort || cur.gen != expectedGen || cur.protocol != v1alpha1.Protocol_PROTOCOL_HTTP {
		p.mu.Unlock()
		remoteaccess.StripForwardHeaders(headers)
		return "", errors.New("publication changed while registering request")
	}
	store := p.peerRefs[pubID]
	if store == nil {
		store = newPeerStore()
		p.peerRefs[pubID] = store
	}
	store.add(peerRef, rec)
	p.mu.Unlock()

	return peerRef, nil
}

// IdentifyPeer enforces Dangers 2, 3, and 9 LIVE against the Pangolin API:
//   - Public (AUDIENCE_INTERNET) publications NEVER return USER; they return
//     NAME_ONLY (if displayName/email present) or NONE (Danger 2).
//   - Private HTTP publications require a non-empty, non-zero userID and valid
//     clientAddr, call api.VerifyAccess LIVE (no stale cache, Danger 9),
//     re-verify provider/publication state after the network call (TOCTOU),
//     and verify permanent native or sub/oid IdP identity + NFKC non-email/
//     non-display-name/non-username subject checks (Danger 3).
//   - Any API error or denied check yields IDENTITY_KIND_NONE (never falling back).
func (p *Provider) IdentifyPeer(ctx context.Context, req *v1alpha1.IdentifyPeerRequest) (*v1alpha1.IdentifyPeerResponse, error) {
	none := &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}

	pubID := req.GetPublicationId()
	peerRef := req.GetPeerRef()

	p.mu.Lock()
	if p.state != v1alpha1.State_STATE_READY {
		p.mu.Unlock()
		return none, nil
	}
	pub, ok := p.pubs[pubID]
	if !ok || pub.protocol != v1alpha1.Protocol_PROTOCOL_HTTP || pub.localPort == 0 {
		p.mu.Unlock()
		return none, nil
	}
	rec, ok := p.peerRefs[pubID].get(peerRef)
	orgID := p.orgID
	realm := p.realm
	curPort := pub.localPort
	curAud := pub.audience
	curResID := pub.resourceID
	curGen := pub.gen
	p.mu.Unlock()

	if !ok || realm == "" || orgID == "" {
		return none, nil
	}
	// If publication changed generation/port/resource/audience since peerRef was minted, refuse.
	if rec.pubGen != curGen || rec.localPort != curPort || rec.resourceID != curResID || rec.audience != curAud {
		return none, nil
	}
	// Danger 2: Public resource NEVER signs anybody in (shareable link / API key impersonation!).
	if curAud == v1alpha1.Audience_AUDIENCE_INTERNET {
		return nameOnlyOrNone(rec.displayName, rec.email), nil
	}
	// Explicit allow-list: anything other than AUDIENCE_PRIVATE_NETWORK yields NONE.
	if curAud != v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK {
		return none, nil
	}

	// Danger 3: An empty or zero ID is no identity (IDENTITY_KIND_NONE, not NAME_ONLY).
	uidNorm := norm.NFKC.String(strings.TrimSpace(rec.userID))
	if uidNorm == "" || zeroIDRe.MatchString(uidNorm) {
		return none, nil
	}
	// Danger 9: Client address must be valid, unmapped, non-unspecified, non-loopback, non-multicast.
	if !validPeerAddr(rec.clientAddr) {
		return none, nil
	}

	// Danger 2, 3 & 9: LIVE verification with Pangolin API (zero cache!).
	check, err := p.api.VerifyAccess(ctx, orgID, curResID, curPort, rec.userID, rec.clientAddr)
	if err != nil || !check.Allowed || !check.OnlyExpectedPrivate {
		return none, nil //nolint:nilerr // Danger 9: API error or expired token means no identity
	}

	// Re-check provider & publication state after network call (TOCTOU guard).
	p.mu.Lock()
	stillValid := p.state == v1alpha1.State_STATE_READY &&
		p.realm == realm &&
		p.orgID == orgID
	if stillValid {
		curPub, exists := p.pubs[pubID]
		_, refExists := p.peerRefs[pubID].get(peerRef)
		stillValid = exists && refExists &&
			curPub.protocol == v1alpha1.Protocol_PROTOCOL_HTTP &&
			curPub.audience == v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK &&
			curPub.localPort == curPort &&
			curPub.resourceID == curResID &&
			curPub.gen == curGen
	}
	p.mu.Unlock()
	if !stillValid {
		return none, nil
	}

	disp := strings.TrimSpace(check.DisplayName)
	if disp == "" {
		disp = rec.displayName
	}
	email := strings.TrimSpace(check.Email)
	if email == "" {
		email = rec.email
	}

	// Danger 3: Check uid against BOTH header and authoritative API displayName/email,
	// username, and email-like characters (NFKC normalized).
	if strings.Contains(uidNorm, "@") ||
		sameFoldNFKC(uidNorm, disp) ||
		sameFoldNFKC(uidNorm, rec.displayName) ||
		sameFoldNFKC(uidNorm, email) ||
		sameFoldNFKC(uidNorm, rec.email) ||
		sameFoldNFKC(uidNorm, rec.username) {
		return nameOnlyOrNone(disp, email), nil
	}

	// Danger 3: Only Pangolin native accounts (without contradictory IdP claim)
	// OR OIDC IdPs confirmed to match by "sub" or "oid" count as permanent!
	claim := strings.ToLower(strings.TrimSpace(check.IDPSubjectClaim))
	permanent := (check.NativeAccount && claim == "") || (!check.NativeAccount && allowedIDP[claim])
	if !permanent {
		return nameOnlyOrNone(disp, email), nil
	}

	return &v1alpha1.IdentifyPeerResponse{
		Kind:        v1alpha1.IdentityKind_IDENTITY_KIND_USER,
		Subject:     rec.userID,
		DisplayName: disp,
		Email:       email,
		Realm:       realm,
	}, nil
}

// MakeDevice is unsupported by Pangolin (manages_devices=false).
func (p *Provider) MakeDevice(context.Context, *v1alpha1.MakeDeviceRequest) (*v1alpha1.MakeDeviceResponse, error) {
	return nil, status.Error(codes.Unimplemented, "provider does not manage devices")
}

// SetDevices is unsupported by Pangolin (manages_devices=false).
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
		pub.localPort = 0
		pub.urls = nil
		pub.state = v1alpha1.State_STATE_OFF
		pub.gen++
	}
	p.state = newState
	p.errorCode = errCode
	p.serverURL = ""
	p.orgID = ""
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
		pub.localPort = 0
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
	p.serverURL = ""
	p.orgID = ""
	p.realm = ""
	p.peerRefs = make(map[string]*peerStore)
	p.notifyLocked()
}

func (p *Provider) teardownLocked(newState v1alpha1.State, errCode string) []*pubRunner {
	runners := p.collectRunnersLocked()
	for _, pub := range p.pubs {
		pub.runner = nil
		pub.localPort = 0
		pub.urls = nil
		pub.state = v1alpha1.State_STATE_OFF
		pub.gen++
	}
	p.state = newState
	p.errorCode = errCode
	p.serverURL = ""
	p.orgID = ""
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

func validateConnectSettings(s connectSettings, allowInsecure bool) (string, string, error) {
	rawURL := strings.TrimSpace(s.ServerURL)
	orgID := strings.TrimSpace(s.OrgID)
	if rawURL == "" && allowInsecure {
		rawURL = "https://pangolin.example.internal"
	}
	if orgID == "" && allowInsecure {
		orgID = "default-org"
	}
	if rawURL == "" {
		return "", "", errors.New("pangolin requires server_url")
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", "", errors.New("invalid pangolin server_url")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && (!allowInsecure || scheme != "http") {
		return "", "", errors.New("pangolin server_url must use https")
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return "", "", errors.New("invalid pangolin server_url host")
	}
	port := u.Port()
	if port != "" {
		pNum, err := strconv.Atoi(port)
		if err != nil || pNum <= 0 || pNum > 65535 {
			return "", "", errors.New("invalid pangolin server_url port")
		}
		if (scheme == "https" && pNum == 443) || (scheme == "http" && pNum == 80) {
			port = ""
		} else {
			port = strconv.Itoa(pNum)
		}
	}
	if !orgIDRe.MatchString(orgID) {
		return "", "", errors.New("invalid pangolin org_id")
	}
	if !allowInsecure {
		if strings.TrimSpace(s.NewtID) == "" || strings.TrimSpace(s.NewtSecret) == "" || strings.TrimSpace(s.APIToken) == "" {
			return "", "", errors.New("pangolin requires newt_id, newt_secret, and api_token")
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
	return u.String(), orgID, nil
}

func validPeerAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	return !addr.IsUnspecified() && !addr.IsMulticast() && !addr.IsLoopback() && addr.Zone() == ""
}

func sameFoldNFKC(normUID, other string) bool {
	o := norm.NFKC.String(strings.TrimSpace(other))
	if o == "" {
		return false
	}
	return strings.EqualFold(normUID, o)
}

func nameOnlyOrNone(displayName, email string) *v1alpha1.IdentifyPeerResponse {
	if displayName != "" || email != "" {
		return &v1alpha1.IdentifyPeerResponse{
			Kind:        v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY,
			DisplayName: displayName,
			Email:       email,
		}
	}
	return &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}
}

type memoryAPI struct{}

func (*memoryAPI) Connect(context.Context, string, string, string, string, string) (string, error) {
	return "1.22.2", nil
}

func (*memoryAPI) Disconnect(context.Context) error { return nil }

func (*memoryAPI) EnsureResource(_ context.Context, pubID, name string, _ v1alpha1.Protocol, _ v1alpha1.Audience, _ uint16) (ResourceStatus, error) {
	return ResourceStatus{ResourceID: "res-" + pubID, URL: "https://" + name + ".example.org"}, nil
}

func (*memoryAPI) DeleteResource(context.Context, string, string) error { return nil }

func (*memoryAPI) VerifyAccess(context.Context, string, string, uint16, string, netip.Addr) (AccessCheck, error) {
	return AccessCheck{}, errors.New("not configured")
}
