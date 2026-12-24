// Package remoteaccess implements acasad's provider-agnostic remote-access
// state coordinator: per-provider capability & publication management, realm
// pinning and must_match identity guards (Danger 1 of #49), Danger 3 non-email
// permanent identity checks, non-reused publication IDs and WireGuard device
// numbers, and post-backup-restore device freeze until admin confirmation.
// See docs/architecture/remote-access.md and
// docs/design/2026-12-24-more-remote-access-providers.md.
package remoteaccess

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// FirstDeviceNumber is the lowest WireGuard/managed device number (1 is the server).
	FirstDeviceNumber uint32 = 2
	// MaxDeviceNumber bounds managed device numbers inside a /16 tunnel subnet.
	MaxDeviceNumber uint32 = 65534
	// MaxDevicesPerProvider bounds active + reserved managed WireGuard devices per provider.
	MaxDevicesPerProvider = 512
	// MaxPendingReservations bounds uncommitted AllocateDeviceNumber reservations per provider.
	MaxPendingReservations = 64
	// MaxPublicationsPerProvider bounds active publications per provider.
	MaxPublicationsPerProvider = 256

	maxFieldLen = 256
)

var (
	// ErrInvalidProvider is returned for malformed provider names or capabilities.
	ErrInvalidProvider = errors.New("invalid remote access provider")
	// ErrProviderNotFound is returned when a provider is not registered.
	ErrProviderNotFound = errors.New("remote access provider not registered")
	// ErrUnsupportedCapability is returned when an operation is not supported by the provider (e.g. widening reach).
	ErrUnsupportedCapability = errors.New("operation not supported by this remote access provider")
	// ErrRealmEmpty is returned when a provider reports an empty realm (counts as no identity).
	ErrRealmEmpty = errors.New("provider identity realm is empty")
	// ErrRealmChanged is returned when a provider reconnects with a different realm and needs admin confirmation.
	ErrRealmChanged = errors.New("provider network realm changed; admin confirmation required")
	// ErrMustMatchChanged is returned when a permanent subject arrives with a different must_match value (e.g. Headscale ID reuse).
	ErrMustMatchChanged = errors.New("identity must_match value changed; admin confirmation required")
	// ErrInvalidIdentity is returned for malformed, zero, email-like, or display-name subjects or must_match values.
	ErrInvalidIdentity = errors.New("invalid peer identity")
	// ErrRestoreFreezeActive is returned when managed devices are frozen after a backup restore until admin confirmation.
	ErrRestoreFreezeActive = errors.New("managed devices are frozen after restore until an admin confirms the list")
	// ErrRestoreFreezeNotActive is returned when ConfirmRestoredDevices is called outside a restore freeze.
	ErrRestoreFreezeNotActive = errors.New("managed devices are not currently frozen for restore confirmation")
	// ErrInvalidDevice is returned for malformed, unreserved, retired, or duplicate managed devices.
	ErrInvalidDevice = errors.New("invalid managed device")
	// ErrDeviceNotFound is returned when a managed device does not exist.
	ErrDeviceNotFound = errors.New("managed device not found")
	// ErrInvalidPublication is returned for malformed, duplicate, or non-existent publications.
	ErrInvalidPublication = errors.New("invalid publication")
	// ErrLimitReached is returned when device, reservation, or publication caps are exceeded.
	ErrLimitReached = errors.New("remote access resource limit reached")
	// ErrForbidden is returned when a non-admin attempts an admin-only action or a device lacks publication access.
	ErrForbidden = errors.New("authorization required")

	providerIDRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,30}[a-z0-9])?$`)
	pubNameRe    = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	appIDRe      = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	zeroDigitsRe = regexp.MustCompile(`^(?:0+|0[xX]0+|0{8}-0{4}-0{4}-0{4}-0{12})$`)
)

// Audience controls who can reach a publication.
type Audience string

const (
	// AudiencePrivate restricts reach to members of the private overlay network.
	AudiencePrivate Audience = "private_network"
	// AudienceInternet exposes the publication to the public internet (never provides sign-in identity).
	AudienceInternet Audience = "internet"
)

// Protocol is the transport protocol of a publication.
type Protocol string

const (
	// ProtocolHTTP proxies HTTP/HTTPS through acasad's gateway.
	ProtocolHTTP Protocol = "http"
	// ProtocolTCP proxies raw TCP (never provides sign-in identity).
	ProtocolTCP Protocol = "tcp"
)

// IdentityKind mirrors remote_access.v1alpha1.IdentityKind.
type IdentityKind string

const (
	// KindNone means the provider provides no peer identity.
	KindNone IdentityKind = "none"
	// KindNameOnly means the provider provides only an email/display name (never signs anyone in).
	KindNameOnly IdentityKind = "name_only"
	// KindDevice proves the calling device (e.g. WireGuard public key).
	KindDevice IdentityKind = "device"
	// KindUser proves a permanent user ID (e.g. Tailscale/Headscale/NetBird/Pangolin user ID).
	KindUser IdentityKind = "user"
)

// Capabilities mirrors remote_access.v1alpha1.GetCapabilitiesResponse.
type Capabilities struct {
	Provider         string       `json:"provider"`
	SharesSingleApps bool         `json:"shares_single_apps"`
	ProvidesHTTPS    bool         `json:"provides_https"`
	ManagesDevices   bool         `json:"manages_devices"`
	BestIdentity     IdentityKind `json:"best_identity"`
	Audiences        []Audience   `json:"audiences"`
	Protocols        []Protocol   `json:"protocols"`
	SettingsSchema   string       `json:"settings_schema,omitempty"`
}

// Publication tracks one published app or service on a provider.
type Publication struct {
	ID            string    `json:"id"`
	ProviderID    string    `json:"provider_id"`
	AppID         string    `json:"app_id"`
	Name          string    `json:"name"`
	Protocol      Protocol  `json:"protocol"`
	Port          uint32    `json:"port"`
	Audience      Audience  `json:"audience"`
	SharedOutside bool      `json:"shared_outside"`
	CreatedAt     time.Time `json:"created_at"`
}

// SupportsSignInIdentity reports whether requests arriving via this publication
// may ever carry a network sign-in identity (docs/design/2026-12-24-more-remote-access-providers.md:
// public internet publications and TCP publications NEVER sign anybody in).
func (p Publication) SupportsSignInIdentity() bool {
	return p.Audience == AudiencePrivate && p.Protocol == ProtocolHTTP
}

// ManagedDevice represents one WireGuard (or similar manages_devices provider)
// peer whose allowlist is owned by acasad.
type ManagedDevice struct {
	Subject        string    `json:"subject"`
	Number         uint32    `json:"number"`
	Label          string    `json:"label"`
	PublicationIDs []string  `json:"publication_ids"`
	CreatedAt      time.Time `json:"created_at"`
}

// RealmStatus summarizes the current realm trust posture of a provider.
type RealmStatus struct {
	TrustedRealm        string
	CurrentRealm        string
	RealmPendingConfirm bool
	RestoreFreezeActive bool
}

// ProviderSnapshot is the serializable state for one provider persisted by
// acasad across restarts and backup restores so trusted realms, must_match
// pins, retired IDs/numbers, and device allowlists never reset to TOFU.
type ProviderSnapshot struct {
	Caps                  Capabilities      `json:"caps"`
	TrustedRealm          string            `json:"trusted_realm"`
	CurrentRealm          string            `json:"current_realm"`
	RealmPendingConfirm   bool              `json:"realm_pending_confirm"`
	RestoreFreezeActive   bool              `json:"restore_freeze_active"`
	NextDeviceNumber      uint32            `json:"next_device_number"`
	RetiredDeviceNumbers  []uint32          `json:"retired_device_numbers"`
	Devices               []ManagedDevice   `json:"devices"`
	Publications          []Publication     `json:"publications"`
	RetiredPublicationIDs []string          `json:"retired_publication_ids"`
	PinnedMustMatch       map[string]string `json:"pinned_must_match"`
}

// AdminProof attests that a verified admin session/middleware authorized a
// sensitive remote-access mutation.
// Trust boundary: ONLY acasad's authenticated admin HTTP/gRPC middleware may
// call NewAdminProof after verifying the caller's admin session/role.
type AdminProof struct {
	adminID  string
	verified bool
}

// NewAdminProof creates a verified AdminProof bound to adminID.
func NewAdminProof(adminID string) (AdminProof, error) {
	if !isCleanValue(adminID) {
		return AdminProof{}, ErrForbidden
	}
	return AdminProof{adminID: adminID, verified: true}, nil
}

func (p AdminProof) ok() bool { return p.verified && p.adminID != "" }

type providerEntry struct {
	caps                  Capabilities
	trustedRealm          string
	currentRealm          string
	realmPendingConfirm   bool
	restoreFreezeActive   bool
	nextDeviceNumber      uint32
	reservedDeviceNumbers map[uint32]bool
	retiredDeviceNumbers  map[uint32]bool
	devices               map[string]*ManagedDevice // subject -> device
	publications          map[string]*Publication   // pubID -> pub
	retiredPublicationIDs map[string]bool
	pinnedMustMatch       map[string]string // subject -> must_match (carried across confirmed realm migrations)
}

// Manager coordinates remote-access providers, realm pinning, must_match checks,
// publications, and WireGuard managed-device allowlists inside acasad.
type Manager struct {
	mu        sync.RWMutex
	now       func() time.Time
	providers map[string]*providerEntry
}

// NewManager creates a Manager. If now is nil, time.Now is used.
func NewManager(now func() time.Time) *Manager {
	if now == nil {
		now = time.Now
	}
	return &Manager{
		now:       now,
		providers: make(map[string]*providerEntry),
	}
}

// RegisterProvider registers a provider plugin with its immutable Capabilities.
func (m *Manager) RegisterProvider(caps Capabilities) error {
	cleanCaps, err := validateAndCleanCapabilities(caps)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.providers[cleanCaps.Provider]; exists {
		return fmt.Errorf("%w: provider %q already registered", ErrInvalidProvider, cleanCaps.Provider)
	}
	m.providers[cleanCaps.Provider] = newProviderEntry(cleanCaps)
	return nil
}

// RestoreProvider hydrates a provider from persisted state before ObserveRealm
// runs (preventing restart TOFU). When freezeRestoredDevices is true and the
// provider manages devices, RestoreFreezeActive is set atomically under the
// lock before devices are loaded so EffectiveDevices returns empty until an
// admin confirms the list.
func (m *Manager) RestoreProvider(snap ProviderSnapshot, freezeRestoredDevices bool) error {
	cleanCaps, err := validateAndCleanCapabilities(snap.Caps)
	if err != nil {
		return err
	}
	if snap.TrustedRealm != "" && !isCleanValue(snap.TrustedRealm) {
		return ErrRealmEmpty
	}
	if snap.CurrentRealm != "" && !isCleanValue(snap.CurrentRealm) {
		return ErrRealmEmpty
	}
	if len(snap.Publications) > MaxPublicationsPerProvider || len(snap.Devices) > MaxDevicesPerProvider {
		return ErrLimitReached
	}

	pe := newProviderEntry(cleanCaps)
	pe.trustedRealm = snap.TrustedRealm
	pe.currentRealm = snap.CurrentRealm
	pe.realmPendingConfirm = snap.RealmPendingConfirm
	if cleanCaps.ManagesDevices {
		pe.restoreFreezeActive = snap.RestoreFreezeActive || freezeRestoredDevices
	}
	if snap.NextDeviceNumber >= FirstDeviceNumber {
		pe.nextDeviceNumber = snap.NextDeviceNumber
	}
	for _, n := range snap.RetiredDeviceNumbers {
		pe.retiredDeviceNumbers[n] = true
		if n >= pe.nextDeviceNumber && n < MaxDeviceNumber+1 {
			pe.nextDeviceNumber = n + 1
		}
	}
	for _, pid := range snap.RetiredPublicationIDs {
		if pid != "" {
			pe.retiredPublicationIDs[pid] = true
		}
	}
	seenNames := make(map[string]bool, len(snap.Publications))
	for _, p := range snap.Publications {
		if p.ID == "" || p.ProviderID != cleanCaps.Provider || pe.retiredPublicationIDs[p.ID] || pe.publications[p.ID] != nil || seenNames[p.Name] {
			return ErrInvalidPublication
		}
		seenNames[p.Name] = true
		pubCopy := p
		pe.publications[p.ID] = &pubCopy
	}
	seenNum := make(map[uint32]bool, len(snap.Devices))
	for _, d := range snap.Devices {
		if !cleanCaps.ManagesDevices {
			return ErrUnsupportedCapability
		}
		if err := validateSubject(KindDevice, d.Subject, ""); err != nil || !isCleanValue(d.Label) || d.Number < FirstDeviceNumber || d.Number > MaxDeviceNumber {
			return ErrInvalidDevice
		}
		if pe.devices[d.Subject] != nil || seenNum[d.Number] || pe.retiredDeviceNumbers[d.Number] {
			return ErrInvalidDevice
		}
		seenNum[d.Number] = true
		for _, pid := range d.PublicationIDs {
			pub, ok := pe.publications[pid]
			if !ok || pub.Audience != AudiencePrivate {
				return ErrInvalidPublication
			}
		}
		devCopy := cloneDevice(d)
		slices.Sort(devCopy.PublicationIDs)
		pe.devices[d.Subject] = &devCopy
		if d.Number >= pe.nextDeviceNumber && d.Number <= MaxDeviceNumber {
			pe.nextDeviceNumber = d.Number + 1
		}
	}
	for subj, mm := range snap.PinnedMustMatch {
		if !isCleanValue(subj) || isZeroSubject(subj) || !isCleanValue(mm) {
			return ErrInvalidIdentity
		}
		pe.pinnedMustMatch[subj] = mm
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.providers[cleanCaps.Provider]; exists {
		return fmt.Errorf("%w: provider %q already registered", ErrInvalidProvider, cleanCaps.Provider)
	}
	m.providers[cleanCaps.Provider] = pe
	return nil
}

// SnapshotProvider returns a deterministic, deep-copied ProviderSnapshot for persistence.
func (m *Manager) SnapshotProvider(providerID string) (ProviderSnapshot, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	pe, ok := m.providers[providerID]
	if !ok {
		return ProviderSnapshot{}, ErrProviderNotFound
	}
	capsCopy := pe.caps
	capsCopy.Audiences = slices.Clone(pe.caps.Audiences)
	capsCopy.Protocols = slices.Clone(pe.caps.Protocols)

	retiredNums := make([]uint32, 0, len(pe.retiredDeviceNumbers))
	for n := range pe.retiredDeviceNumbers {
		retiredNums = append(retiredNums, n)
	}
	slices.Sort(retiredNums)

	devs := make([]ManagedDevice, 0, len(pe.devices))
	for _, d := range pe.devices {
		devs = append(devs, cloneDevice(*d))
	}
	slices.SortFunc(devs, compareDevices)

	pubs := make([]Publication, 0, len(pe.publications))
	for _, p := range pe.publications {
		pubs = append(pubs, *p)
	}
	slices.SortFunc(pubs, func(a, b Publication) int { return strings.Compare(a.ID, b.ID) })

	retiredPubs := make([]string, 0, len(pe.retiredPublicationIDs))
	for pid := range pe.retiredPublicationIDs {
		retiredPubs = append(retiredPubs, pid)
	}
	slices.Sort(retiredPubs)

	pins := make(map[string]string, len(pe.pinnedMustMatch))
	for k, v := range pe.pinnedMustMatch {
		pins[k] = v
	}

	return ProviderSnapshot{
		Caps:                  capsCopy,
		TrustedRealm:          pe.trustedRealm,
		CurrentRealm:          pe.currentRealm,
		RealmPendingConfirm:   pe.realmPendingConfirm,
		RestoreFreezeActive:   pe.restoreFreezeActive,
		NextDeviceNumber:      pe.nextDeviceNumber,
		RetiredDeviceNumbers:  retiredNums,
		Devices:               devs,
		Publications:          pubs,
		RetiredPublicationIDs: retiredPubs,
		PinnedMustMatch:       pins,
	}, nil
}

// Providers returns the sorted list of registered provider IDs.
func (m *Manager) Providers() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]string, 0, len(m.providers))
	for id := range m.providers {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// Publications returns all active publications for providerID sorted by ID.
func (m *Manager) Publications(providerID string) ([]Publication, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	pe, ok := m.providers[providerID]
	if !ok {
		return nil, ErrProviderNotFound
	}
	out := make([]Publication, 0, len(pe.publications))
	for _, p := range pe.publications {
		out = append(out, *p)
	}
	slices.SortFunc(out, func(a, b Publication) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// RealmStatus returns the current realm and restore-freeze posture for providerID.
func (m *Manager) RealmStatus(providerID string) (RealmStatus, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	pe, ok := m.providers[providerID]
	if !ok {
		return RealmStatus{}, ErrProviderNotFound
	}
	return RealmStatus{
		TrustedRealm:        pe.trustedRealm,
		CurrentRealm:        pe.currentRealm,
		RealmPendingConfirm: pe.realmPendingConfirm,
		RestoreFreezeActive: pe.restoreFreezeActive,
	}, nil
}

// ObserveRealm updates the realm reported by WatchStatus for providerID.
// If the provider reports an empty/invalid realm, currentRealm is cleared and
// (if a trustedRealm existed) realmPendingConfirm becomes sticky-true before
// returning ErrRealmEmpty. Once a different realm is observed,
// realmPendingConfirm stays true until an admin explicitly calls ConfirmRealm.
func (m *Manager) ObserveRealm(providerID, realm string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	pe, ok := m.providers[providerID]
	if !ok {
		return ErrProviderNotFound
	}
	if !isCleanValue(realm) || isZeroSubject(realm) {
		pe.currentRealm = ""
		if pe.trustedRealm != "" {
			pe.realmPendingConfirm = true
		}
		return ErrRealmEmpty
	}
	pe.currentRealm = realm
	if pe.trustedRealm == "" {
		pe.trustedRealm = realm
		pe.realmPendingConfirm = false
		return nil
	}
	if realm != pe.trustedRealm {
		pe.realmPendingConfirm = true
	}
	return nil
}

// ConfirmRealm lets a verified admin accept a changed realm (e.g. after a
// confirmed control-server migration). Existing must_match pins are preserved
// across the confirmed realm transition so ID-reuse checks remain active.
func (m *Manager) ConfirmRealm(proof AdminProof, providerID, expectedNewRealm string) error {
	if !proof.ok() {
		return ErrForbidden
	}
	if !isCleanValue(expectedNewRealm) || isZeroSubject(expectedNewRealm) {
		return ErrRealmEmpty
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	pe, ok := m.providers[providerID]
	if !ok {
		return ErrProviderNotFound
	}
	if pe.currentRealm != expectedNewRealm {
		return ErrRealmChanged
	}
	pe.trustedRealm = expectedNewRealm
	pe.realmPendingConfirm = false
	return nil
}

// PinIdentityMustMatch records a non-empty must_match value (e.g. Headscale
// login name) for subject on an actively trusted, non-pending realm.
func (m *Manager) PinIdentityMustMatch(proof AdminProof, providerID, realm string, kind IdentityKind, subject, mustMatch string) error {
	if !proof.ok() {
		return ErrForbidden
	}
	if !isCleanValue(realm) || isZeroSubject(realm) {
		return ErrRealmEmpty
	}
	if err := validateSubject(kind, subject, ""); err != nil {
		return err
	}
	if !isCleanValue(mustMatch) {
		return fmt.Errorf("%w: must_match must be non-empty", ErrInvalidIdentity)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	pe, ok := m.providers[providerID]
	if !ok {
		return ErrProviderNotFound
	}
	if pe.trustedRealm == "" || pe.realmPendingConfirm || realm != pe.trustedRealm {
		return ErrRealmChanged
	}
	pe.pinnedMustMatch[subject] = mustMatch
	return nil
}

// CheckPeerIdentity enforces Danger 1 (realm & must_match), Danger 3 (permanent
// non-email/non-display-name identity kind), publication reach (private HTTP
// only; fails closed on empty publicationID), and WireGuard managed-device
// allowlists and post-restore freeze.
func (m *Manager) CheckPeerIdentity(providerID, publicationID, realm string, kind IdentityKind, subject, mustMatch, displayName string) error {
	if publicationID == "" {
		return fmt.Errorf("%w: publication ID is required", ErrInvalidPublication)
	}
	return m.checkIdentity(providerID, publicationID, false, realm, kind, subject, mustMatch, displayName)
}

// CheckMainEndpointIdentity checks a peer identity arriving at acasa's main
// endpoint (which has no per-app publication ID). Enforces that the provider
// supports private HTTP, plus all realm, Danger 3, must_match, and
// managed-device freeze/membership checks.
func (m *Manager) CheckMainEndpointIdentity(providerID, realm string, kind IdentityKind, subject, mustMatch, displayName string) error {
	return m.checkIdentity(providerID, "", true, realm, kind, subject, mustMatch, displayName)
}

func (m *Manager) checkIdentity(providerID, publicationID string, mainEndpoint bool, realm string, kind IdentityKind, subject, mustMatch, displayName string) error {
	if !isCleanValue(realm) || isZeroSubject(realm) {
		return ErrRealmEmpty
	}
	if kind != KindUser && kind != KindDevice {
		return fmt.Errorf("%w: identity kind %q cannot sign in", ErrUnsupportedCapability, kind)
	}
	if err := validateSubject(kind, subject, displayName); err != nil {
		return err
	}
	if mustMatch != "" && !isCleanValue(mustMatch) {
		return fmt.Errorf("%w: invalid must_match", ErrInvalidIdentity)
	}

	m.mu.RLock()
	defer m.mu.RUnlock()
	pe, ok := m.providers[providerID]
	if !ok {
		return ErrProviderNotFound
	}
	if pe.caps.BestIdentity != KindUser && pe.caps.BestIdentity != KindDevice {
		return fmt.Errorf("%w: provider %s does not provide sign-in identities", ErrUnsupportedCapability, providerID)
	}
	if mainEndpoint {
		if !slices.Contains(pe.caps.Audiences, AudiencePrivate) || !slices.Contains(pe.caps.Protocols, ProtocolHTTP) {
			return fmt.Errorf("%w: provider %s cannot serve private HTTP main endpoint", ErrUnsupportedCapability, providerID)
		}
	} else {
		pub, exists := pe.publications[publicationID]
		if !exists {
			return ErrInvalidPublication
		}
		if !pub.SupportsSignInIdentity() {
			return ErrUnsupportedCapability
		}
	}
	if pe.trustedRealm == "" || pe.realmPendingConfirm || realm != pe.trustedRealm {
		return ErrRealmChanged
	}
	if pe.caps.ManagesDevices {
		if kind != KindDevice {
			return fmt.Errorf("%w: managed-device provider requires device identity", ErrUnsupportedCapability)
		}
		if pe.restoreFreezeActive {
			return ErrRestoreFreezeActive
		}
		dev, exists := pe.devices[subject]
		if !exists {
			return ErrDeviceNotFound
		}
		if !mainEndpoint && !slices.Contains(dev.PublicationIDs, publicationID) {
			return fmt.Errorf("%w: device %q is not allowed on publication %q", ErrForbidden, subject, publicationID)
		}
	}
	if pinned, hasPin := pe.pinnedMustMatch[subject]; hasPin {
		if mustMatch != pinned {
			return ErrMustMatchChanged
		}
	}
	return nil
}

// Publish records a new single-app publication with a fresh, never-reused ID
// while enforcing the provider's declared capabilities (never widening reach).
func (m *Manager) Publish(proof AdminProof, providerID, appID, name string, protocol Protocol, port uint32, audience Audience, sharedOutside bool) (Publication, error) {
	if !proof.ok() {
		return Publication{}, ErrForbidden
	}
	if len(appID) < 2 || len(appID) > 48 || !appIDRe.MatchString(appID) {
		return Publication{}, fmt.Errorf("%w: invalid app id %q", ErrInvalidPublication, appID)
	}
	if !pubNameRe.MatchString(name) {
		return Publication{}, fmt.Errorf("%w: invalid publication name %q", ErrInvalidPublication, name)
	}
	if port > 65535 {
		return Publication{}, fmt.Errorf("%w: port %d out of range", ErrInvalidPublication, port)
	}
	if audience == AudienceInternet && !sharedOutside {
		return Publication{}, fmt.Errorf("%w: internet publications are always shared outside the household", ErrInvalidPublication)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	pe, ok := m.providers[providerID]
	if !ok {
		return Publication{}, ErrProviderNotFound
	}
	if !pe.caps.SharesSingleApps {
		return Publication{}, fmt.Errorf("%w: provider %s does not support single-app publishing", ErrUnsupportedCapability, providerID)
	}
	if !slices.Contains(pe.caps.Audiences, audience) {
		return Publication{}, fmt.Errorf("%w: audience %s not supported by %s", ErrUnsupportedCapability, audience, providerID)
	}
	if !slices.Contains(pe.caps.Protocols, protocol) {
		return Publication{}, fmt.Errorf("%w: protocol %s not supported by %s", ErrUnsupportedCapability, protocol, providerID)
	}
	if len(pe.publications) >= MaxPublicationsPerProvider {
		return Publication{}, ErrLimitReached
	}
	for _, existing := range pe.publications {
		if existing.Name == name {
			return Publication{}, fmt.Errorf("%w: duplicate publication name %q", ErrInvalidPublication, name)
		}
		if protocol == ProtocolTCP && port > 0 && existing.Protocol == ProtocolTCP && existing.Port == port {
			return Publication{}, fmt.Errorf("%w: duplicate TCP port %d", ErrInvalidPublication, port)
		}
	}

	var pubID string
	for range 8 {
		buf := make([]byte, 12)
		if _, err := rand.Read(buf); err != nil {
			return Publication{}, err
		}
		cand := "pub-" + hex.EncodeToString(buf)
		if !pe.retiredPublicationIDs[cand] && pe.publications[cand] == nil {
			pubID = cand
			break
		}
	}
	if pubID == "" {
		return Publication{}, errors.New("failed to allocate unique publication ID")
	}

	pub := Publication{
		ID:            pubID,
		ProviderID:    providerID,
		AppID:         appID,
		Name:          name,
		Protocol:      protocol,
		Port:          port,
		Audience:      audience,
		SharedOutside: sharedOutside,
		CreatedAt:     m.now().UTC(),
	}
	pe.publications[pubID] = &pub
	return pub, nil
}

// Unpublish deletes a publication, permanently retires its ID, and removes it
// from every managed device's publication allowlist.
func (m *Manager) Unpublish(proof AdminProof, providerID, pubID string) error {
	if !proof.ok() {
		return ErrForbidden
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	pe, ok := m.providers[providerID]
	if !ok {
		return ErrProviderNotFound
	}
	if _, exists := pe.publications[pubID]; !exists {
		return ErrInvalidPublication
	}
	delete(pe.publications, pubID)
	pe.retiredPublicationIDs[pubID] = true
	for _, dev := range pe.devices {
		dev.PublicationIDs = slices.DeleteFunc(dev.PublicationIDs, func(id string) bool { return id == pubID })
	}
	return nil
}

// AllocateDeviceNumber reserves the next strictly monotonic, never-reused
// device number (in FirstDeviceNumber..MaxDeviceNumber) for a manages_devices
// provider (e.g. WireGuard). The returned number must be committed via AddDevice.
func (m *Manager) AllocateDeviceNumber(proof AdminProof, providerID string) (uint32, error) {
	if !proof.ok() {
		return 0, ErrForbidden
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	pe, ok := m.providers[providerID]
	if !ok {
		return 0, ErrProviderNotFound
	}
	if !pe.caps.ManagesDevices {
		return 0, fmt.Errorf("%w: provider %s does not manage devices", ErrUnsupportedCapability, providerID)
	}
	if pe.restoreFreezeActive {
		return 0, ErrRestoreFreezeActive
	}
	if len(pe.devices)+len(pe.reservedDeviceNumbers) >= MaxDevicesPerProvider || len(pe.reservedDeviceNumbers) >= MaxPendingReservations {
		return 0, ErrLimitReached
	}
	for pe.nextDeviceNumber <= MaxDeviceNumber && (pe.retiredDeviceNumbers[pe.nextDeviceNumber] || pe.reservedDeviceNumbers[pe.nextDeviceNumber] || deviceNumberUsedLocked(pe, pe.nextDeviceNumber)) {
		pe.nextDeviceNumber++
	}
	if pe.nextDeviceNumber > MaxDeviceNumber {
		return 0, ErrLimitReached
	}
	num := pe.nextDeviceNumber
	pe.reservedDeviceNumbers[num] = true
	pe.nextDeviceNumber++
	return num, nil
}

// AddDevice commits a WireGuard device created via MakeDevice(number).
// Requires number to have been reserved by AllocateDeviceNumber (rejecting
// unallocated or previously retired numbers), starts with zero publications,
// and does not link to any user account automatically.
func (m *Manager) AddDevice(proof AdminProof, providerID, subject string, number uint32, label string) (ManagedDevice, error) {
	if !proof.ok() {
		return ManagedDevice{}, ErrForbidden
	}
	if err := validateSubject(KindDevice, subject, ""); err != nil || !isCleanValue(label) || number < FirstDeviceNumber || number > MaxDeviceNumber {
		return ManagedDevice{}, ErrInvalidDevice
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	pe, ok := m.providers[providerID]
	if !ok {
		return ManagedDevice{}, ErrProviderNotFound
	}
	if !pe.caps.ManagesDevices {
		return ManagedDevice{}, fmt.Errorf("%w: provider %s does not manage devices", ErrUnsupportedCapability, providerID)
	}
	if pe.restoreFreezeActive {
		return ManagedDevice{}, ErrRestoreFreezeActive
	}
	if len(pe.devices) >= MaxDevicesPerProvider {
		return ManagedDevice{}, ErrLimitReached
	}
	if _, dup := pe.devices[subject]; dup {
		return ManagedDevice{}, fmt.Errorf("%w: duplicate subject", ErrInvalidDevice)
	}
	if !pe.reservedDeviceNumbers[number] || pe.retiredDeviceNumbers[number] || deviceNumberUsedLocked(pe, number) {
		return ManagedDevice{}, fmt.Errorf("%w: device number %d is not a fresh reservation", ErrInvalidDevice, number)
	}
	delete(pe.reservedDeviceNumbers, number)

	dev := &ManagedDevice{
		Subject:        subject,
		Number:         number,
		Label:          label,
		PublicationIDs: nil,
		CreatedAt:      m.now().UTC(),
	}
	pe.devices[subject] = dev
	return cloneDevice(*dev), nil
}

// SetDevicePublications replaces the private-publication allowlist for one managed device.
func (m *Manager) SetDevicePublications(proof AdminProof, providerID, subject string, publicationIDs []string) error {
	if !proof.ok() {
		return ErrForbidden
	}
	if len(publicationIDs) > MaxPublicationsPerProvider {
		return ErrLimitReached
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	pe, ok := m.providers[providerID]
	if !ok {
		return ErrProviderNotFound
	}
	if !pe.caps.ManagesDevices {
		return fmt.Errorf("%w: provider %s does not manage devices", ErrUnsupportedCapability, providerID)
	}
	if pe.restoreFreezeActive {
		return ErrRestoreFreezeActive
	}
	dev, ok := pe.devices[subject]
	if !ok {
		return ErrDeviceNotFound
	}
	seen := make(map[string]bool, len(publicationIDs))
	clean := make([]string, 0, len(publicationIDs))
	for _, pid := range publicationIDs {
		pub, exists := pe.publications[pid]
		if !exists {
			return fmt.Errorf("%w: unknown publication %q", ErrInvalidPublication, pid)
		}
		if pub.Audience != AudiencePrivate {
			return fmt.Errorf("%w: publication %q is not private", ErrUnsupportedCapability, pid)
		}
		if !seen[pid] {
			seen[pid] = true
			clean = append(clean, pid)
		}
	}
	slices.Sort(clean)
	dev.PublicationIDs = clean
	return nil
}

// RemoveDevice removes a managed device, permanently retires its device number,
// and cleans up any pinned must_match entry for its subject.
func (m *Manager) RemoveDevice(proof AdminProof, providerID, subject string) error {
	if !proof.ok() {
		return ErrForbidden
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	pe, ok := m.providers[providerID]
	if !ok {
		return ErrProviderNotFound
	}
	if !pe.caps.ManagesDevices {
		return fmt.Errorf("%w: provider %s does not manage devices", ErrUnsupportedCapability, providerID)
	}
	dev, ok := pe.devices[subject]
	if !ok {
		return ErrDeviceNotFound
	}
	pe.retiredDeviceNumbers[dev.Number] = true
	delete(pe.devices, subject)
	delete(pe.pinnedMustMatch, subject)
	return nil
}

// MarkRestoredFromBackup freezes managed devices for providerID (docs/design/2026-12-24-more-remote-access-providers.md:
// "After a backup is restored, removed devices would come back, so nobody is let
// in until an admin has confirmed the list"). While frozen, EffectiveDevices
// returns an empty slice and CheckPeerIdentity fails closed.
func (m *Manager) MarkRestoredFromBackup(proof AdminProof, providerID string) error {
	if !proof.ok() {
		return ErrForbidden
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	pe, ok := m.providers[providerID]
	if !ok {
		return ErrProviderNotFound
	}
	if !pe.caps.ManagesDevices {
		return ErrUnsupportedCapability
	}
	pe.restoreFreezeActive = true
	return nil
}

// ConfirmRestoredDevices lets a verified admin confirm the surviving devices
// while a restore freeze is active. Every subject in approvedSubjects MUST
// exist in the restored device set (preventing typo mass-deletion) with no
// duplicates. Any restored device NOT in approvedSubjects is permanently
// removed (number retired, pin cleared) and returned in sorted order so the
// caller can unlink their user accounts and drop active sessions.
func (m *Manager) ConfirmRestoredDevices(proof AdminProof, providerID string, approvedSubjects []string) ([]string, error) {
	if !proof.ok() {
		return nil, ErrForbidden
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	pe, ok := m.providers[providerID]
	if !ok {
		return nil, ErrProviderNotFound
	}
	if !pe.caps.ManagesDevices {
		return nil, ErrUnsupportedCapability
	}
	if !pe.restoreFreezeActive {
		return nil, ErrRestoreFreezeNotActive
	}
	if len(approvedSubjects) > len(pe.devices) {
		return nil, ErrInvalidDevice
	}
	approved := make(map[string]bool, len(approvedSubjects))
	for _, s := range approvedSubjects {
		if _, exists := pe.devices[s]; !exists {
			return nil, fmt.Errorf("%w: unknown device subject %q", ErrDeviceNotFound, s)
		}
		if approved[s] {
			return nil, fmt.Errorf("%w: duplicate approved subject %q", ErrInvalidDevice, s)
		}
		approved[s] = true
	}
	var removed []string
	for subj, dev := range pe.devices {
		if !approved[subj] {
			pe.retiredDeviceNumbers[dev.Number] = true
			delete(pe.devices, subj)
			delete(pe.pinnedMustMatch, subj)
			removed = append(removed, subj)
		}
	}
	slices.Sort(removed)
	pe.restoreFreezeActive = false
	return removed, nil
}

// EffectiveDevices returns the deterministic device allowlist to send to
// SetDevices. While a post-restore freeze is active, returns an empty slice so
// nobody is admitted until an admin confirms the list.
func (m *Manager) EffectiveDevices(providerID string) ([]ManagedDevice, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	pe, ok := m.providers[providerID]
	if !ok {
		return nil, ErrProviderNotFound
	}
	if !pe.caps.ManagesDevices {
		return nil, ErrUnsupportedCapability
	}
	if pe.restoreFreezeActive {
		return []ManagedDevice{}, nil
	}
	out := make([]ManagedDevice, 0, len(pe.devices))
	for _, d := range pe.devices {
		out = append(out, cloneDevice(*d))
	}
	slices.SortFunc(out, compareDevices)
	return out, nil
}

func newProviderEntry(caps Capabilities) *providerEntry {
	return &providerEntry{
		caps:                  caps,
		nextDeviceNumber:      FirstDeviceNumber,
		reservedDeviceNumbers: make(map[uint32]bool),
		retiredDeviceNumbers:  make(map[uint32]bool),
		devices:               make(map[string]*ManagedDevice),
		publications:          make(map[string]*Publication),
		retiredPublicationIDs: make(map[string]bool),
		pinnedMustMatch:       make(map[string]string),
	}
}

func validateAndCleanCapabilities(caps Capabilities) (Capabilities, error) {
	if !providerIDRe.MatchString(caps.Provider) {
		return Capabilities{}, fmt.Errorf("%w: invalid provider name %q", ErrInvalidProvider, caps.Provider)
	}
	if len(caps.Audiences) == 0 || len(caps.Protocols) == 0 {
		return Capabilities{}, fmt.Errorf("%w: audiences and protocols are required", ErrInvalidProvider)
	}
	if caps.BestIdentity == "" {
		caps.BestIdentity = KindNone
	}
	switch caps.BestIdentity {
	case KindNone, KindNameOnly, KindDevice, KindUser:
	default:
		return Capabilities{}, fmt.Errorf("%w: unknown best_identity %q", ErrInvalidProvider, caps.BestIdentity)
	}
	seenAud := make(map[Audience]bool, len(caps.Audiences))
	cleanAud := make([]Audience, 0, len(caps.Audiences))
	for _, a := range caps.Audiences {
		if a != AudiencePrivate && a != AudienceInternet {
			return Capabilities{}, fmt.Errorf("%w: unknown audience %q", ErrInvalidProvider, a)
		}
		if !seenAud[a] {
			seenAud[a] = true
			cleanAud = append(cleanAud, a)
		}
	}
	seenProto := make(map[Protocol]bool, len(caps.Protocols))
	cleanProto := make([]Protocol, 0, len(caps.Protocols))
	for _, p := range caps.Protocols {
		if p != ProtocolHTTP && p != ProtocolTCP {
			return Capabilities{}, fmt.Errorf("%w: unknown protocol %q", ErrInvalidProvider, p)
		}
		if !seenProto[p] {
			seenProto[p] = true
			cleanProto = append(cleanProto, p)
		}
	}
	caps.Audiences = cleanAud
	caps.Protocols = cleanProto
	return caps, nil
}

func validateSubject(kind IdentityKind, subject, displayName string) error {
	if !isCleanValue(subject) || isZeroSubject(subject) {
		return fmt.Errorf("%w: empty or zero subject", ErrInvalidIdentity)
	}
	if kind == KindUser {
		if strings.ContainsAny(subject, "@\uff20") {
			return fmt.Errorf("%w: email address cannot be used as permanent user subject", ErrInvalidIdentity)
		}
		if displayName != "" && strings.EqualFold(subject, strings.TrimSpace(displayName)) {
			return fmt.Errorf("%w: display name cannot be used as permanent user subject", ErrInvalidIdentity)
		}
	}
	return nil
}

func isZeroSubject(s string) bool {
	return zeroDigitsRe.MatchString(s)
}

func deviceNumberUsedLocked(pe *providerEntry, num uint32) bool {
	for _, d := range pe.devices {
		if d.Number == num {
			return true
		}
	}
	return false
}

func compareDevices(a, b ManagedDevice) int {
	if a.Number < b.Number {
		return -1
	}
	if a.Number > b.Number {
		return 1
	}
	return strings.Compare(a.Subject, b.Subject)
}

func cloneDevice(d ManagedDevice) ManagedDevice {
	d.PublicationIDs = slices.Clone(d.PublicationIDs)
	return d
}

func isCleanValue(s string) bool {
	if s == "" || len(s) > maxFieldLen || s != strings.TrimSpace(s) || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}
