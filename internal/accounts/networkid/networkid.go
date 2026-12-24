// Package networkid implements acasa's network-identity authentication policy
// ("Continue as Maria"), linking rules, pending approval queue, refusal
// blocklist, provider-pinned sessions, and untrusted header stripping.
// See docs/architecture/network-identity.md and docs/design/2026-12-24-network-identity.md.
package networkid

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/acasaorg/acasa/internal/password"
)

const (
	// HeaderProviderToken carries the per-provider shared secret between a
	// remote access provider proxy and acasad. Always stripped on untrusted
	// requests and before forwarding downstream.
	HeaderProviderToken = "X-Acasa-Provider-Token" //nolint:gosec // header name, not a credential

	// HeaderProviderPeer carries the opaque peer reference passed by a remote
	// access provider proxy for IdentifyPeer lookup.
	HeaderProviderPeer = "X-Acasa-Provider-Peer"

	// MaxPendingRequests caps the global queue of awaiting access requests.
	MaxPendingRequests = 20

	// MaxSessionsPerAccount bounds concurrent network-identity sessions per
	// account to prevent unbounded memory growth.
	MaxSessionsPerAccount = 64

	// ReverifyInterval is the maximum interval before a provider-bound session
	// must be re-verified with the remote access provider.
	ReverifyInterval = time.Minute

	// DefaultReverifyTimeout bounds a detached IdentifyPeer re-verification RPC.
	DefaultReverifyTimeout = 5 * time.Second

	// DefaultSessionIdleTimeout matches acasa's 30-day session inactivity limit.
	DefaultSessionIdleTimeout = 30 * 24 * time.Hour

	// DefaultSessionMaxLifetime matches acasa's 1-year absolute session limit.
	DefaultSessionMaxLifetime = 365 * 24 * time.Hour

	maxNameLength      = 64
	maxProviderIDLen   = 64
	maxPermanentIDLen  = 256
	maxPeerAddressLen  = 256
	maxPeerRefLen      = 1024
	maxProviderSecret  = 512
	minProviderSecret  = 16
	maxNameSuffixTries = 10000
	maxCreateRetries   = 8
)

var (
	// ErrInvalidProvider is returned for malformed provider IDs, duplicate secrets, or invalid policies.
	ErrInvalidProvider = errors.New("invalid remote access provider configuration")
	// ErrProviderNotFound is returned when a provider is not registered.
	ErrProviderNotFound = errors.New("remote access provider not registered")
	// ErrProviderDisabled is returned when network sign-in is disabled for a provider.
	ErrProviderDisabled = errors.New("network sign-in is disabled for this provider")
	// ErrProviderUnavailable is returned when IdentifyPeer fails or times out.
	ErrProviderUnavailable = errors.New("remote access provider could not verify caller")
	// ErrInvalidPeer is returned when a peer identity is missing a permanent ID,
	// came through a subnet router, has a malformed peerRef, or has KindUnspecified/KindNone.
	ErrInvalidPeer = errors.New("caller identity cannot be used for sign-in")
	// ErrNameOnlyIdentity is returned when a provider only supplies a mutable name/email.
	ErrNameOnlyIdentity = errors.New("provider returned only a mutable name or email; password sign-in required")
	// ErrBlocked is returned when an admin previously refused or removed this peer.
	ErrBlocked = errors.New("this network identity was refused or removed by an admin")
	// ErrRefused is returned when the provider's new-user policy is PolicyRefuse.
	ErrRefused = errors.New("new network users are refused by policy")
	// ErrPendingApproval is returned when PolicyAsk queued or found a pending request.
	ErrPendingApproval = errors.New("access request is waiting for admin approval")
	// ErrPendingQueueFull is returned when 20 requests are already waiting.
	ErrPendingQueueFull = errors.New("pending network access request queue is full")
	// ErrPendingNotFound is returned when a pending request does not exist.
	ErrPendingNotFound = errors.New("pending access request not found")
	// ErrIdentityAlreadyLinked is returned when (provider, permanent_id) is already linked.
	ErrIdentityAlreadyLinked = errors.New("network identity is already linked to an account")
	// ErrIdentityNotFound is returned when a linked identity does not exist.
	ErrIdentityNotFound = errors.New("linked network identity not found")
	// ErrPasswordProofRequired is returned when linking to an account with a password or passkey without owner credential confirmation.
	ErrPasswordProofRequired = errors.New("account credential confirmation is required to link this identity")
	// ErrAdminSelfLinkOnly is returned when another actor tries to link an identity to an admin account.
	ErrAdminSelfLinkOnly = errors.New("an admin account may only be linked by that admin")
	// ErrForbidden is returned when the actor lacks permission for the operation.
	ErrForbidden = errors.New("operation not permitted for this actor")
	// ErrLastAuthMethod is returned when unlinking would leave an account with no active way to sign in.
	ErrLastAuthMethod = errors.New("cannot remove the last sign-in method from an account")
	// ErrLocalAuthNotAllowed is returned when a passwordless network member tries to add a password/passkey without admin permission.
	ErrLocalAuthNotAllowed = errors.New("an admin must allow adding a password or passkey to this account")
	// ErrSessionInvalid is returned when a network session is unknown, expired, or revoked.
	ErrSessionInvalid = errors.New("network identity session is invalid or expired")
	// ErrSessionProviderMismatch is returned when a network session is used outside its originating provider, kind, or peer.
	ErrSessionProviderMismatch = errors.New("network identity session does not match this provider or caller")
	// ErrAccountNotFound is returned when a referenced account does not exist.
	ErrAccountNotFound = errors.New("account not found")
	// ErrRealmRequired is returned when a peer identity has an empty or invalid realm.
	ErrRealmRequired = errors.New("provider identity realm is required")
	// ErrRealmChanged is returned when a provider's realm changed and awaits admin confirmation.
	ErrRealmChanged = errors.New("provider network realm changed; admin confirmation required")
	// ErrMustMatchChanged is returned when a linked permanent ID arrived with a different must_match value.
	ErrMustMatchChanged = errors.New("identity must_match value changed; admin confirmation required")
	// ErrNameTaken may be returned by AccountDirectory.CreateNetworkMember when a
	// concurrent writer claimed the chosen name first, triggering a retry.
	ErrNameTaken = errors.New("account name is already taken")

	providerIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	zeroIDRe     = regexp.MustCompile(`^(?:[+-]?0+|0[xX]0+|\{?0{8}-0{4}-0{4}-0{4}-0{12}\}?|urn:uuid:0{8}-0{4}-0{4}-0{4}-0{12}|A{43}=?)$`)

	// Forwarding headers that disqualify a request from carrying a direct
	// provider identity (subnet router / intermediate reverse proxy).
	forwardingHeaders = []string{
		"Forwarded",
		"X-Forwarded-For",
		"X-Original-Forwarded-For",
		"X-Forwarded-Host",
		"X-Forwarded-Proto",
		"X-Forwarded-Port",
		"X-Forwarded-Server",
		"X-Real-IP",
		"X-Client-IP",
		"CF-Connecting-IP",
		"True-Client-IP",
		"Via",
	}
)

// NewUserPolicy controls what happens when a verified KindUser peer has no linked account.
type NewUserPolicy string

const (
	// PolicyRefuse (default) refuses unknown peers until an admin links them manually.
	PolicyRefuse NewUserPolicy = "refuse"
	// PolicyAsk queues an approval request (up to MaxPendingRequests) for an admin.
	PolicyAsk NewUserPolicy = "ask"
	// PolicyAllow automatically creates a member account (with zero app/folder access)
	// unless the peer was previously refused or removed.
	PolicyAllow NewUserPolicy = "allow"
)

// IdentityKind matches sdk/proto/remote_access/v1alpha1.IdentityKind exactly:
// UNSPECIFIED=0, NONE=1, USER=2, DEVICE=3, NAME_ONLY=4.
type IdentityKind int

const (
	// KindUnspecified means the provider did not set an identity kind.
	KindUnspecified IdentityKind = 0
	// KindNone means no trustworthy identity exists (e.g. Funnel, tagged node, relayed).
	KindNone IdentityKind = 1
	// KindUser is a permanent provider user ID (e.g. Tailscale WhoIs user ID).
	KindUser IdentityKind = 2
	// KindDevice is a permanent device ID without a known user (e.g. NetBird/WireGuard).
	// Never auto-creates an account; must be linked once by an admin.
	KindDevice IdentityKind = 3
	// KindNameOnly is a mutable email or display name only; never links or signs in.
	KindNameOnly IdentityKind = 4
)

// PeerIdentity is the result returned by a remote access provider's IdentifyPeer RPC.
type PeerIdentity struct {
	ProviderID      string
	Kind            IdentityKind
	PermanentID     string // Immutable provider user or device ID. Never email.
	Realm           string // Network realm where PermanentID is valid. Empty counts as no identity.
	MustMatch       string // Optional value (e.g. Headscale login) that must remain unchanged across sign-ins.
	DisplayName     string // Suggested display name (never used for matching).
	Address         string // Provider network address / login shown to admins for verification.
	ViaSubnetRouter bool   // True if traffic was forwarded by a subnet router.
}

// ProviderConfig holds per-provider network sign-in settings.
// SharedSecret is never serialized to JSON and is redacted in fmt/slog output.
type ProviderConfig struct {
	ProviderID    string        `json:"provider_id"`
	Enabled       bool          `json:"enabled"`         // Off by default until an admin enables it.
	NewUserPolicy NewUserPolicy `json:"new_user_policy"` // Defaults to PolicyRefuse.
	SharedSecret  string        `json:"-"`               // Never serialized; internal state stores only SHA-256 hash.
}

// String redacts SharedSecret.
func (c ProviderConfig) String() string {
	return fmt.Sprintf("ProviderConfig{ProviderID:%q, Enabled:%v, NewUserPolicy:%q, SharedSecret:<redacted>}",
		c.ProviderID, c.Enabled, c.NewUserPolicy)
}

// GoString redacts SharedSecret.
func (c ProviderConfig) GoString() string { return c.String() }

// LogValue redacts SharedSecret for slog.
func (c ProviderConfig) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("provider_id", c.ProviderID),
		slog.Bool("enabled", c.Enabled),
		slog.String("new_user_policy", string(c.NewUserPolicy)),
	)
}

// Account describes the minimal acasa account state needed by networkid.
type Account struct {
	ID             string
	Name           string
	Role           string // "admin" or "member"
	HasPassword    bool
	HasPasskey     bool
	AllowLocalAuth bool // Whether a passwordless network member is permitted by an admin to add a password/passkey.
}

// AccountDirectory abstracts acasa's account store so networkid stays decoupled
// from SQLite and can be wired directly to internal/accounts.
type AccountDirectory interface {
	GetAccount(ctx context.Context, accountID string) (Account, error)
	NameExists(ctx context.Context, nameKey string) (bool, error)
	CreateNetworkMember(ctx context.Context, name string) (Account, error)
	SetAllowLocalAuth(ctx context.Context, accountID string, allowed bool) error
}

// PeerVerifier abstracts the remote access provider plugin's IdentifyPeer RPC.
type PeerVerifier interface {
	IdentifyPeer(ctx context.Context, providerID, peerRef string) (PeerIdentity, error)
}

// LinkedIdentity is a durable link between (ProviderID, PermanentID) and an acasa AccountID.
type LinkedIdentity struct {
	ProviderID  string
	PermanentID string
	Realm       string
	MustMatch   string
	Kind        IdentityKind
	AccountID   string
	DisplayName string
	Address     string
	LinkedAt    time.Time
	LinkedBy    string // Actor account ID (or "auto" for PolicyAllow).
}

// PendingRequest is a queued access request under PolicyAsk.
type PendingRequest struct {
	ID          string
	ProviderID  string
	PermanentID string
	Realm       string
	MustMatch   string
	Kind        IdentityKind
	DisplayName string
	Address     string
	RequestedAt time.Time
	UpdatedAt   time.Time
}

// BlockedPeer records a peer previously refused or removed by an admin.
type BlockedPeer struct {
	ProviderID  string
	PermanentID string
	Realm       string
	DisplayName string
	Address     string
	BlockedAt   time.Time
	BlockedBy   string
	Reason      string
}

// Session is a provider-bound session created via network identity.
type Session struct {
	ID             string       `json:"id"`
	AccountID      string       `json:"account_id"`
	ProviderID     string       `json:"provider_id"`
	PermanentID    string       `json:"permanent_id"`
	Realm          string       `json:"realm"`
	MustMatch      string       `json:"must_match,omitempty"`
	Kind           IdentityKind `json:"kind"`
	CreatedAt      time.Time    `json:"created_at"`
	LastUsedAt     time.Time    `json:"last_used_at"`
	LastVerifiedAt time.Time    `json:"last_verified_at"`
	ExpiresAt      time.Time    `json:"expires_at"`
}

// IsStepUpEligible always returns false: network-identity sessions never count
// as admin password/passkey step-up proof (docs/architecture/network-identity.md).
func (Session) IsStepUpEligible() bool { return false }

// SessionToken pairs a created Session with its raw bearer/cookie secret.
// Token is excluded from JSON and redacted in String/GoString/LogValue.
type SessionToken struct {
	Session Session `json:"session"`
	Token   string  `json:"-"`
}

// String redacts Token.
func (s SessionToken) String() string {
	return fmt.Sprintf("SessionToken{SessionID:%q, AccountID:%q, ProviderID:%q, Token:<redacted>}",
		s.Session.ID, s.Session.AccountID, s.Session.ProviderID)
}

// GoString redacts Token.
func (s SessionToken) GoString() string { return s.String() }

// LogValue redacts Token for slog.
func (s SessionToken) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("session_id", s.Session.ID),
		slog.String("account_id", s.Session.AccountID),
		slog.String("provider_id", s.Session.ProviderID),
	)
}

// SignInOutcome describes the result of evaluating a verified peer at sign-in.
// String/GoString/LogValue redact SessionToken.Token.
type SignInOutcome struct {
	Status       string       `json:"status"` // "signed_in", "auto_created"
	SessionToken SessionToken `json:"session_token"`
	Account      Account      `json:"account"`
}

// String redacts SessionToken.Token.
func (o SignInOutcome) String() string {
	return fmt.Sprintf("SignInOutcome{Status:%q, AccountID:%q, SessionID:%q}",
		o.Status, o.Account.ID, o.SessionToken.Session.ID)
}

// GoString redacts SessionToken.Token.
func (o SignInOutcome) GoString() string { return o.String() }

// LogValue redacts SessionToken.Token for slog (including JSONHandler).
func (o SignInOutcome) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("status", o.Status),
		slog.String("account_id", o.Account.ID),
		slog.Any("session", o.SessionToken),
	)
}

// LinkInput captures the actor and proof details for linking an identity to an account.
type LinkInput struct {
	ActorAccountID     string
	TargetAccountID    string
	CredentialVerified bool // True ONLY after caller verified TargetAccountID's current password or passkey.
	Peer               PeerIdentity
}

type peerKey struct {
	providerID  string
	permanentID string
}

type providerState struct {
	providerID          string
	enabled             bool
	newUserPolicy       NewUserPolicy
	secretHash          [32]byte
	trustedRealm        string
	currentRealm        string
	realmPendingConfirm bool
}

type storedSession struct {
	session   Session
	tokenHash [32]byte
	peerRef   string // Latest opaque provider peer ref used for 1-minute re-verification.
}

type reverifyCall struct {
	done chan struct{}
	sess Session
	err  error
}

// Manager enforces all network-identity policies, linking rules, blocklists,
// pending requests, and provider-bound sessions.
type Manager struct {
	mu              sync.RWMutex
	accounts        AccountDirectory
	verifier        PeerVerifier
	now             func() time.Time
	reverifyTimeout time.Duration

	onSessionsRevoked func(sessionIDs []string)

	providers        map[string]providerState
	links            map[peerKey]LinkedIdentity
	byAccount        map[string][]peerKey
	pending          map[peerKey]PendingRequest
	blocked          map[peerKey]BlockedPeer
	sessions         map[string]*storedSession // keyed by session ID
	byHash           map[[32]byte]string       // tokenHash -> session ID
	creating         map[peerKey]chan struct{} // per-peer singleflight for account creation
	reverifyInFlight map[string]*reverifyCall  // per-session singleflight for 1-minute re-verification
}

// ManagerOption configures optional hooks on Manager.
type ManagerOption func(*Manager)

// WithClock overrides the clock (for deterministic tests).
func WithClock(now func() time.Time) ManagerOption {
	return func(m *Manager) {
		if now != nil {
			m.now = now
		}
	}
}

// WithReverifyTimeout overrides the detached timeout for IdentifyPeer re-verification RPCs.
func WithReverifyTimeout(d time.Duration) ManagerOption {
	return func(m *Manager) {
		if d > 0 {
			m.reverifyTimeout = d
		}
	}
}

// WithSessionsRevoked registers a callback fired whenever one or more
// network-identity sessions are invalidated so live connections close at once.
func WithSessionsRevoked(fn func(sessionIDs []string)) ManagerOption {
	return func(m *Manager) {
		m.onSessionsRevoked = fn
	}
}

// NewManager creates a Manager backed by accounts and verifier.
func NewManager(accounts AccountDirectory, verifier PeerVerifier, opts ...ManagerOption) (*Manager, error) {
	if accounts == nil {
		return nil, errors.New("account directory is required")
	}
	if verifier == nil {
		return nil, errors.New("peer verifier is required")
	}
	m := &Manager{
		accounts:         accounts,
		verifier:         verifier,
		now:              time.Now,
		reverifyTimeout:  DefaultReverifyTimeout,
		providers:        make(map[string]providerState),
		links:            make(map[peerKey]LinkedIdentity),
		byAccount:        make(map[string][]peerKey),
		pending:          make(map[peerKey]PendingRequest),
		blocked:          make(map[peerKey]BlockedPeer),
		sessions:         make(map[string]*storedSession),
		byHash:           make(map[[32]byte]string),
		creating:         make(map[peerKey]chan struct{}),
		reverifyInFlight: make(map[string]*reverifyCall),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	return m, nil
}

// RegisterProvider registers a remote access provider. Network sign-in starts
// disabled (Enabled: false) with PolicyRefuse until an admin enables it via
// SetProviderPolicy. Internally only SHA-256(sharedSecret) is stored, and
// duplicate secrets across distinct providers are rejected.
func (m *Manager) RegisterProvider(providerID, sharedSecret string) error {
	if err := validateProviderID(providerID); err != nil {
		return err
	}
	if len(sharedSecret) < minProviderSecret || len(sharedSecret) > maxProviderSecret {
		return fmt.Errorf("%w: shared secret must be %d..%d bytes", ErrInvalidProvider, minProviderSecret, maxProviderSecret)
	}
	secretHash := sha256.Sum256([]byte(sharedSecret))

	m.mu.Lock()
	defer m.mu.Unlock()
	for otherID, other := range m.providers {
		if otherID != providerID && subtle.ConstantTimeCompare(other.secretHash[:], secretHash[:]) == 1 {
			return fmt.Errorf("%w: shared secret already assigned to another provider", ErrInvalidProvider)
		}
	}
	if existing, ok := m.providers[providerID]; ok {
		existing.secretHash = secretHash
		m.providers[providerID] = existing
		return nil
	}
	m.providers[providerID] = providerState{
		providerID:    providerID,
		enabled:       false,
		newUserPolicy: PolicyRefuse,
		secretHash:    secretHash,
	}
	return nil
}

// SetProviderPolicy updates a provider's enabled toggle and new-user policy.
// Verifies that actorAccountID is an admin in AccountDirectory. Disabling a
// provider immediately revokes all active network sessions for it.
func (m *Manager) SetProviderPolicy(ctx context.Context, actorAccountID, providerID string, enabled bool, policy NewUserPolicy) error {
	if err := m.requireAdmin(ctx, actorAccountID); err != nil {
		return err
	}
	if policy == "" {
		policy = PolicyRefuse
	}
	switch policy {
	case PolicyRefuse, PolicyAsk, PolicyAllow:
	default:
		return fmt.Errorf("%w: unknown new-user policy", ErrInvalidProvider)
	}

	m.mu.Lock()
	cfg, ok := m.providers[providerID]
	if !ok {
		m.mu.Unlock()
		return ErrProviderNotFound
	}
	wasEnabled := cfg.enabled
	cfg.enabled = enabled
	cfg.newUserPolicy = policy
	m.providers[providerID] = cfg

	var revoked []string
	if wasEnabled && !enabled {
		revoked = m.revokeByProviderLocked(providerID)
	}
	cb := m.onSessionsRevoked
	m.mu.Unlock()

	if len(revoked) > 0 && cb != nil {
		cb(revoked)
	}
	return nil
}

// ProviderPolicy returns a redacted snapshot of a provider's settings.
func (m *Manager) ProviderPolicy(providerID string) (ProviderConfig, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cfg, ok := m.providers[providerID]
	if !ok {
		return ProviderConfig{}, ErrProviderNotFound
	}
	return ProviderConfig{
		ProviderID:    cfg.providerID,
		Enabled:       cfg.enabled,
		NewUserPolicy: cfg.newUserPolicy,
	}, nil
}

// ProviderRealmStatus reports the current realm trust state for a provider
// so the admin UI can show realm-change warnings and confirm migrations.
type ProviderRealmStatus struct {
	ProviderID          string
	TrustedRealm        string
	CurrentRealm        string
	RealmPendingConfirm bool
}

// ProviderRealm returns the realm trust state for providerID.
func (m *Manager) ProviderRealm(providerID string) (ProviderRealmStatus, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cfg, ok := m.providers[providerID]
	if !ok {
		return ProviderRealmStatus{}, ErrProviderNotFound
	}
	return ProviderRealmStatus{
		ProviderID:          cfg.providerID,
		TrustedRealm:        cfg.trustedRealm,
		CurrentRealm:        cfg.currentRealm,
		RealmPendingConfirm: cfg.realmPendingConfirm,
	}, nil
}

// ObserveProviderRealm updates the realm reported by WatchStatus for providerID.
//   - An empty/invalid realm clears currentRealm and revokes active sessions
//     for providerID (failing closed while disconnected), without permanently
//     latching realmPendingConfirm so a transient reconnect to the SAME
//     trustedRealm recovers cleanly.
//   - A different non-empty realm from trustedRealm latches realmPendingConfirm
//     sticky-true and revokes active sessions immediately until an admin calls
//     ConfirmProviderRealm (preventing R1 -> R2 -> R1 oscillation bypass).
func (m *Manager) ObserveProviderRealm(providerID, realm string) error {
	m.mu.Lock()
	cfg, ok := m.providers[providerID]
	if !ok {
		m.mu.Unlock()
		return ErrProviderNotFound
	}
	cleanRealm, okRealm := cleanRealmValue(realm)
	if !okRealm {
		cfg.currentRealm = ""
		var revoked []string
		if cfg.trustedRealm != "" {
			revoked = m.revokeByProviderLocked(providerID)
		}
		m.providers[providerID] = cfg
		cb := m.onSessionsRevoked
		m.mu.Unlock()
		if len(revoked) > 0 && cb != nil {
			cb(revoked)
		}
		return ErrRealmRequired
	}
	cfg.currentRealm = cleanRealm
	var revoked []string
	if cfg.trustedRealm == "" {
		cfg.trustedRealm = cleanRealm
		cfg.realmPendingConfirm = false
	} else if cleanRealm != cfg.trustedRealm {
		cfg.realmPendingConfirm = true
		revoked = m.revokeByProviderLocked(providerID)
	}
	m.providers[providerID] = cfg
	cb := m.onSessionsRevoked
	m.mu.Unlock()

	if len(revoked) > 0 && cb != nil {
		cb(revoked)
	}
	return nil
}

// ConfirmProviderRealm lets a verified admin confirm a changed realm (e.g.
// after a confirmed Headscale/NetBird control-server migration). Existing
// linked identities and their must_match pins are carried over to the new realm
// so Headscale ID reuse is still caught after confirmation. Stale pending
// requests from the old realm are purged so they can never be approved across
// a realm boundary.
func (m *Manager) ConfirmProviderRealm(ctx context.Context, adminAccountID, providerID, expectedNewRealm string) error {
	if err := m.requireAdmin(ctx, adminAccountID); err != nil {
		return err
	}
	cleanRealm, ok := cleanRealmValue(expectedNewRealm)
	if !ok {
		return ErrRealmRequired
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg, exists := m.providers[providerID]
	if !exists {
		return ErrProviderNotFound
	}
	if cfg.currentRealm == "" || cfg.currentRealm != cleanRealm {
		return ErrRealmChanged
	}
	cfg.trustedRealm = cleanRealm
	cfg.realmPendingConfirm = false
	m.providers[providerID] = cfg
	for k, link := range m.links {
		if k.providerID == providerID {
			link.Realm = cleanRealm
			m.links[k] = link
		}
	}
	for k, blk := range m.blocked {
		if k.providerID == providerID {
			blk.Realm = cleanRealm
			m.blocked[k] = blk
		}
	}
	for k := range m.pending {
		if k.providerID == providerID {
			delete(m.pending, k)
		}
	}
	return nil
}

// ConfirmIdentityMustMatch lets a verified admin accept a changed must_match
// value (e.g. a renamed Headscale user) for an existing linked identity.
// Enforces the admin-self-only rule: if the linked account is an admin, ONLY
// that admin themselves with credentialVerified == true may rebind its
// must_match value.
func (m *Manager) ConfirmIdentityMustMatch(ctx context.Context, adminAccountID, providerID, permanentID, newMustMatch string, credentialVerified bool) error {
	if err := m.requireAdmin(ctx, adminAccountID); err != nil {
		return err
	}
	mm := strings.TrimSpace(newMustMatch)
	if mm == "" || len(mm) > maxPermanentIDLen || !utf8.ValidString(mm) || !allPrintableNoCf(mm) {
		return ErrInvalidPeer
	}
	key := peerKey{providerID: providerID, permanentID: strings.TrimSpace(permanentID)}

	m.mu.RLock()
	link, ok := m.links[key]
	m.mu.RUnlock()
	if !ok {
		return ErrIdentityNotFound
	}
	target, err := m.accounts.GetAccount(ctx, link.AccountID)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrAccountNotFound, err)
	}
	if target.Role == "admin" {
		if adminAccountID != target.ID {
			return ErrAdminSelfLinkOnly
		}
		if !credentialVerified {
			return ErrPasswordProofRequired
		}
	}

	m.mu.Lock()
	link, ok = m.links[key]
	if !ok || link.AccountID != target.ID {
		m.mu.Unlock()
		return ErrIdentityNotFound
	}
	link.MustMatch = mm
	m.links[key] = link
	revoked := m.revokeByPeerLocked(key)
	cb := m.onSessionsRevoked
	m.mu.Unlock()

	if len(revoked) > 0 && cb != nil {
		cb(revoked)
	}
	return nil
}

// AuthenticateProviderRequest verifies that an HTTP request arrived directly
// from a registered, enabled provider proxy with a matching shared secret and
// no forwarding headers. It ALWAYS strips provider headers (case-insensitively
// from both r.Header and r.Trailer) so downstream handlers and proxied apps
// never see the secret token.
//
// Only KindUser and KindDevice with valid permanent IDs are returned with ok=true.
// KindNameOnly returns (sanitizedPeer, "", false, ErrNameOnlyIdentity) so the UI
// may display a hint while never signing in or populating an auth context.
// KindUnspecified, KindNone, subnet routers, and forwarding headers return ok=false, err=nil.
func (m *Manager) AuthenticateProviderRequest(ctx context.Context, r *http.Request, trustedConn func(*http.Request) bool) (PeerIdentity, string, bool, error) {
	tokens := collectAndStripHeader(r.Header, HeaderProviderToken)
	peers := collectAndStripHeader(r.Header, HeaderProviderPeer)
	collectAndStripHeader(r.Trailer, HeaderProviderToken)
	collectAndStripHeader(r.Trailer, HeaderProviderPeer)

	if trustedConn == nil || !trustedConn(r) {
		return PeerIdentity{}, "", false, nil
	}
	if len(tokens) == 0 && len(peers) == 0 {
		return PeerIdentity{}, "", false, nil
	}
	if len(tokens) != 1 || len(peers) != 1 || tokens[0] == "" {
		return PeerIdentity{}, "", false, ErrInvalidPeer
	}
	if err := validatePeerRef(peers[0]); err != nil {
		return PeerIdentity{}, "", false, err
	}
	// Any forwarding header disqualifies network identity (subnet router / proxy).
	if hasForwardingHeaders(r.Header) {
		return PeerIdentity{}, "", false, nil
	}

	providerID, enabled := m.matchProviderToken(tokens[0])
	if providerID == "" {
		return PeerIdentity{}, "", false, ErrInvalidPeer
	}
	if !enabled {
		return PeerIdentity{}, "", false, ErrProviderDisabled
	}

	peerRef := peers[0]
	peer, err := m.verifier.IdentifyPeer(ctx, providerID, peerRef)
	if err != nil {
		return PeerIdentity{}, "", false, fmt.Errorf("%w: %w", ErrProviderUnavailable, err)
	}
	// Pin ProviderID to the authenticated provider token; never trust a conflicting value.
	if peer.ProviderID != "" && peer.ProviderID != providerID {
		return PeerIdentity{}, "", false, ErrInvalidPeer
	}
	peer.ProviderID = providerID
	if peer.ViaSubnetRouter || peer.Kind == KindUnspecified || peer.Kind == KindNone {
		return PeerIdentity{}, "", false, nil
	}
	if peer.Kind == KindNameOnly {
		sanitized := PeerIdentity{
			ProviderID:  providerID,
			Kind:        KindNameOnly,
			DisplayName: sanitizeText(peer.DisplayName, maxNameLength),
			Address:     sanitizeText(peer.Address, maxPeerAddressLen),
		}
		return sanitized, "", false, ErrNameOnlyIdentity
	}
	// Empty realm counts as no identity (#49).
	if strings.TrimSpace(peer.Realm) == "" {
		return PeerIdentity{}, "", false, nil
	}
	normPeer, err := normalizePeer(peer)
	if err != nil {
		return PeerIdentity{}, "", false, err
	}
	return normPeer, peerRef, true, nil
}

type peerContextKey struct{}

// VerifiedRequestPeer bundles a peer identity verified by Middleware along with
// the opaque provider reference needed for 1-minute re-verification.
type VerifiedRequestPeer struct {
	Peer    PeerIdentity
	PeerRef string
}

// PeerFromContext returns the verified network peer attached by Middleware, if any.
func PeerFromContext(ctx context.Context) (VerifiedRequestPeer, bool) {
	v, ok := ctx.Value(peerContextKey{}).(VerifiedRequestPeer)
	if !ok || (v.Peer.Kind != KindUser && v.Peer.Kind != KindDevice) {
		return VerifiedRequestPeer{}, false
	}
	return v, true
}

// Middleware strips X-Acasa-Provider-Token and X-Acasa-Provider-Peer from EVERY
// incoming request (and clears any pre-existing peer context value). When a
// request arrives over a trusted provider connection with a valid token, no
// forwarding headers, and resolves to a verified KindUser or KindDevice peer,
// the peer is attached to r.Context() (accessible via PeerFromContext).
func (m *Manager) Middleware(trustedConn func(*http.Request) bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			peer, peerRef, ok, err := m.AuthenticateProviderRequest(r.Context(), r, trustedConn)
			if err == nil && ok {
				ctx := context.WithValue(r.Context(), peerContextKey{}, VerifiedRequestPeer{
					Peer:    peer,
					PeerRef: peerRef,
				})
				r = r.WithContext(ctx)
			} else if r.Context().Value(peerContextKey{}) != nil {
				// Never carry over a stale peer context from an outer wrapper.
				r = r.WithContext(context.WithValue(r.Context(), peerContextKey{}, VerifiedRequestPeer{}))
			}
			next.ServeHTTP(w, r)
		})
	}
}

// SignIn attempts to sign in a verified peer via network identity.
//   - Requires the provider to be registered and Enabled, and peerRef valid.
//   - Rejects KindNameOnly, KindUnspecified, KindNone, subnet routers, and empty permanent IDs.
//   - Rejects blocked peers even when NewUserPolicy is PolicyAllow.
//   - Signs in linked accounts (both KindUser and admin-linked KindDevice).
//   - For unlinked KindDevice: refuses (devices must be linked once by an admin).
//   - For unlinked KindUser: obeys NewUserPolicy (refuse / ask / allow), with
//     singleflight deduplication to prevent orphaned accounts under concurrency.
func (m *Manager) SignIn(ctx context.Context, peer PeerIdentity, peerRef string) (SignInOutcome, error) {
	normPeer, err := normalizePeer(peer)
	if err != nil {
		return SignInOutcome{}, err
	}
	if err := validatePeerRef(peerRef); err != nil {
		return SignInOutcome{}, err
	}
	key := peerKey{providerID: normPeer.ProviderID, permanentID: normPeer.PermanentID}

	for {
		m.mu.Lock()
		// If another goroutine is currently creating an account for this exact peer,
		// wait for it to finish and re-evaluate instead of creating an orphan account.
		if waitCh, busy := m.creating[key]; busy {
			m.mu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				return SignInOutcome{}, ctx.Err()
			}
		}

		cfg, ok := m.providers[normPeer.ProviderID]
		if !ok {
			m.mu.Unlock()
			return SignInOutcome{}, ErrProviderNotFound
		}
		if !cfg.enabled {
			m.mu.Unlock()
			return SignInOutcome{}, ErrProviderDisabled
		}
		if cfg.realmPendingConfirm || (cfg.trustedRealm != "" && (cfg.currentRealm == "" || normPeer.Realm != cfg.trustedRealm)) {
			m.mu.Unlock()
			return SignInOutcome{}, ErrRealmChanged
		}
		if _, blocked := m.blocked[key]; blocked {
			m.mu.Unlock()
			return SignInOutcome{}, ErrBlocked
		}
		if link, linked := m.links[key]; linked {
			if link.Kind != normPeer.Kind {
				m.mu.Unlock()
				return SignInOutcome{}, ErrInvalidPeer
			}
			if link.Realm != normPeer.Realm {
				m.mu.Unlock()
				return SignInOutcome{}, ErrRealmChanged
			}
			if normPeer.MustMatch != link.MustMatch {
				revoked := m.revokeByPeerLocked(key)
				cb := m.onSessionsRevoked
				m.mu.Unlock()
				if len(revoked) > 0 && cb != nil {
					cb(revoked)
				}
				return SignInOutcome{}, ErrMustMatchChanged
			}
			if cfg.trustedRealm == "" {
				cfg.trustedRealm = normPeer.Realm
				cfg.currentRealm = normPeer.Realm
				m.providers[normPeer.ProviderID] = cfg
			}
			accountID := link.AccountID
			m.mu.Unlock()

			acct, err := m.accounts.GetAccount(ctx, accountID)
			if err != nil {
				return SignInOutcome{}, fmt.Errorf("%w: %w", ErrAccountNotFound, err)
			}
			tok, err := m.issueSession(acct.ID, normPeer.ProviderID, normPeer.PermanentID, normPeer.Realm, normPeer.MustMatch, normPeer.Kind, peerRef)
			if err != nil {
				return SignInOutcome{}, err
			}
			return SignInOutcome{
				Status:       "signed_in",
				SessionToken: tok,
				Account:      acct,
			}, nil
		}

		// Unlinked peer. Devices (NetBird/WireGuard) are NEVER auto-created; an admin links them once.
		if normPeer.Kind == KindDevice {
			m.mu.Unlock()
			return SignInOutcome{}, ErrRefused
		}

		switch cfg.newUserPolicy {
		case PolicyRefuse:
			m.mu.Unlock()
			return SignInOutcome{}, ErrRefused

		case PolicyAsk:
			now := m.now().UTC()
			if cfg.trustedRealm == "" {
				cfg.trustedRealm = normPeer.Realm
				cfg.currentRealm = normPeer.Realm
				m.providers[normPeer.ProviderID] = cfg
			}
			if existing, exists := m.pending[key]; exists {
				if existing.Realm != normPeer.Realm || existing.MustMatch != normPeer.MustMatch || existing.Kind != normPeer.Kind {
					reqID, err := randomHexID(16)
					if err != nil {
						m.mu.Unlock()
						return SignInOutcome{}, err
					}
					m.pending[key] = PendingRequest{
						ID:          reqID,
						ProviderID:  normPeer.ProviderID,
						PermanentID: normPeer.PermanentID,
						Realm:       normPeer.Realm,
						MustMatch:   normPeer.MustMatch,
						Kind:        normPeer.Kind,
						DisplayName: normPeer.DisplayName,
						Address:     normPeer.Address,
						RequestedAt: now,
						UpdatedAt:   now,
					}
				} else {
					existing.DisplayName = normPeer.DisplayName
					existing.Address = normPeer.Address
					existing.UpdatedAt = now
					m.pending[key] = existing
				}
				m.mu.Unlock()
				return SignInOutcome{}, ErrPendingApproval
			}
			if len(m.pending) >= MaxPendingRequests {
				m.mu.Unlock()
				return SignInOutcome{}, ErrPendingQueueFull
			}
			reqID, err := randomHexID(16)
			if err != nil {
				m.mu.Unlock()
				return SignInOutcome{}, err
			}
			m.pending[key] = PendingRequest{
				ID:          reqID,
				ProviderID:  normPeer.ProviderID,
				PermanentID: normPeer.PermanentID,
				Realm:       normPeer.Realm,
				MustMatch:   normPeer.MustMatch,
				Kind:        normPeer.Kind,
				DisplayName: normPeer.DisplayName,
				Address:     normPeer.Address,
				RequestedAt: now,
				UpdatedAt:   now,
			}
			m.mu.Unlock()
			return SignInOutcome{}, ErrPendingApproval

		case PolicyAllow:
			// Claim per-peer creation slot so concurrent SignIn calls never orphan accounts.
			doneCh := make(chan struct{})
			m.creating[key] = doneCh
			m.mu.Unlock()
			return m.autoCreateAndSignIn(ctx, key, normPeer, peerRef, doneCh)

		default:
			m.mu.Unlock()
			return SignInOutcome{}, ErrRefused
		}
	}
}

func (m *Manager) autoCreateAndSignIn(ctx context.Context, key peerKey, normPeer PeerIdentity, peerRef string, doneCh chan struct{}) (SignInOutcome, error) {
	defer func() {
		m.mu.Lock()
		delete(m.creating, key)
		close(doneCh)
		m.mu.Unlock()
	}()

	acct, err := m.createMemberWithRetry(ctx, normPeer.DisplayName)
	if err != nil {
		return SignInOutcome{}, err
	}
	if acct.Role != "member" {
		return SignInOutcome{}, errors.New("account directory violated member-only invariant for network sign-in")
	}

	m.mu.Lock()
	cfg2, ok2 := m.providers[normPeer.ProviderID]
	if !ok2 {
		m.mu.Unlock()
		return SignInOutcome{}, ErrProviderNotFound
	}
	if !cfg2.enabled {
		m.mu.Unlock()
		return SignInOutcome{}, ErrProviderDisabled
	}
	if cfg2.realmPendingConfirm || (cfg2.trustedRealm != "" && (cfg2.currentRealm == "" || normPeer.Realm != cfg2.trustedRealm)) {
		m.mu.Unlock()
		return SignInOutcome{}, ErrRealmChanged
	}
	if _, blocked := m.blocked[key]; blocked {
		m.mu.Unlock()
		return SignInOutcome{}, ErrBlocked
	}
	if existing, linked := m.links[key]; linked {
		if existing.Kind != normPeer.Kind {
			m.mu.Unlock()
			return SignInOutcome{}, ErrInvalidPeer
		}
		if existing.Realm != normPeer.Realm {
			m.mu.Unlock()
			return SignInOutcome{}, ErrRealmChanged
		}
		if normPeer.MustMatch != existing.MustMatch {
			revoked := m.revokeByPeerLocked(key)
			cb := m.onSessionsRevoked
			m.mu.Unlock()
			if len(revoked) > 0 && cb != nil {
				cb(revoked)
			}
			return SignInOutcome{}, ErrMustMatchChanged
		}
		acctID := existing.AccountID
		m.mu.Unlock()
		existingAcct, err := m.accounts.GetAccount(ctx, acctID)
		if err != nil {
			return SignInOutcome{}, fmt.Errorf("%w: %w", ErrAccountNotFound, err)
		}
		tok, err := m.issueSession(existingAcct.ID, normPeer.ProviderID, normPeer.PermanentID, normPeer.Realm, normPeer.MustMatch, normPeer.Kind, peerRef)
		if err != nil {
			return SignInOutcome{}, err
		}
		return SignInOutcome{Status: "signed_in", SessionToken: tok, Account: existingAcct}, nil
	}
	if cfg2.newUserPolicy != PolicyAllow {
		m.mu.Unlock()
		return SignInOutcome{}, ErrRefused
	}
	if cfg2.trustedRealm == "" {
		cfg2.trustedRealm = normPeer.Realm
		cfg2.currentRealm = normPeer.Realm
		m.providers[normPeer.ProviderID] = cfg2
	}

	m.addLinkLocked(LinkedIdentity{
		ProviderID:  normPeer.ProviderID,
		PermanentID: normPeer.PermanentID,
		Realm:       normPeer.Realm,
		MustMatch:   normPeer.MustMatch,
		Kind:        normPeer.Kind,
		AccountID:   acct.ID,
		DisplayName: normPeer.DisplayName,
		Address:     normPeer.Address,
		LinkedAt:    m.now().UTC(),
		LinkedBy:    "auto",
	})
	delete(m.pending, key)
	m.mu.Unlock()

	tok, err := m.issueSession(acct.ID, normPeer.ProviderID, normPeer.PermanentID, normPeer.Realm, normPeer.MustMatch, normPeer.Kind, peerRef)
	if err != nil {
		return SignInOutcome{}, err
	}
	return SignInOutcome{
		Status:       "auto_created",
		SessionToken: tok,
		Account:      acct,
	}, nil
}

// LinkIdentity links a verified network identity (KindUser or KindDevice) to an
// existing acasa account, enforcing every linking security rule:
//   - KindNameOnly / KindUnspecified / KindNone / subnet routers are rejected.
//   - ActorAccountID is verified against AccountDirectory (no trusted bool flags).
//   - An admin account may ONLY be linked by that admin themselves, with credential proof.
//   - Any account with a password OR passkey requires CredentialVerified == true AND ActorAccountID == TargetAccountID.
//   - An admin may link an identity to a passwordless/passkey-less member account without a password.
//   - Blocked identities must be explicitly unblocked by an admin first.
func (m *Manager) LinkIdentity(ctx context.Context, in LinkInput) (LinkedIdentity, error) {
	normPeer, err := normalizePeer(in.Peer)
	if err != nil {
		return LinkedIdentity{}, err
	}
	if in.ActorAccountID == "" || in.TargetAccountID == "" {
		return LinkedIdentity{}, ErrForbidden
	}

	actor, err := m.accounts.GetAccount(ctx, in.ActorAccountID)
	if err != nil {
		return LinkedIdentity{}, ErrForbidden
	}
	target, err := m.accounts.GetAccount(ctx, in.TargetAccountID)
	if err != nil {
		return LinkedIdentity{}, fmt.Errorf("%w: %w", ErrAccountNotFound, err)
	}
	if err := checkLinkAuthorization(actor, target, in.CredentialVerified); err != nil {
		return LinkedIdentity{}, err
	}

	key := peerKey{providerID: normPeer.ProviderID, permanentID: normPeer.PermanentID}

	m.mu.Lock()
	defer m.mu.Unlock()

	cfg, ok := m.providers[normPeer.ProviderID]
	if !ok {
		return LinkedIdentity{}, ErrProviderNotFound
	}
	if cfg.realmPendingConfirm || (cfg.trustedRealm != "" && (cfg.currentRealm == "" || normPeer.Realm != cfg.trustedRealm)) {
		return LinkedIdentity{}, ErrRealmChanged
	}
	if _, blocked := m.blocked[key]; blocked {
		return LinkedIdentity{}, ErrBlocked
	}
	if _, exists := m.links[key]; exists {
		return LinkedIdentity{}, ErrIdentityAlreadyLinked
	}
	if cfg.trustedRealm == "" {
		cfg.trustedRealm = normPeer.Realm
		cfg.currentRealm = normPeer.Realm
		m.providers[normPeer.ProviderID] = cfg
	}

	link := LinkedIdentity{
		ProviderID:  normPeer.ProviderID,
		PermanentID: normPeer.PermanentID,
		Realm:       normPeer.Realm,
		MustMatch:   normPeer.MustMatch,
		Kind:        normPeer.Kind,
		AccountID:   target.ID,
		DisplayName: normPeer.DisplayName,
		Address:     normPeer.Address,
		LinkedAt:    m.now().UTC(),
		LinkedBy:    actor.ID,
	}
	m.addLinkLocked(link)
	delete(m.pending, key)
	return link, nil
}

func checkLinkAuthorization(actor, target Account, credentialVerified bool) error {
	isSelf := actor.ID == target.ID
	if target.Role == "admin" {
		if !isSelf {
			return ErrAdminSelfLinkOnly
		}
		if !credentialVerified {
			return ErrPasswordProofRequired
		}
		return nil
	}
	if target.HasPassword || target.HasPasskey {
		if !isSelf || !credentialVerified {
			return ErrPasswordProofRequired
		}
		return nil
	}
	if actor.Role != "admin" {
		return ErrForbidden
	}
	return nil
}

// ApprovePendingRequest lets a verified admin approve a queued PolicyAsk request,
// either creating a new passwordless member account (if targetAccountID == "")
// or linking to an existing passwordless/passkey-less member account.
func (m *Manager) ApprovePendingRequest(ctx context.Context, adminAccountID, requestID, targetAccountID string) (Account, LinkedIdentity, error) {
	if err := m.requireAdmin(ctx, adminAccountID); err != nil {
		return Account{}, LinkedIdentity{}, err
	}

	m.mu.Lock()
	var (
		foundKey peerKey
		req      PendingRequest
		found    bool
	)
	for k, p := range m.pending {
		if p.ID == requestID {
			foundKey = k
			req = p
			found = true
			break
		}
	}
	if !found {
		m.mu.Unlock()
		return Account{}, LinkedIdentity{}, ErrPendingNotFound
	}
	if _, busy := m.creating[foundKey]; busy {
		m.mu.Unlock()
		return Account{}, LinkedIdentity{}, ErrPendingApproval
	}
	if _, blocked := m.blocked[foundKey]; blocked {
		m.mu.Unlock()
		return Account{}, LinkedIdentity{}, ErrBlocked
	}
	if _, linked := m.links[foundKey]; linked {
		delete(m.pending, foundKey)
		m.mu.Unlock()
		return Account{}, LinkedIdentity{}, ErrIdentityAlreadyLinked
	}
	if targetAccountID == "" && req.Kind != KindUser {
		m.mu.Unlock()
		return Account{}, LinkedIdentity{}, ErrInvalidPeer
	}
	cfgPre, provOKPre := m.providers[req.ProviderID]
	if !provOKPre {
		m.mu.Unlock()
		return Account{}, LinkedIdentity{}, ErrProviderNotFound
	}
	if cfgPre.realmPendingConfirm || (cfgPre.trustedRealm != "" && (cfgPre.currentRealm == "" || req.Realm != cfgPre.trustedRealm)) {
		m.mu.Unlock()
		return Account{}, LinkedIdentity{}, ErrRealmChanged
	}
	doneCh := make(chan struct{})
	m.creating[foundKey] = doneCh
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.creating, foundKey)
		close(doneCh)
		m.mu.Unlock()
	}()

	var acct Account
	if targetAccountID == "" {
		created, err := m.createMemberWithRetry(ctx, req.DisplayName)
		if err != nil {
			return Account{}, LinkedIdentity{}, err
		}
		if created.Role != "member" {
			return Account{}, LinkedIdentity{}, errors.New("account directory violated member-only invariant")
		}
		acct = created
	} else {
		existing, err := m.accounts.GetAccount(ctx, targetAccountID)
		if err != nil {
			return Account{}, LinkedIdentity{}, fmt.Errorf("%w: %w", ErrAccountNotFound, err)
		}
		if existing.Role == "admin" {
			return Account{}, LinkedIdentity{}, ErrAdminSelfLinkOnly
		}
		if existing.HasPassword || existing.HasPasskey {
			return Account{}, LinkedIdentity{}, ErrPasswordProofRequired
		}
		acct = existing
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	curPending, stillPending := m.pending[foundKey]
	if !stillPending || curPending.ID != requestID {
		return Account{}, LinkedIdentity{}, ErrPendingNotFound
	}
	if _, blocked := m.blocked[foundKey]; blocked {
		return Account{}, LinkedIdentity{}, ErrBlocked
	}
	if _, linked := m.links[foundKey]; linked {
		return Account{}, LinkedIdentity{}, ErrIdentityAlreadyLinked
	}

	cfg, ok := m.providers[req.ProviderID]
	if !ok {
		return Account{}, LinkedIdentity{}, ErrProviderNotFound
	}
	if cfg.realmPendingConfirm || (cfg.trustedRealm != "" && (cfg.currentRealm == "" || req.Realm != cfg.trustedRealm)) {
		return Account{}, LinkedIdentity{}, ErrRealmChanged
	}
	if cfg.trustedRealm == "" {
		cfg.trustedRealm = req.Realm
		cfg.currentRealm = req.Realm
		m.providers[req.ProviderID] = cfg
	}
	link := LinkedIdentity{
		ProviderID:  req.ProviderID,
		PermanentID: req.PermanentID,
		Realm:       req.Realm,
		MustMatch:   req.MustMatch,
		Kind:        req.Kind,
		AccountID:   acct.ID,
		DisplayName: req.DisplayName,
		Address:     req.Address,
		LinkedAt:    m.now().UTC(),
		LinkedBy:    adminAccountID,
	}
	m.addLinkLocked(link)
	delete(m.pending, foundKey)
	return acct, link, nil
}

// RefusePendingRequest rejects a pending access request and permanently records
// (provider, permanent_id) in the blocklist so they stay out even under PolicyAllow.
func (m *Manager) RefusePendingRequest(ctx context.Context, adminAccountID, requestID, reason string) error {
	if err := m.requireAdmin(ctx, adminAccountID); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	for k, p := range m.pending {
		if p.ID == requestID {
			delete(m.pending, k)
			m.blocked[k] = BlockedPeer{
				ProviderID:  p.ProviderID,
				PermanentID: p.PermanentID,
				Realm:       p.Realm,
				DisplayName: p.DisplayName,
				Address:     p.Address,
				BlockedAt:   m.now().UTC(),
				BlockedBy:   adminAccountID,
				Reason:      sanitizeText(reason, maxPeerAddressLen),
			}
			return nil
		}
	}
	return ErrPendingNotFound
}

// UnlinkOwnIdentity lets an account owner remove one of their own linked
// network identities, while refusing to remove their last active way to sign in.
// Active sessions for that identity are immediately revoked.
func (m *Manager) UnlinkOwnIdentity(ctx context.Context, accountID, providerID, permanentID string) error {
	acct, err := m.accounts.GetAccount(ctx, accountID)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrAccountNotFound, err)
	}
	key := peerKey{providerID: providerID, permanentID: strings.TrimSpace(permanentID)}

	m.mu.Lock()
	link, ok := m.links[key]
	if !ok || link.AccountID != accountID {
		m.mu.Unlock()
		return ErrIdentityNotFound
	}
	otherMethods := 0
	for _, k := range m.byAccount[accountID] {
		if k == key {
			continue
		}
		if prov, exists := m.providers[k.providerID]; exists && prov.enabled {
			otherMethods++
		}
	}
	if acct.HasPassword {
		otherMethods++
	}
	if acct.HasPasskey {
		otherMethods++
	}
	if otherMethods <= 0 {
		m.mu.Unlock()
		return ErrLastAuthMethod
	}
	m.removeLinkLocked(key)
	revoked := m.revokeByPeerLocked(key)
	cb := m.onSessionsRevoked
	m.mu.Unlock()

	if len(revoked) > 0 && cb != nil {
		cb(revoked)
	}
	return nil
}

// AdminRemoveIdentity removes a linked identity, immediately revokes all of its
// sessions, and adds (provider, permanent_id) to the blocklist so they stay out
// even if PolicyAllow is turned on, until an admin calls UnblockPeer.
func (m *Manager) AdminRemoveIdentity(ctx context.Context, adminAccountID, providerID, permanentID, reason string) error {
	if err := m.requireAdmin(ctx, adminAccountID); err != nil {
		return err
	}
	key := peerKey{providerID: providerID, permanentID: strings.TrimSpace(permanentID)}

	m.mu.Lock()
	link, ok := m.links[key]
	if !ok {
		m.mu.Unlock()
		return ErrIdentityNotFound
	}
	m.removeLinkLocked(key)
	delete(m.pending, key)
	m.blocked[key] = BlockedPeer{
		ProviderID:  link.ProviderID,
		PermanentID: link.PermanentID,
		Realm:       link.Realm,
		DisplayName: link.DisplayName,
		Address:     link.Address,
		BlockedAt:   m.now().UTC(),
		BlockedBy:   adminAccountID,
		Reason:      sanitizeText(reason, maxPeerAddressLen),
	}
	revoked := m.revokeByPeerLocked(key)
	cb := m.onSessionsRevoked
	m.mu.Unlock()

	if len(revoked) > 0 && cb != nil {
		cb(revoked)
	}
	return nil
}

// UnblockPeer lets a verified admin allow a previously refused or removed peer again.
func (m *Manager) UnblockPeer(ctx context.Context, adminAccountID, providerID, permanentID string) error {
	if err := m.requireAdmin(ctx, adminAccountID); err != nil {
		return err
	}
	key := peerKey{providerID: providerID, permanentID: strings.TrimSpace(permanentID)}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.blocked, key)
	return nil
}

// CanAddLocalAuth checks whether an account is allowed to add a password or
// passkey. Accounts that already have a password/passkey (including admins) may
// manage theirs; passwordless network-identity members require explicit admin
// permission (Account.AllowLocalAuth == true).
func (m *Manager) CanAddLocalAuth(ctx context.Context, accountID string) error {
	acct, err := m.accounts.GetAccount(ctx, accountID)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrAccountNotFound, err)
	}
	if acct.Role == "admin" || acct.HasPassword || acct.HasPasskey || acct.AllowLocalAuth {
		return nil
	}
	return ErrLocalAuthNotAllowed
}

// AdminSetAllowLocalAuth lets a verified admin allow (or revoke permission for)
// a passwordless network member to add a password or passkey.
func (m *Manager) AdminSetAllowLocalAuth(ctx context.Context, adminAccountID, accountID string, allowed bool) error {
	if err := m.requireAdmin(ctx, adminAccountID); err != nil {
		return err
	}
	return m.accounts.SetAllowLocalAuth(ctx, accountID, allowed)
}

// RevokeSession immediately terminates one network-identity session and notifies
// live-connection listeners.
func (m *Manager) RevokeSession(sessionID string) {
	m.revokeAndNotify(sessionID)
}

// RevokeAccountSessions immediately terminates all network-identity sessions for
// accountID (call on account deletion or `acasa admin reset`).
func (m *Manager) RevokeAccountSessions(accountID string) {
	m.mu.Lock()
	var revoked []string
	for sid, st := range m.sessions {
		if st.session.AccountID == accountID {
			delete(m.byHash, st.tokenHash)
			delete(m.sessions, sid)
			revoked = append(revoked, sid)
		}
	}
	slices.Sort(revoked)
	cb := m.onSessionsRevoked
	m.mu.Unlock()

	if len(revoked) > 0 && cb != nil {
		cb(revoked)
	}
}

// ValidateSession verifies a network-identity session token on an incoming
// request:
//   - The request MUST arrive through the SAME provider, with the SAME IdentityKind
//     (KindUser or KindDevice), and for the SAME permanent ID.
//   - The provider must still be enabled, the peer must not be blocked, and the
//     identity must still be linked to the session's account.
//   - If at least ReverifyInterval (1 minute) has elapsed since LastVerifiedAt
//     (or the clock jumped backward), performs single-flight detached
//     re-verification against IdentifyPeer and AccountDirectory. A canceled
//     caller ctx returns ctx.Err() without killing a healthy session; a real
//     provider failure/mismatch revokes the session immediately.
func (m *Manager) ValidateSession(ctx context.Context, token string, reqPeer PeerIdentity, reqPeerRef string) (Session, error) {
	if token == "" {
		return Session{}, ErrSessionInvalid
	}
	h := sha256.Sum256([]byte(token))

	m.mu.Lock()
	sid, ok := m.byHash[h]
	if !ok {
		m.mu.Unlock()
		return Session{}, ErrSessionInvalid
	}
	st, ok := m.sessions[sid]
	if !ok {
		delete(m.byHash, h)
		m.mu.Unlock()
		return Session{}, ErrSessionInvalid
	}

	now := m.now().UTC()
	if now.After(st.session.ExpiresAt) || now.Sub(st.session.LastUsedAt) > DefaultSessionIdleTimeout {
		revoked := m.revokeSessionLocked(sid)
		cb := m.onSessionsRevoked
		m.mu.Unlock()
		if len(revoked) > 0 && cb != nil {
			cb(revoked)
		}
		return Session{}, ErrSessionInvalid
	}

	// Check provider/link/blocklist/realm revocation first before mismatch errors.
	cfg, provOK := m.providers[st.session.ProviderID]
	key := peerKey{providerID: st.session.ProviderID, permanentID: st.session.PermanentID}
	link, linkOK := m.links[key]
	_, blocked := m.blocked[key]
	if !provOK || !cfg.enabled || !linkOK || link.AccountID != st.session.AccountID || link.Kind != st.session.Kind || blocked {
		revoked := m.revokeSessionLocked(sid)
		cb := m.onSessionsRevoked
		m.mu.Unlock()
		if len(revoked) > 0 && cb != nil {
			cb(revoked)
		}
		return Session{}, ErrSessionInvalid
	}
	if cfg.realmPendingConfirm || cfg.currentRealm == "" || cfg.trustedRealm != st.session.Realm || link.Realm != st.session.Realm {
		revoked := m.revokeSessionLocked(sid)
		cb := m.onSessionsRevoked
		m.mu.Unlock()
		if len(revoked) > 0 && cb != nil {
			cb(revoked)
		}
		return Session{}, ErrRealmChanged
	}

	// Session must only work through its originating provider, realm, kind, and peer.
	if reqPeer.ViaSubnetRouter ||
		(reqPeer.Kind != KindUser && reqPeer.Kind != KindDevice) ||
		reqPeer.ProviderID != st.session.ProviderID ||
		reqPeer.Kind != st.session.Kind ||
		strings.TrimSpace(reqPeer.PermanentID) != st.session.PermanentID {
		m.mu.Unlock()
		return Session{}, ErrSessionProviderMismatch
	}
	if strings.TrimSpace(reqPeer.Realm) != st.session.Realm {
		revoked := m.revokeSessionLocked(sid)
		cb := m.onSessionsRevoked
		m.mu.Unlock()
		if len(revoked) > 0 && cb != nil {
			cb(revoked)
		}
		return Session{}, ErrRealmChanged
	}
	reqMM := strings.TrimSpace(reqPeer.MustMatch)
	if st.session.MustMatch != link.MustMatch || reqMM != link.MustMatch {
		revoked := m.revokeSessionLocked(sid)
		cb := m.onSessionsRevoked
		m.mu.Unlock()
		if len(revoked) > 0 && cb != nil {
			cb(revoked)
		}
		return Session{}, ErrMustMatchChanged
	}

	needsReverify := now.Sub(st.session.LastVerifiedAt) >= ReverifyInterval || now.Before(st.session.LastVerifiedAt)
	if !needsReverify {
		st.session.LastUsedAt = now
		if validatePeerRef(reqPeerRef) == nil {
			st.peerRef = reqPeerRef
		}
		out := st.session
		m.mu.Unlock()
		return out, nil
	}

	peerRefToCheck := st.peerRef
	if validatePeerRef(reqPeerRef) == nil {
		peerRefToCheck = reqPeerRef
	}
	m.mu.Unlock()

	return m.reverifySession(ctx, sid, peerRefToCheck, now, true)
}

// ReverifyDueSessions actively re-verifies all sessions whose 1-minute window
// has elapsed (or that expired/went idle) so idle SSE/WebSocket live connections
// terminate within a minute of a provider share being revoked or an account
// being deleted. Background re-verification does NOT advance LastUsedAt so the
// 30-day idle timeout still expires idle sessions.
func (m *Manager) ReverifyDueSessions(ctx context.Context) error {
	now := m.now().UTC()

	type dueItem struct {
		sid     string
		peerRef string
	}
	var (
		due     []dueItem
		expired []string
	)

	m.mu.Lock()
	for sid, st := range m.sessions {
		if now.After(st.session.ExpiresAt) || now.Sub(st.session.LastUsedAt) > DefaultSessionIdleTimeout {
			expired = append(expired, m.revokeSessionLocked(sid)...)
			continue
		}
		if now.Sub(st.session.LastVerifiedAt) >= ReverifyInterval || now.Before(st.session.LastVerifiedAt) {
			due = append(due, dueItem{sid: sid, peerRef: st.peerRef})
		}
	}
	cb := m.onSessionsRevoked
	m.mu.Unlock()

	if len(expired) > 0 && cb != nil {
		slices.Sort(expired)
		cb(expired)
	}

	for _, item := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		_, _ = m.reverifySession(ctx, item.sid, item.peerRef, now, false)
	}
	return nil
}

// reverifySession deduplicates concurrent re-verifications for the same session
// ID and executes IdentifyPeer + GetAccount using a detached bounded timeout so
// an aborted client HTTP request never destroys a healthy session.
func (m *Manager) reverifySession(ctx context.Context, sid, peerRefOverride string, startedAt time.Time, touchLastUsed bool) (Session, error) {
	m.mu.Lock()
	if call, inflight := m.reverifyInFlight[sid]; inflight {
		m.mu.Unlock()
		select {
		case <-call.done:
			if call.err == nil && touchLastUsed {
				m.mu.Lock()
				if st, ok := m.sessions[sid]; ok {
					st.session.LastUsedAt = m.now().UTC()
				}
				m.mu.Unlock()
			}
			return call.sess, call.err
		case <-ctx.Done():
			return Session{}, ctx.Err()
		}
	}
	st, ok := m.sessions[sid]
	if !ok {
		m.mu.Unlock()
		return Session{}, ErrSessionInvalid
	}
	expectedProvider := st.session.ProviderID
	expectedPermID := st.session.PermanentID
	expectedRealm := st.session.Realm
	expectedKind := st.session.Kind
	expectedAccountID := st.session.AccountID
	peerRefToCheck := peerRefOverride
	if peerRefToCheck == "" {
		peerRefToCheck = st.peerRef
	}
	call := &reverifyCall{done: make(chan struct{})}
	m.reverifyInFlight[sid] = call
	m.mu.Unlock()

	// Run provider verification in a goroutine with a detached bounded timeout so
	// caller cancellation never triggers false session revocation.
	go func() {
		rpcCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.reverifyTimeout)
		defer cancel()

		sess, err := m.executeReverify(rpcCtx, sid, expectedProvider, expectedPermID, expectedRealm, expectedKind, expectedAccountID, peerRefToCheck, startedAt, touchLastUsed)

		m.mu.Lock()
		call.sess = sess
		call.err = err
		close(call.done)
		delete(m.reverifyInFlight, sid)
		m.mu.Unlock()
	}()

	select {
	case <-call.done:
		return call.sess, call.err
	case <-ctx.Done():
		return Session{}, ctx.Err()
	}
}

func (m *Manager) executeReverify(ctx context.Context, sid, expectedProvider, expectedPermID, expectedRealm string, expectedKind IdentityKind, expectedAccountID, peerRefToCheck string, startedAt time.Time, touchLastUsed bool) (Session, error) {
	if validatePeerRef(peerRefToCheck) != nil {
		m.revokeAndNotify(sid)
		return Session{}, ErrProviderUnavailable
	}
	if _, err := m.accounts.GetAccount(ctx, expectedAccountID); err != nil {
		m.revokeAndNotify(sid)
		return Session{}, ErrSessionInvalid
	}

	verified, err := m.verifier.IdentifyPeer(ctx, expectedProvider, peerRefToCheck)
	if err != nil {
		m.revokeAndNotify(sid)
		return Session{}, fmt.Errorf("%w: %w", ErrProviderUnavailable, err)
	}
	if verified.ProviderID != "" && verified.ProviderID != expectedProvider {
		m.revokeAndNotify(sid)
		return Session{}, ErrSessionProviderMismatch
	}
	verified.ProviderID = expectedProvider
	normVerified, err := normalizePeer(verified)
	if err != nil || normVerified.PermanentID != expectedPermID || normVerified.Kind != expectedKind {
		m.revokeAndNotify(sid)
		return Session{}, ErrSessionProviderMismatch
	}
	if normVerified.Realm != expectedRealm {
		m.revokeAndNotify(sid)
		return Session{}, ErrRealmChanged
	}

	m.mu.Lock()
	st, ok := m.sessions[sid]
	if !ok {
		m.mu.Unlock()
		return Session{}, ErrSessionInvalid
	}
	now := m.now().UTC()
	key := peerKey{providerID: expectedProvider, permanentID: expectedPermID}
	cfg2, provOK2 := m.providers[expectedProvider]
	link2, linkOK2 := m.links[key]
	_, blocked2 := m.blocked[key]
	if now.After(st.session.ExpiresAt) || !provOK2 || !cfg2.enabled || !linkOK2 || link2.AccountID != st.session.AccountID || link2.Kind != expectedKind || blocked2 {
		revoked := m.revokeSessionLocked(sid)
		cb := m.onSessionsRevoked
		m.mu.Unlock()
		if len(revoked) > 0 && cb != nil {
			cb(revoked)
		}
		return Session{}, ErrSessionInvalid
	}
	if cfg2.realmPendingConfirm || cfg2.currentRealm == "" || cfg2.trustedRealm != expectedRealm || link2.Realm != expectedRealm {
		revoked := m.revokeSessionLocked(sid)
		cb := m.onSessionsRevoked
		m.mu.Unlock()
		if len(revoked) > 0 && cb != nil {
			cb(revoked)
		}
		return Session{}, ErrRealmChanged
	}
	if st.session.MustMatch != link2.MustMatch || normVerified.MustMatch != link2.MustMatch {
		revoked := m.revokeSessionLocked(sid)
		cb := m.onSessionsRevoked
		m.mu.Unlock()
		if len(revoked) > 0 && cb != nil {
			cb(revoked)
		}
		return Session{}, ErrMustMatchChanged
	}

	// Anchor LastVerifiedAt to RPC start time so slow RPCs cannot stretch the 1-minute interval.
	st.session.LastVerifiedAt = startedAt
	if touchLastUsed {
		st.session.LastUsedAt = now
	}
	st.peerRef = peerRefToCheck
	out := st.session
	m.mu.Unlock()
	return out, nil
}

// ListIdentities returns all linked network identities for an account.
func (m *Manager) ListIdentities(accountID string) []LinkedIdentity {
	m.mu.RLock()
	defer m.mu.RUnlock()
	keys := m.byAccount[accountID]
	out := make([]LinkedIdentity, 0, len(keys))
	for _, k := range keys {
		if link, ok := m.links[k]; ok {
			out = append(out, link)
		}
	}
	slices.SortFunc(out, func(a, b LinkedIdentity) int {
		if c := strings.Compare(a.ProviderID, b.ProviderID); c != 0 {
			return c
		}
		return strings.Compare(a.PermanentID, b.PermanentID)
	})
	return out
}

// ListPendingRequests returns all awaiting PolicyAsk requests ordered oldest-first.
func (m *Manager) ListPendingRequests() []PendingRequest {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]PendingRequest, 0, len(m.pending))
	for _, p := range m.pending {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b PendingRequest) int {
		if a.RequestedAt.Before(b.RequestedAt) {
			return -1
		}
		if a.RequestedAt.After(b.RequestedAt) {
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// ListBlockedPeers returns all blocked peers ordered by provider and permanent ID.
func (m *Manager) ListBlockedPeers() []BlockedPeer {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]BlockedPeer, 0, len(m.blocked))
	for _, b := range m.blocked {
		out = append(out, b)
	}
	slices.SortFunc(out, func(a, b BlockedPeer) int {
		if c := strings.Compare(a.ProviderID, b.ProviderID); c != 0 {
			return c
		}
		return strings.Compare(a.PermanentID, b.PermanentID)
	})
	return out
}

func (m *Manager) requireAdmin(ctx context.Context, actorAccountID string) error {
	if actorAccountID == "" {
		return ErrForbidden
	}
	actor, err := m.accounts.GetAccount(ctx, actorAccountID)
	if err != nil || actor.Role != "admin" {
		return ErrForbidden
	}
	return nil
}

func (m *Manager) issueSession(accountID, providerID, permanentID, realm, mustMatch string, kind IdentityKind, peerRef string) (SessionToken, error) {
	sid, err := randomHexID(16)
	if err != nil {
		return SessionToken{}, err
	}
	// 256-bit random session token (never a JWT).
	rawTok := "acasa_net_" + rand.Text() + rand.Text()
	h := sha256.Sum256([]byte(rawTok))
	now := m.now().UTC()
	sess := Session{
		ID:             sid,
		AccountID:      accountID,
		ProviderID:     providerID,
		PermanentID:    permanentID,
		Realm:          realm,
		MustMatch:      mustMatch,
		Kind:           kind,
		CreatedAt:      now,
		LastUsedAt:     now,
		LastVerifiedAt: now,
		ExpiresAt:      now.Add(DefaultSessionMaxLifetime),
	}

	key := peerKey{providerID: providerID, permanentID: permanentID}

	m.mu.Lock()
	// Re-verify all security invariants under lock so a concurrent disable/remove/block/realm-change
	// cannot be raced by an in-flight SignIn.
	cfg, provOK := m.providers[providerID]
	if !provOK || !cfg.enabled {
		m.mu.Unlock()
		return SessionToken{}, ErrProviderDisabled
	}
	if cfg.realmPendingConfirm || cfg.currentRealm == "" || cfg.trustedRealm != realm {
		m.mu.Unlock()
		return SessionToken{}, ErrRealmChanged
	}
	if _, blocked := m.blocked[key]; blocked {
		m.mu.Unlock()
		return SessionToken{}, ErrBlocked
	}
	link, linked := m.links[key]
	if !linked || link.AccountID != accountID || link.Kind != kind || link.Realm != realm {
		m.mu.Unlock()
		return SessionToken{}, ErrIdentityNotFound
	}
	if mustMatch != link.MustMatch {
		m.mu.Unlock()
		return SessionToken{}, ErrMustMatchChanged
	}

	// Sweep expired/idle sessions and cap per-account sessions to prevent OOM DoS.
	revoked := m.sweepExpiredLocked(now)
	m.sessions[sid] = &storedSession{
		session:   sess,
		tokenHash: h,
		peerRef:   peerRef,
	}
	m.byHash[h] = sid
	revoked = append(revoked, m.enforceSessionCapLocked(accountID)...)
	cb := m.onSessionsRevoked
	m.mu.Unlock()

	if len(revoked) > 0 && cb != nil {
		slices.Sort(revoked)
		cb(revoked)
	}
	return SessionToken{Session: sess, Token: rawTok}, nil
}

func (m *Manager) sweepExpiredLocked(now time.Time) []string {
	var revoked []string
	for sid, st := range m.sessions {
		if now.After(st.session.ExpiresAt) || now.Sub(st.session.LastUsedAt) > DefaultSessionIdleTimeout {
			revoked = append(revoked, m.revokeSessionLocked(sid)...)
		}
	}
	return revoked
}

func (m *Manager) enforceSessionCapLocked(accountID string) []string {
	var acctSessions []*storedSession
	for _, st := range m.sessions {
		if st.session.AccountID == accountID {
			acctSessions = append(acctSessions, st)
		}
	}
	if len(acctSessions) <= MaxSessionsPerAccount {
		return nil
	}
	slices.SortFunc(acctSessions, func(a, b *storedSession) int {
		if a.session.LastUsedAt.Before(b.session.LastUsedAt) {
			return -1
		}
		if a.session.LastUsedAt.After(b.session.LastUsedAt) {
			return 1
		}
		return strings.Compare(a.session.ID, b.session.ID)
	})
	excess := len(acctSessions) - MaxSessionsPerAccount
	var revoked []string
	for i := range excess {
		revoked = append(revoked, m.revokeSessionLocked(acctSessions[i].session.ID)...)
	}
	return revoked
}

func (m *Manager) matchProviderToken(token string) (string, bool) {
	// Hash incoming token so comparison is always fixed 32-byte ConstantTimeCompare
	// with zero length-oracle timing leak.
	tokHash := sha256.Sum256([]byte(token))

	m.mu.RLock()
	defer m.mu.RUnlock()
	var (
		matchedID      string
		matchedEnabled bool
	)
	for id, cfg := range m.providers {
		if subtle.ConstantTimeCompare(tokHash[:], cfg.secretHash[:]) == 1 {
			matchedID = id
			matchedEnabled = cfg.enabled
		}
	}
	return matchedID, matchedEnabled
}

func (m *Manager) addLinkLocked(link LinkedIdentity) {
	key := peerKey{providerID: link.ProviderID, permanentID: link.PermanentID}
	m.links[key] = link
	if !slices.Contains(m.byAccount[link.AccountID], key) {
		m.byAccount[link.AccountID] = append(m.byAccount[link.AccountID], key)
	}
}

func (m *Manager) removeLinkLocked(key peerKey) {
	link, ok := m.links[key]
	if !ok {
		return
	}
	delete(m.links, key)
	keys := m.byAccount[link.AccountID]
	filtered := slices.DeleteFunc(keys, func(k peerKey) bool { return k == key })
	if len(filtered) == 0 {
		delete(m.byAccount, link.AccountID)
	} else {
		m.byAccount[link.AccountID] = filtered
	}
}

func (m *Manager) revokeSessionLocked(sid string) []string {
	st, ok := m.sessions[sid]
	if !ok {
		return nil
	}
	delete(m.byHash, st.tokenHash)
	delete(m.sessions, sid)
	return []string{sid}
}

func (m *Manager) revokeByProviderLocked(providerID string) []string {
	var revoked []string
	for sid, st := range m.sessions {
		if st.session.ProviderID == providerID {
			delete(m.byHash, st.tokenHash)
			delete(m.sessions, sid)
			revoked = append(revoked, sid)
		}
	}
	slices.Sort(revoked)
	return revoked
}

func (m *Manager) revokeByPeerLocked(key peerKey) []string {
	var revoked []string
	for sid, st := range m.sessions {
		if st.session.ProviderID == key.providerID && st.session.PermanentID == key.permanentID {
			delete(m.byHash, st.tokenHash)
			delete(m.sessions, sid)
			revoked = append(revoked, sid)
		}
	}
	slices.Sort(revoked)
	return revoked
}

func (m *Manager) revokeAndNotify(sid string) {
	m.mu.Lock()
	revoked := m.revokeSessionLocked(sid)
	cb := m.onSessionsRevoked
	m.mu.Unlock()
	if len(revoked) > 0 && cb != nil {
		cb(revoked)
	}
}

func (m *Manager) createMemberWithRetry(ctx context.Context, suggestion string) (Account, error) {
	for range maxCreateRetries {
		name, err := m.pickUniqueName(ctx, suggestion)
		if err != nil {
			return Account{}, err
		}
		acct, err := m.accounts.CreateNetworkMember(ctx, name)
		if err == nil {
			return acct, nil
		}
		if !errors.Is(err, ErrNameTaken) {
			return Account{}, err
		}
	}
	return Account{}, ErrNameTaken
}

func (m *Manager) pickUniqueName(ctx context.Context, suggestion string) (string, error) {
	base := sanitizeAccountName(suggestion)
	if base == "" {
		base = "member"
	}
	exists, err := m.accounts.NameExists(ctx, nameKey(base))
	if err != nil {
		return "", err
	}
	if !exists {
		return base, nil
	}
	for i := 2; i <= maxNameSuffixTries; i++ {
		suffix := fmt.Sprintf(" %d", i)
		trimmed := truncateRunes(base, maxNameLength-len(suffix))
		candidate := strings.TrimSpace(trimmed) + suffix
		taken, err := m.accounts.NameExists(ctx, nameKey(candidate))
		if err != nil {
			return "", err
		}
		if !taken {
			return candidate, nil
		}
	}
	return "", errors.New("could not find unique account name")
}

// nameKey matches internal/accounts.cleanName's lookup key normalization.
func nameKey(s string) string {
	return strings.ToLower(password.SameLetters(norm.NFC.String(strings.TrimSpace(s))))
}

func validateProviderID(id string) error {
	if len(id) == 0 || len(id) > maxProviderIDLen || !providerIDRe.MatchString(id) {
		return fmt.Errorf("%w: invalid provider ID", ErrInvalidProvider)
	}
	return nil
}

func validatePeerRef(peerRef string) error {
	if peerRef == "" || len(peerRef) > maxPeerRefLen || !utf8.ValidString(peerRef) || hasControlOrFormat(peerRef) {
		return ErrInvalidPeer
	}
	return nil
}

func normalizePeer(p PeerIdentity) (PeerIdentity, error) {
	if err := validateProviderID(p.ProviderID); err != nil {
		return PeerIdentity{}, err
	}
	if p.ViaSubnetRouter {
		return PeerIdentity{}, ErrInvalidPeer
	}
	switch p.Kind {
	case KindUser, KindDevice:
	case KindNameOnly:
		return PeerIdentity{}, ErrNameOnlyIdentity
	default:
		return PeerIdentity{}, ErrInvalidPeer
	}
	perm := strings.TrimSpace(p.PermanentID)
	if perm == "" || len(perm) > maxPermanentIDLen || !utf8.ValidString(perm) || !allPrintableNoCf(perm) || zeroIDRe.MatchString(perm) {
		return PeerIdentity{}, ErrInvalidPeer
	}
	cleanDisp := sanitizeText(p.DisplayName, maxNameLength)
	fullDisp := sanitizeText(p.DisplayName, maxPermanentIDLen)
	cleanAddr := sanitizeText(p.Address, maxPeerAddressLen)
	if p.Kind == KindUser {
		// Danger 3 (#49): an email address, display name, or mutable address never counts as a permanent user ID.
		if strings.ContainsAny(perm, "@\uff20\ufe6b") {
			return PeerIdentity{}, ErrInvalidPeer
		}
		permNFC := norm.NFC.String(perm)
		if fullDisp != "" && strings.EqualFold(permNFC, fullDisp) {
			return PeerIdentity{}, ErrInvalidPeer
		}
		if cleanAddr != "" && strings.EqualFold(permNFC, cleanAddr) {
			return PeerIdentity{}, ErrInvalidPeer
		}
	}
	realm, okRealm := cleanRealmValue(p.Realm)
	if !okRealm {
		return PeerIdentity{}, ErrRealmRequired
	}
	mustMatch := strings.TrimSpace(p.MustMatch)
	if mustMatch != "" && (len(mustMatch) > maxPermanentIDLen || !utf8.ValidString(mustMatch) || !allPrintableNoCf(mustMatch)) {
		return PeerIdentity{}, ErrInvalidPeer
	}
	return PeerIdentity{
		ProviderID:      p.ProviderID,
		Kind:            p.Kind,
		PermanentID:     perm,
		Realm:           realm,
		MustMatch:       mustMatch,
		DisplayName:     cleanDisp,
		Address:         cleanAddr,
		ViaSubnetRouter: false,
	}, nil
}

func cleanRealmValue(realm string) (string, bool) {
	r := strings.TrimSpace(realm)
	if r == "" || len(r) > maxPermanentIDLen || !utf8.ValidString(r) || !allPrintableNoCf(r) || zeroIDRe.MatchString(r) {
		return "", false
	}
	return r, true
}

func allPrintableNoCf(s string) bool {
	for _, r := range s {
		if !unicode.IsPrint(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

func collectAndStripHeader(h http.Header, target string) []string {
	if h == nil {
		return nil
	}
	var vals []string
	for k, v := range h {
		if strings.EqualFold(k, target) {
			vals = append(vals, v...)
			delete(h, k)
		}
	}
	return vals
}

func hasForwardingHeaders(h http.Header) bool {
	for k, v := range h {
		if len(v) == 0 {
			continue
		}
		for _, fwd := range forwardingHeaders {
			if strings.EqualFold(k, fwd) {
				return true
			}
		}
	}
	return false
}

func hasControlOrFormat(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

// sanitizeAccountName produces a name guaranteed to satisfy internal/accounts.cleanName:
// NFC normalized, valid UTF-8, printable runes only (collapsing spaces to ASCII space).
func sanitizeAccountName(s string) string {
	s = norm.NFC.String(strings.ToValidUTF8(s, ""))
	var b strings.Builder
	prevSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		if !unicode.IsPrint(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return truncateRunes(strings.TrimSpace(b.String()), maxNameLength)
}

func sanitizeText(s string, maxLen int) string {
	s = norm.NFC.String(strings.ToValidUTF8(s, ""))
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		b.WriteRune(r)
	}
	return truncateRunes(strings.TrimSpace(b.String()), maxLen)
}

func truncateRunes(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen])
}

func randomHexID(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
