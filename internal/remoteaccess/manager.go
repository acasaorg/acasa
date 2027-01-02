// Package remoteaccess manages acasad's provider-agnostic connection to a
// remote_access.v1alpha1 provider plugin over a Unix socket, enforcing:
//   - Whoever is at the socket is the provider that acasad expects there, by the
//     name in its own list, never by what the plugin says about itself.
//   - Fresh in-memory gateway token rotation coupled atomically to connection
//     generation (connGen) on every connect/reconnect.
//   - Background WatchStatus supervision with bounded reconnect attempts and
//     automatic state/publication reset on plugin restart.
//   - Strict capability checks (never widening reach to unsupported audiences or
//     exceeding BestIdentity).
//   - Audience-transition guardrails: never trusting PRIVATE_NETWORK before
//     Publish succeeds, and tightening immediately on PRIVATE -> INTERNET.
//   - Constant-time gateway token verification, unconditional header stripping,
//     and fail-closed IdentifyPeer conversion into accounts.Peer.
//   - A time limit for each call, and one change at a time per app, so that an
//     app that hangs doesn't hold up another one.
//   - A stop that failed stays visible until it has worked.
package remoteaccess

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/accounts"
	sdk "github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

const (
	defaultIdentifyTimeout = 5 * time.Second
	defaultConnectTimeout  = 5 * time.Second
	defaultCallTimeout     = 30 * time.Second
	defaultReconnectDelay  = 250 * time.Millisecond
	maxReconnectDelay      = 5 * time.Second
	maxPeerFieldLen        = 512
	maxShownName           = 256
)

// Codes that the manager itself puts into a status.
const (
	// CodePublishFailed says that nobody knows which part of a change was made.
	CodePublishFailed = "publish_failed"
	// CodeUnpublishFailed says that the app may still be reachable.
	CodeUnpublishFailed = "unpublish_failed"
	// CodeDisconnectFailed says that the provider may still be connected.
	CodeDisconnectFailed = "disconnect_failed"
	// CodeUnknown replaces what isn't a code.
	CodeUnknown = "unknown"
)

var (
	goodProviderRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,30}[a-z0-9])?$`)
	goodCodeRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)
	reservedNames  = map[string]bool{"password": true, "passkey": true, "oidc": true}
)

// Errors returned by Manager.
var (
	ErrWrongProvider      = errors.New("remoteaccess: another provider answers at the socket")
	ErrDisconnected       = errors.New("remoteaccess: provider plugin is not connected")
	ErrUnsupportedFeature = errors.New("remoteaccess: provider does not support requested audience, protocol, or device management")
	ErrUntrustedRequest   = errors.New("remoteaccess: request did not carry a valid gateway token")
)

// Capabilities summarizes a provider plugin's immutable GetCapabilities reply.
type Capabilities struct {
	Provider         string
	SharesSingleApps bool
	ProvidesHTTPS    bool
	Audiences        []v1alpha1.Audience
	Protocols        []v1alpha1.Protocol
	BestIdentity     v1alpha1.IdentityKind
	SettingsSchema   string
	ManagesDevices   bool
}

// PublicationStatus is the latest reported status of one published app.
// ActionURL is a secret sign-in link and is redacted by Format and LogValue.
type PublicationStatus struct {
	ID        string
	State     v1alpha1.State
	URLs      []string
	ActionURL string
	ErrorCode string
}

// Format hides ActionURL from fmt verbs.
func (p PublicationStatus) Format(f fmt.State, _ rune) {
	action := ""
	if p.ActionURL != "" {
		action = "[secret]"
	}
	_, _ = fmt.Fprintf(f, "{ID:%q State:%s URLs:%q ActionURL:%q ErrorCode:%q}", p.ID, p.State, p.URLs, action, p.ErrorCode)
}

// LogValue hides ActionURL from slog.
func (p PublicationStatus) LogValue() slog.Value {
	action := ""
	if p.ActionURL != "" {
		action = "[secret]"
	}
	return slog.GroupValue(
		slog.String("id", p.ID),
		slog.String("state", p.State.String()),
		slog.String("action_url", action),
		slog.String("error_code", p.ErrorCode),
	)
}

// StatusSnapshot is the latest status reported by a provider plugin.
// ActionURL is a secret sign-in link and is redacted by Format and LogValue.
type StatusSnapshot struct {
	Connected    bool
	Provider     string
	State        v1alpha1.State
	ActionURL    string
	ErrorCode    string
	Realm        string
	Publications []PublicationStatus
}

// Format hides ActionURL from fmt verbs.
func (s StatusSnapshot) Format(f fmt.State, _ rune) {
	action := ""
	if s.ActionURL != "" {
		action = "[secret]"
	}
	_, _ = fmt.Fprintf(f, "{Connected:%t Provider:%q State:%s ActionURL:%q ErrorCode:%q Realm:%q Publications:%v}",
		s.Connected, s.Provider, s.State, action, s.ErrorCode, s.Realm, s.Publications)
}

// LogValue hides ActionURL from slog.
func (s StatusSnapshot) LogValue() slog.Value {
	action := ""
	if s.ActionURL != "" {
		action = "[secret]"
	}
	return slog.GroupValue(
		slog.Bool("connected", s.Connected),
		slog.String("provider", s.Provider),
		slog.String("state", s.State.String()),
		slog.String("action_url", action),
		slog.String("error_code", s.ErrorCode),
		slog.String("realm", s.Realm),
		slog.Int("publications", len(s.Publications)),
	)
}

// PublishSpec describes one publication managed by acasad.
type PublishSpec struct {
	ID            string
	Name          string
	Protocol      v1alpha1.Protocol
	Port          uint32
	Target        string
	Audience      v1alpha1.Audience
	SharedOutside bool
}

// VerifiedCaller is the gateway-verified identity of an incoming request that
// passed constant-time X-Acasa-Gateway-Token verification.
type VerifiedCaller struct {
	Kind        v1alpha1.IdentityKind
	Provider    string
	Realm       string
	Subject     string
	DisplayName string
	Email       string
	MustMatch   string
	Device      string // only to tell the devices of a Subject apart
}

// AccountPeer converts a VerifiedCaller into an accounts.Peer suitable for
// passwordless sign-in ONLY when Kind is USER or DEVICE with strictly valid,
// non-zero, non-email Subject, Realm, and Provider.
func (v VerifiedCaller) AccountPeer() (accounts.Peer, bool) {
	var kind accounts.PeerKind
	switch v.Kind {
	case v1alpha1.IdentityKind_IDENTITY_KIND_USER:
		kind = accounts.User
	case v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE:
		kind = accounts.Device
	default:
		return accounts.Peer{}, false
	}
	if !validProviderName(v.Provider) || !validIDField(v.Realm) || !validSubject(v.Kind, v.Subject, v.DisplayName, v.Email) {
		return accounts.Peer{}, false
	}
	return accounts.Peer{
		Provider:  v.Provider,
		Realm:     v.Realm,
		Subject:   v.Subject,
		Kind:      kind,
		MustMatch: v.MustMatch,
		Name:      v.DisplayName,
		Email:     v.Email,
	}, true
}

// Config configures a remote access plugin Manager.
type Config struct {
	SocketPath string
	// Provider is who has to be at the socket: the ID in the manifest of the
	// plugin that acasad started there. All identities belong to this name.
	Provider        string
	IdentifyTimeout time.Duration
	// ConnectTimeout limits Open and each attempt to reconnect.
	ConnectTimeout time.Duration
	// CallTimeout limits each call that changes something.
	CallTimeout    time.Duration
	ReconnectDelay time.Duration
	// OnStatus runs synchronously on the watcher goroutine when status changes.
	// A call that failed changes Status too, but only its caller hears of it.
	// Callbacks must be fast, non-blocking, and must NOT call Close().
	// After a plugin restart (Connected: false -> true), callers must
	// re-reconcile publications and device lists.
	OnStatus func(StatusSnapshot)
}

type trackedPub struct {
	audience v1alpha1.Audience
	protocol v1alpha1.Protocol
	gen      uint64
}

// Manager supervises one remote_access.v1alpha1 provider plugin over a Unix socket.
type Manager struct {
	socketPath      string
	provider        string
	identifyTimeout time.Duration
	connectTimeout  time.Duration
	callTimeout     time.Duration
	reconnectDelay  time.Duration
	onStatus        func(StatusSnapshot)

	mu           sync.Mutex
	gatewayToken sdk.GatewayToken
	client       *sdk.Client
	connGen      uint64
	nextPubGen   uint64
	caps         Capabilities
	status       StatusSnapshot
	pubs         map[string]*trackedPub
	closed       bool
	busy         map[string]chan struct{} // what is being changed now, see lock
	// Why an app may not be as it should. Kept until a call has worked, also when
	// the plugin forgets the app or starts again.
	unfinished map[string]string
	// off from a Disconnect to the next Connect. Nobody signs in then.
	off     bool
	stillOn bool // the Disconnect failed

	closeOnce  sync.Once
	stopCancel context.CancelFunc
	watchDone  chan struct{}
}

// Format avoids dumping internal fields or tokens via fmt.
func (m *Manager) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, "remoteaccess.Manager{socket:"+m.socketPath+"}")
}

// Open connects to the provider plugin at cfg.SocketPath, reads capabilities,
// installs a fresh in-memory gateway token, and starts the background
// WatchStatus supervisor loop. Call Close to stop cleanly.
func Open(ctx context.Context, cfg Config) (*Manager, error) {
	if strings.TrimSpace(cfg.SocketPath) == "" {
		return nil, errors.New("remoteaccess: socket path is required")
	}
	if !validProviderName(cfg.Provider) {
		return nil, errors.New("remoteaccess: the name of the expected provider is required")
	}
	idTimeout := cfg.IdentifyTimeout
	if idTimeout <= 0 {
		idTimeout = defaultIdentifyTimeout
	}
	connTimeout := cfg.ConnectTimeout
	if connTimeout <= 0 {
		connTimeout = defaultConnectTimeout
	}
	callTimeout := cfg.CallTimeout
	if callTimeout <= 0 {
		callTimeout = defaultCallTimeout
	}
	reconn := cfg.ReconnectDelay
	if reconn <= 0 {
		reconn = defaultReconnectDelay
	}

	watchCtx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		socketPath:      cfg.SocketPath,
		provider:        cfg.Provider,
		identifyTimeout: idTimeout,
		connectTimeout:  connTimeout,
		callTimeout:     callTimeout,
		reconnectDelay:  reconn,
		onStatus:        cfg.OnStatus,
		pubs:            make(map[string]*trackedPub),
		busy:            make(map[string]chan struct{}),
		unfinished:      make(map[string]string),
		stopCancel:      cancel,
		watchDone:       make(chan struct{}),
	}

	if err := m.connectOnce(ctx); err != nil {
		cancel()
		close(m.watchDone)
		return nil, err
	}

	go m.watchLoop(watchCtx)
	return m, nil
}

// Close stops the background watcher, clears the in-memory gateway token, and
// closes the plugin Unix socket connection. Safe to call multiple times.
func (m *Manager) Close() error {
	var closeErr error
	m.closeOnce.Do(func() {
		m.stopCancel()
		<-m.watchDone

		m.mu.Lock()
		m.closed = true
		m.connGen++
		m.gatewayToken.Clear()
		clear(m.pubs)
		c := m.client
		m.client = nil
		m.status = StatusSnapshot{Connected: false, Provider: m.provider}
		m.mu.Unlock()
		if c != nil {
			closeErr = c.Close()
		}
	})
	return closeErr
}

// Capabilities returns the provider's immutable capabilities.
func (m *Manager) Capabilities() Capabilities {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.caps
	out.Audiences = slices.Clone(out.Audiences)
	out.Protocols = slices.Clone(out.Protocols)
	return out
}

// Status returns the latest status that the plugin reported, with what couldn't
// be stopped or changed as failed.
func (m *Manager) Status() StatusSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statusLocked()
}

// now returns the status and the number of the connection that it belongs to. Each
// start of the plugin has another number, and begins without publications.
func (m *Manager) now() (StatusSnapshot, uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statusLocked(), m.connGen
}

func (m *Manager) statusLocked() StatusSnapshot {
	out := cloneSnapshot(m.status)
	if m.stillOn {
		out.State, out.ErrorCode = v1alpha1.State_STATE_FAILED, CodeDisconnectFailed
	}
	listed := make(map[string]bool, len(out.Publications))
	for i := range out.Publications {
		app := &out.Publications[i]
		listed[app.ID] = true
		if code := m.unfinished[app.ID]; code != "" {
			app.State, app.ErrorCode = v1alpha1.State_STATE_FAILED, code
		}
	}
	for _, id := range slices.Sorted(maps.Keys(m.unfinished)) {
		if !listed[id] {
			out.Publications = append(out.Publications, PublicationStatus{
				ID: id, State: v1alpha1.State_STATE_FAILED, ErrorCode: m.unfinished[id],
			})
		}
	}
	return out
}

// What lock keeps apart, besides single apps.
const (
	theConnection = "connection"
	theDevices    = "devices"
)

func theApp(id string) string { return "app " + id }

// lock waits for another change of the same thing, but not for longer than the
// caller does.
func (m *Manager) lock(ctx context.Context, what string) (unlock func(), err error) {
	for {
		m.mu.Lock()
		if err := ctx.Err(); err != nil {
			m.mu.Unlock()
			return nil, err
		}
		other := m.busy[what]
		if other == nil {
			done := make(chan struct{})
			m.busy[what] = done
			m.mu.Unlock()
			return func() {
				m.mu.Lock()
				delete(m.busy, what)
				m.mu.Unlock()
				close(done)
			}, nil
		}
		m.mu.Unlock()
		select {
		case <-other:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Connect asks the provider to sign in with JSON settings.
func (m *Manager) Connect(ctx context.Context, settingsJSON string) error {
	unlock, err := m.lock(ctx, theConnection)
	if err != nil {
		return err
	}
	defer unlock()
	c, _, err := m.activeClient()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, m.callTimeout)
	defer cancel()
	if _, err := c.Connect(ctx, &v1alpha1.ConnectRequest{Settings: settingsJSON}); err != nil {
		return err
	}
	m.mu.Lock()
	m.off, m.stillOn = false, false
	m.mu.Unlock()
	return nil
}

// Disconnect asks the provider to sign out. Nobody signs in through it from now
// on. If it fails, the status stays failed until it has worked.
func (m *Manager) Disconnect(ctx context.Context) (err error) {
	unlock, err := m.lock(ctx, theConnection)
	if err != nil {
		return err
	}
	defer unlock()
	m.mu.Lock()
	m.off = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.stillOn = err != nil
		m.mu.Unlock()
	}()
	c, _, err := m.activeClient()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, m.callTimeout)
	defer cancel()
	_, err = c.Disconnect(ctx, &v1alpha1.DisconnectRequest{})
	return err
}

// Publish publishes or updates an app through the provider. It refuses any
// unspecified or unsupported audience/protocol (never widening reach), never
// inserts PRIVATE_NETWORK before the RPC succeeds (C2), and tightens existing
// publications immediately before calling the plugin. After an error, the app may
// be half published: it stays failed until a Publish or Unpublish has worked.
func (m *Manager) Publish(ctx context.Context, spec PublishSpec) error {
	if strings.TrimSpace(spec.ID) == "" {
		return errors.New("remoteaccess: publication id is required")
	}
	if spec.Audience != v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK && spec.Audience != v1alpha1.Audience_AUDIENCE_INTERNET {
		return ErrUnsupportedFeature
	}
	if spec.Protocol != v1alpha1.Protocol_PROTOCOL_HTTP && spec.Protocol != v1alpha1.Protocol_PROTOCOL_TCP {
		return ErrUnsupportedFeature
	}

	unlock, err := m.lock(ctx, theApp(spec.ID))
	if err != nil {
		return err
	}
	defer unlock()

	c, connGen, caps, err := m.activeClientAndCaps()
	if err != nil {
		return err
	}
	if !slices.Contains(caps.Audiences, spec.Audience) || !slices.Contains(caps.Protocols, spec.Protocol) {
		return ErrUnsupportedFeature
	}

	// C2: For existing publications, tighten audience/protocol and bump gen
	// BEFORE calling the plugin. For unknown publications, NEVER insert
	// PRIVATE_NETWORK pre-RPC (so in-flight/failed Publish can never widen trust!).
	m.mu.Lock()
	if m.closed || m.connGen != connGen {
		m.mu.Unlock()
		return ErrDisconnected
	}
	if cur, ok := m.pubs[spec.ID]; ok {
		m.nextPubGen++
		cur.gen = m.nextPubGen
		if spec.Audience == v1alpha1.Audience_AUDIENCE_INTERNET {
			cur.audience = v1alpha1.Audience_AUDIENCE_INTERNET
		}
		if spec.Protocol == v1alpha1.Protocol_PROTOCOL_TCP {
			cur.protocol = v1alpha1.Protocol_PROTOCOL_TCP
		}
	}
	m.mu.Unlock()

	callCtx, cancel := context.WithTimeout(ctx, m.callTimeout)
	defer cancel()
	_, err = c.Publish(callCtx, &v1alpha1.PublishRequest{
		Id:            spec.ID,
		Name:          spec.Name,
		Protocol:      spec.Protocol,
		Port:          spec.Port,
		Target:        spec.Target,
		Audience:      spec.Audience,
		SharedOutside: spec.SharedOutside,
	})
	if err != nil {
		if !refused(err) {
			m.mu.Lock()
			m.unfinished[spec.ID] = CodePublishFailed
			m.mu.Unlock()
		}
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	// C4: Only commit if still on the exact same plugin connection!
	if m.closed || m.connGen != connGen {
		return ErrDisconnected
	}
	delete(m.unfinished, spec.ID)
	m.nextPubGen++
	m.pubs[spec.ID] = &trackedPub{
		audience: spec.Audience,
		protocol: spec.Protocol,
		gen:      m.nextPubGen,
	}
	return nil
}

// refused reports whether the plugin did nothing at all.
func refused(err error) bool {
	switch status.Code(err) {
	case codes.InvalidArgument, codes.FailedPrecondition, codes.Unimplemented:
		return true
	default:
		return false
	}
}

// Unpublish removes a publication from the provider and local guardrails. If it
// fails, the app may still be reachable: nobody signs in to it any more, and the
// status shows it as failed until an Unpublish has worked.
func (m *Manager) Unpublish(ctx context.Context, pubID string) (err error) {
	if strings.TrimSpace(pubID) == "" {
		return errors.New("remoteaccess: publication id is required")
	}
	unlock, err := m.lock(ctx, theApp(pubID))
	if err != nil {
		return err
	}
	defer unlock()

	// Immediately drop signing trust, before anything can fail.
	m.mu.Lock()
	if cur, ok := m.pubs[pubID]; ok {
		m.nextPubGen++
		cur.gen = m.nextPubGen
		cur.audience = v1alpha1.Audience_AUDIENCE_INTERNET
	}
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if err != nil {
			m.unfinished[pubID] = CodeUnpublishFailed
			return
		}
		delete(m.unfinished, pubID)
		delete(m.pubs, pubID)
	}()

	c, _, err := m.activeClient()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, m.callTimeout)
	defer cancel()
	_, err = c.Unpublish(ctx, &v1alpha1.UnpublishRequest{Id: pubID})
	return err
}

// MakeDevice requests a new device configuration from a device-managing provider.
func (m *Manager) MakeDevice(ctx context.Context, number uint32) (*v1alpha1.MakeDeviceResponse, error) {
	c, _, caps, err := m.activeClientAndCaps()
	if err != nil {
		return nil, err
	}
	if !caps.ManagesDevices {
		return nil, ErrUnsupportedFeature
	}
	ctx, cancel := context.WithTimeout(ctx, m.callTimeout)
	defer cancel()
	return c.MakeDevice(ctx, &v1alpha1.MakeDeviceRequest{Number: number})
}

// SetDevices pushes the full authorized device list to a device-managing provider.
func (m *Manager) SetDevices(ctx context.Context, devices []*v1alpha1.Device) error {
	unlock, err := m.lock(ctx, theDevices)
	if err != nil {
		return err
	}
	defer unlock()
	c, _, caps, err := m.activeClientAndCaps()
	if err != nil {
		return err
	}
	if !caps.ManagesDevices {
		return ErrUnsupportedFeature
	}
	ctx, cancel := context.WithTimeout(ctx, m.callTimeout)
	defer cancel()
	_, err = c.SetDevices(ctx, &v1alpha1.SetDevicesRequest{Devices: devices})
	return err
}

// VerifyRequest validates X-Acasa-Gateway-Token atomically against the active
// plugin connection (C3), UNCONDITIONALLY strips all forwarded/acasa identity
// headers so nothing can leak to an app, enforces local audience/protocol/
// BestIdentity/Realm guardrails (C1, I1, I2), and calls IdentifyPeer fail-closed.
func (m *Manager) VerifyRequest(ctx context.Context, pubID string, headers http.Header) (VerifiedCaller, error) {
	none := VerifiedCaller{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}
	if headers == nil {
		return none, ErrUntrustedRequest
	}

	// C3: Verify token and snapshot (client, connGen, caps, realm, pub) atomically under m.mu!
	m.mu.Lock()
	peerRef, ok := m.gatewayToken.VerifyForwardHeaders(headers)
	c := m.client
	connGen := m.connGen
	provider := m.provider
	bestID := m.caps.BestIdentity
	realm := m.status.Realm
	state := m.status.State
	off := m.off
	pub, hasPub := m.pubs[pubID]
	var pubAud v1alpha1.Audience
	var pubProto v1alpha1.Protocol
	var pubGen uint64
	if hasPub {
		pubAud = pub.audience
		pubProto = pub.protocol
		pubGen = pub.gen
	}
	m.mu.Unlock()

	// Always strip forwarded/acasa headers before forwarding to any app or returning error!
	sdk.StripForwardHeaders(headers)
	if !ok {
		return none, ErrUntrustedRequest
	}
	if off || strings.TrimSpace(peerRef) == "" || c == nil || !hasPub || pubProto != v1alpha1.Protocol_PROTOCOL_HTTP {
		return none, nil
	}
	if bestID == v1alpha1.IdentityKind_IDENTITY_KIND_NONE || bestID == v1alpha1.IdentityKind_IDENTITY_KIND_UNSPECIFIED {
		return none, nil
	}

	idCtx, cancel := context.WithTimeout(ctx, m.identifyTimeout)
	defer cancel()

	res, err := c.IdentifyPeer(idCtx, &v1alpha1.IdentifyPeerRequest{
		PublicationId: pubID,
		PeerRef:       peerRef,
	})
	if err != nil {
		return none, nil //nolint:nilerr // fail closed: IdentifyPeer error yields IDENTITY_KIND_NONE
	}

	// Re-check connection generation, publication state, protocol, and realm after RPC (C1, C3, I2).
	m.mu.Lock()
	sameConn := !m.closed && !m.off && m.connGen == connGen
	curPub, stillExists := m.pubs[pubID]
	curRealm := m.status.Realm
	curState := m.status.State
	m.mu.Unlock()

	if !sameConn || !stillExists || curPub.protocol != v1alpha1.Protocol_PROTOCOL_HTTP {
		return none, nil
	}

	kind := res.GetKind()
	disp, email := toShow(res.GetDisplayName()), toShow(res.GetEmail())

	// Validate the reported kind BEFORE any internet downgrade so NONE/invalid
	// responses are never upgraded into NAME_ONLY (I2).
	switch kind {
	case v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY:
		return nameOnlyOrNone(provider, disp, email), nil
	case v1alpha1.IdentityKind_IDENTITY_KIND_USER, v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE:
		// Enforce BestIdentity capability ceiling (I1).
		if !identityWithinCeiling(kind, bestID) {
			return nameOnlyOrNone(provider, disp, email), nil
		}
		sub, device := res.GetSubject(), res.GetDevice()
		if !validIDField(device) {
			device = ""
		}
		resRealm := res.GetRealm()
		if !validIDField(resRealm) {
			return none, nil
		}
		// Also as the plugin wrote them, because a long one was cut.
		if !validSubject(kind, sub, disp, email) || !validSubject(kind, sub, res.GetDisplayName(), res.GetEmail()) {
			// Email-like or display-name USER IDs downgrade to NAME_ONLY; empty/zero/bad IDs yield NONE.
			if kind == v1alpha1.IdentityKind_IDENTITY_KIND_USER && !isZeroOrEmptySubject(sub) && validIDField(sub) {
				return nameOnlyOrNone(provider, disp, email), nil
			}
			return none, nil
		}

		// C1: Fail closed unless WatchStatus confirmed STATE_READY + non-empty matching Realm
		// BOTH before and after IdentifyPeer!
		stillPrivate := curPub.gen == pubGen &&
			curPub.audience == v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK &&
			pubAud == v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK &&
			state == v1alpha1.State_STATE_READY &&
			curState == v1alpha1.State_STATE_READY &&
			realm != "" && curRealm != "" &&
			resRealm == realm && resRealm == curRealm

		if !stillPrivate {
			if curPub.audience == v1alpha1.Audience_AUDIENCE_INTERNET || pubAud == v1alpha1.Audience_AUDIENCE_INTERNET {
				return nameOnlyOrNone(provider, disp, email), nil
			}
			return none, nil
		}

		return VerifiedCaller{
			Kind:        kind,
			Provider:    provider,
			Realm:       resRealm,
			Subject:     sub,
			DisplayName: disp,
			Email:       email,
			MustMatch:   strings.TrimSpace(res.GetMustMatch()),
			Device:      device,
		}, nil
	default:
		return none, nil
	}
}

func (m *Manager) connectOnce(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, m.connectTimeout)
	defer cancel()
	c, err := sdk.DialUnix(ctx, m.socketPath)
	if err != nil {
		return err
	}

	capsResp, err := c.GetCapabilities(ctx, &v1alpha1.GetCapabilitiesRequest{})
	if err != nil {
		_ = c.Close()
		return fmt.Errorf("remoteaccess: GetCapabilities: %w", err)
	}
	// Before it gets the token.
	if name := capsResp.GetProvider(); name != m.provider {
		_ = c.Close()
		return fmt.Errorf("%w: %.40q instead of %q", ErrWrongProvider, name, m.provider)
	}

	var validAudiences []v1alpha1.Audience
	for _, a := range capsResp.GetAudiences() {
		if a == v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK || a == v1alpha1.Audience_AUDIENCE_INTERNET {
			validAudiences = append(validAudiences, a)
		}
	}
	var validProtocols []v1alpha1.Protocol
	for _, p := range capsResp.GetProtocols() {
		if p == v1alpha1.Protocol_PROTOCOL_HTTP || p == v1alpha1.Protocol_PROTOCOL_TCP {
			validProtocols = append(validProtocols, p)
		}
	}

	// Generate a fresh cryptographic random gateway token on EVERY connection!
	token := rand.Text() + rand.Text()
	if _, err := c.SetGatewayToken(ctx, &v1alpha1.SetGatewayTokenRequest{Token: token}); err != nil {
		_ = c.Close()
		return fmt.Errorf("remoteaccess: SetGatewayToken: %w", err)
	}

	caps := Capabilities{
		Provider:         m.provider,
		SharesSingleApps: capsResp.GetSharesSingleApps(),
		ProvidesHTTPS:    capsResp.GetProvidesHttps(),
		Audiences:        validAudiences,
		Protocols:        validProtocols,
		BestIdentity:     capsResp.GetBestIdentity(),
		SettingsSchema:   capsResp.GetSettingsSchema(),
		ManagesDevices:   capsResp.GetManagesDevices(),
	}

	// C3 & C4: Atomically rotate the gateway token, swap client, clear stale publications & status, and bump connGen under m.mu!
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = c.Close()
		return ErrDisconnected
	}
	if err := m.gatewayToken.Set(token); err != nil {
		m.mu.Unlock()
		_ = c.Close()
		return err
	}
	old := m.client
	m.client = c
	m.connGen++
	m.caps = caps
	clear(m.pubs)
	m.status = StatusSnapshot{
		Connected: true,
		Provider:  caps.Provider,
		State:     v1alpha1.State_STATE_UNSPECIFIED,
	}
	snap := m.statusLocked()
	m.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	if m.onStatus != nil {
		m.onStatus(snap)
	}
	return nil
}

func (m *Manager) watchLoop(ctx context.Context) {
	defer close(m.watchDone)

	delay := m.reconnectDelay
	for {
		if ctx.Err() != nil {
			return
		}
		c, connGen, err := m.activeClient()
		if err == nil {
			err = m.streamStatus(ctx, c, connGen)
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			m.markDisconnected()
		}

		// Wait with bounded backoff before reconnecting and rotating the gateway token.
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if m.connectOnce(ctx) == nil {
			delay = m.reconnectDelay
		} else {
			delay = min(delay*2, maxReconnectDelay)
		}
	}
}

func (m *Manager) streamStatus(ctx context.Context, c *sdk.Client, connGen uint64) error {
	stream, err := c.WatchStatus(ctx, &v1alpha1.WatchStatusRequest{})
	if err != nil {
		return err
	}
	for {
		msg, err := stream.Recv()
		if err != nil {
			return err
		}
		pubs := make([]PublicationStatus, 0, len(msg.GetPublications()))
		for _, p := range msg.GetPublications() {
			pubs = append(pubs, PublicationStatus{
				ID:        p.GetId(),
				State:     p.GetState(),
				URLs:      slices.DeleteFunc(slices.Clone(p.GetUrls()), func(u string) bool { return !linkWith(u, "https", "http", "tcp") }),
				ActionURL: signInLink(p.GetActionUrl()),
				ErrorCode: goodCode(p.GetErrorCode()),
			})
		}
		realm := msg.GetRealm()
		if !validIDField(realm) {
			realm = ""
		}
		m.mu.Lock()
		if m.closed || m.connGen != connGen {
			m.mu.Unlock()
			return nil
		}
		m.status = StatusSnapshot{
			Connected:    true,
			Provider:     m.provider,
			State:        msg.GetState(),
			ActionURL:    signInLink(msg.GetActionUrl()),
			ErrorCode:    goodCode(msg.GetErrorCode()),
			Realm:        realm,
			Publications: pubs,
		}
		snap := m.statusLocked()
		m.mu.Unlock()
		if m.onStatus != nil {
			m.onStatus(snap)
		}
	}
}

func (m *Manager) markDisconnected() {
	m.mu.Lock()
	m.connGen++
	m.gatewayToken.Clear()
	clear(m.pubs)
	old := m.client
	m.client = nil
	m.status = StatusSnapshot{
		Connected: false,
		Provider:  m.provider,
		State:     v1alpha1.State_STATE_UNSPECIFIED,
	}
	snap := m.statusLocked()
	m.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	if m.onStatus != nil {
		m.onStatus(snap)
	}
}

func (m *Manager) activeClient() (*sdk.Client, uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.client == nil {
		return nil, 0, ErrDisconnected
	}
	return m.client, m.connGen, nil
}

func (m *Manager) activeClientAndCaps() (*sdk.Client, uint64, Capabilities, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.client == nil {
		return nil, 0, Capabilities{}, ErrDisconnected
	}
	return m.client, m.connGen, m.caps, nil
}

func cloneSnapshot(s StatusSnapshot) StatusSnapshot {
	out := s
	out.Publications = make([]PublicationStatus, len(s.Publications))
	for i, p := range s.Publications {
		p.URLs = slices.Clone(p.URLs)
		out.Publications[i] = p
	}
	return out
}

// linkWith reports whether a link from the plugin has one of these schemes. The
// interface shows it as a link, so it must not be a script.
func linkWith(link string, schemes ...string) bool {
	u, err := url.Parse(link)
	return err == nil && slices.Contains(schemes, u.Scheme) && u.Host != "" && u.User == nil
}

// signInLink returns the link, or nothing if it isn't safe to open.
func signInLink(link string) string {
	if !linkWith(link, "https") {
		return ""
	}
	return link
}

func goodCode(code string) string {
	if code == "" || goodCodeRe.MatchString(code) {
		return code
	}
	return CodeUnknown
}

// toShow makes a name from outside safe to show.
func toShow(text string) string {
	if len(text) > 16*maxShownName { // enough for any name, before looking at each letter
		text = text[:16*maxShownName]
	}
	kept := []rune(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(text, "")))
	return strings.TrimSpace(string(kept[:min(len(kept), maxShownName)]))
}

func validProviderName(name string) bool {
	return goodProviderRe.MatchString(name) && !reservedNames[name]
}

func validIDField(s string) bool {
	if s == "" || len(s) > maxPeerFieldLen || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsSpace(r) || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func isZeroOrEmptySubject(sub string) bool {
	s := norm.NFKC.String(strings.TrimSpace(sub))
	if s == "" {
		return true
	}
	// Trim optional braces/prefix and dashes; if every remaining rune is '0', reject.
	stripped := strings.TrimPrefix(strings.TrimPrefix(s, "0x"), "0X")
	stripped = strings.Trim(stripped, "{}")
	stripped = strings.ReplaceAll(stripped, "-", "")
	if stripped == "" {
		return true
	}
	for _, r := range stripped {
		if r != '0' {
			return false
		}
	}
	return true
}

func validSubject(kind v1alpha1.IdentityKind, sub, displayName, email string) bool {
	if !validIDField(sub) || isZeroOrEmptySubject(sub) {
		return false
	}
	if kind == v1alpha1.IdentityKind_IDENTITY_KIND_USER {
		normSub := norm.NFKC.String(sub)
		if strings.Contains(normSub, "@") {
			return false
		}
		if dn := norm.NFKC.String(strings.TrimSpace(displayName)); dn != "" && strings.EqualFold(normSub, dn) {
			return false
		}
		if em := norm.NFKC.String(strings.TrimSpace(email)); em != "" && strings.EqualFold(normSub, em) {
			return false
		}
	}
	return true
}

func identityWithinCeiling(got, best v1alpha1.IdentityKind) bool {
	switch best {
	case v1alpha1.IdentityKind_IDENTITY_KIND_USER:
		return got == v1alpha1.IdentityKind_IDENTITY_KIND_USER || got == v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE
	case v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE:
		return got == v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE
	default:
		return false
	}
}

func nameOnlyOrNone(provider, disp, email string) VerifiedCaller {
	if disp != "" || email != "" {
		return VerifiedCaller{
			Kind:        v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY,
			Provider:    provider,
			DisplayName: disp,
			Email:       email,
		}
	}
	return VerifiedCaller{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}
}
