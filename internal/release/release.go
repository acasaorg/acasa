// Package release verifies acasa's two-tier Ed25519 release signing trust
// chain (offline root key -> short-lived release key -> release manifest),
// fail-closed offline-signed key revocations and bad-version withdrawals,
// channel promotion rules (edge, beta, 7-day stable), build commit provenance,
// and streaming release archive checksums.
//
// Verification runs in the old version before self-update step 2 (never in
// acasa-updater), and this package never embeds or touches real private keys.
// See docs/architecture/releases.md, docs/design/2026-12-24-release-trust.md,
// and docs/design/2026-12-24-self-update.md.
package release

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	delegationDomain = "acasa-release-delegation-v1\n"
	revocationDomain = "acasa-release-revocations-v1\n"
	manifestDomain   = "acasa-release-manifest-v1\n"

	// MaxDelegationValidity caps how long a delegated short-lived release key
	// may remain valid (90 days).
	MaxDelegationValidity = 90 * 24 * time.Hour

	// DefaultMaxManifestValidity caps how long a release manifest remains fresh (30 days).
	DefaultMaxManifestValidity = 30 * 24 * time.Hour

	// MaxAllowedManifestValidity is the hard ceiling on caller-configured manifest validity.
	MaxAllowedManifestValidity = 30 * 24 * time.Hour

	// DefaultMaxRevocationValidity keeps revocation lists short-lived (48 hours)
	// so compromised keys or bad versions cannot be hidden by replaying old lists.
	DefaultMaxRevocationValidity = 48 * time.Hour

	// MaxAllowedRevocationValidity is the hard ceiling on revocation list validity (7 days).
	MaxAllowedRevocationValidity = 7 * 24 * time.Hour

	// StablePromotionDelay is the required 7-day soak time in beta before a
	// non-security release may promote to stable.
	StablePromotionDelay = 7 * 24 * time.Hour

	maxEnvelopeBytes = 1 << 20   // 1 MiB
	maxArtifactBytes = 500 << 20 // matches 500 MB release archive limit in self-update design
	maxJSONDepth     = 8
	maxKeysPerObject = 64
	maxVersionLen    = 64
	maxReasonLen     = 256
	clockSkewGrace   = 5 * time.Minute
	minReleaseYear   = 2026
)

var (
	// ErrUntrustedKey is returned when a signing key ID is unknown or invalid.
	ErrUntrustedKey = errors.New("untrusted release signing key")
	// ErrInvalidSignature is returned when an Ed25519 signature check fails.
	ErrInvalidSignature = errors.New("release signature verification failed")
	// ErrExpired is returned when a delegation, revocation list, or manifest is outside its validity window.
	ErrExpired = errors.New("signed release document is outside its validity window")
	// ErrRollback is returned when a document sequence number goes backwards or SemVer downgrades.
	ErrRollback = errors.New("signed release sequence or version rolled back")
	// ErrRevocationsRequired is returned when a fresh offline-signed revocation list is missing.
	ErrRevocationsRequired = errors.New("fresh offline-signed revocation list is required")
	// ErrKeyRevoked is returned when the release key has been revoked by the offline root key.
	ErrKeyRevoked = errors.New("release signing key has been revoked")
	// ErrVersionWithdrawn is returned when a release version has been withdrawn as bad.
	ErrVersionWithdrawn = errors.New("release version has been withdrawn")
	// ErrChannelNotAllowed is returned when ExpectedChannel is missing/mismatched or not delegated.
	ErrChannelNotAllowed = errors.New("release channel is not allowed or does not match expected channel")
	// ErrPromotionPolicy is returned when a stable release does not meet the 7-day beta promotion rule.
	ErrPromotionPolicy = errors.New("stable release does not meet 7-day beta promotion rule")
	// ErrInvalidDocument is returned for malformed manifests, delegations, revocations, or envelopes.
	ErrInvalidDocument = errors.New("invalid release document")
	// ErrDuplicateJSONKey is returned when JSON contains duplicate keys.
	ErrDuplicateJSONKey = errors.New("duplicate JSON key in release document")
	// ErrArtifactMismatch is returned when a release archive fails size or SHA-256 verification.
	ErrArtifactMismatch = errors.New("release artifact checksum or size mismatch")
	// ErrArtifactNotFound is returned when the requested archive/arch is absent from the manifest.
	ErrArtifactNotFound = errors.New("release artifact not found in manifest")

	keyIDRe     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	jsonKeyRe   = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	sigHexRe    = regexp.MustCompile(`^[0-9a-f]{128}$`)
	pubKeyHexRe = regexp.MustCompile(`^[0-9a-f]{64}$`)
	sha256HexRe = regexp.MustCompile(`^[0-9a-f]{64}$`)
	commitSHARe = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// Forward-compatible release archive naming (does not freeze internal binary/unit list).
	archiveNameRe = regexp.MustCompile(`^acasa-[0-9A-Za-z.+-]{1,64}-linux-(amd64|arm64)\.tar\.(gz|zst)$`)
	semverRe      = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)(?:\.(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*))*)?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)

	zeroCommitSHA = strings.Repeat("0", 40)
	// Ed25519 identity point (canonical encoding: 0x01 followed by 31 zero bytes).
	ed25519IdentityPoint = [32]byte{1}

	allowedChannels = map[Channel]bool{
		ChannelEdge:   true,
		ChannelBeta:   true,
		ChannelStable: true,
	}
	allowedArches = map[string]bool{
		"amd64": true,
		"arm64": true,
	}
)

// Channel identifies an acasa release channel.
type Channel string

const (
	// ChannelEdge is built from main for test servers.
	ChannelEdge Channel = "edge"
	// ChannelBeta is built from tags and soaks for 7 days before stable.
	ChannelBeta Channel = "beta"
	// ChannelStable is the production release channel.
	ChannelStable Channel = "stable"
)

// SignedEnvelope wraps raw JSON payload bytes with a KeyID-bound Ed25519 signature.
type SignedEnvelope struct {
	KeyID     string `json:"key_id"`
	Payload   []byte `json:"payload"`
	Signature string `json:"signature"` // 128 lowercase hex chars
}

// DecodeSignedEnvelope strictly decodes a SignedEnvelope from JSON with size
// bounds, ASCII snake_case key validation, no duplicate/unknown keys, and EOF check.
func DecodeSignedEnvelope(data []byte) (SignedEnvelope, error) {
	if len(data) == 0 || len(data) > maxEnvelopeBytes*2 {
		return SignedEnvelope{}, fmt.Errorf("%w: envelope size out of bounds", ErrInvalidDocument)
	}
	var env SignedEnvelope
	if err := decodeStrictJSON(data, &env); err != nil {
		return SignedEnvelope{}, err
	}
	return env, nil
}

// KeyDelegation is signed by an offline hardware root key to authorize one
// short-lived release signing key for specific channels.
type KeyDelegation struct {
	SchemaVersion    int       `json:"schema_version"`
	Sequence         uint64    `json:"sequence"`
	ReleaseKeyID     string    `json:"release_key_id"`
	ReleasePublicKey string    `json:"release_public_key"` // 64 lowercase hex chars (Ed25519)
	AllowedChannels  []Channel `json:"allowed_channels"`
	NotBefore        time.Time `json:"not_before"`
	NotAfter         time.Time `json:"not_after"`
}

// WithdrawnVersion identifies a bad acasa version withdrawn by the offline root key.
type WithdrawnVersion struct {
	Version string `json:"version"`
	Reason  string `json:"reason"`
}

// RevocationList is signed by the offline root key to revoke compromised
// release signing keys and withdraw bad versions the same day.
type RevocationList struct {
	SchemaVersion      int                `json:"schema_version"`
	Sequence           uint64             `json:"sequence"`
	IssuedAt           time.Time          `json:"issued_at"`
	ExpiresAt          time.Time          `json:"expires_at"`
	RevokedReleaseKeys []string           `json:"revoked_release_keys,omitempty"`
	WithdrawnVersions  []WithdrawnVersion `json:"withdrawn_versions,omitempty"`
}

// Artifact pins one signed release archive for a specific CPU architecture.
// Signing the whole release archive (containing version, bin/acasa*, and
// units/acasa*.*) lets older acasa versions verify releases that add new
// programs or units without a frozen binary allowlist.
type Artifact struct {
	Name   string `json:"name"`
	Arch   string `json:"arch"` // "amd64" or "arm64"
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Manifest describes one signed acasa release built on the owner's computer.
// Sequence numbers are monotonic per channel.
type Manifest struct {
	SchemaVersion   int        `json:"schema_version"`
	Sequence        uint64     `json:"sequence"`
	Version         string     `json:"version"`
	Channel         Channel    `json:"channel"`
	Commit          string     `json:"commit"` // 40-char lowercase non-zero Git commit SHA
	PublishedAt     time.Time  `json:"published_at"`
	ExpiresAt       time.Time  `json:"expires_at"`
	BetaPublishedAt *time.Time `json:"beta_published_at,omitempty"`
	SecurityFix     bool       `json:"security_fix,omitempty"`
	Artifacts       []Artifact `json:"artifacts"`
}

// VerifiedDelegation holds an authenticated short-lived release key delegation.
type VerifiedDelegation struct {
	rootKeyID       string
	releaseKeyID    string
	releasePubKey   ed25519.PublicKey
	sequence        uint64
	allowedChannels map[Channel]bool
	notBefore       time.Time
	notAfter        time.Time
}

// RootKeyID returns the offline root key ID that signed this delegation.
func (d *VerifiedDelegation) RootKeyID() string { return d.rootKeyID }

// ReleaseKeyID returns the delegated short-lived release key identifier.
func (d *VerifiedDelegation) ReleaseKeyID() string { return d.releaseKeyID }

// Sequence returns the delegation's monotonic sequence number.
func (d *VerifiedDelegation) Sequence() uint64 { return d.sequence }

// NotAfter returns when the delegated release key expires.
func (d *VerifiedDelegation) NotAfter() time.Time { return d.notAfter }

// VerifiedRevocations holds an authenticated offline-signed revocation list.
type VerifiedRevocations struct {
	rootKeyID   string
	sequence    uint64
	issuedAt    time.Time
	expiresAt   time.Time
	revokedKeys map[string]bool
	withdrawn   map[string]WithdrawnVersion
}

// RootKeyID returns the offline root key ID that signed this revocation list.
func (r *VerifiedRevocations) RootKeyID() string { return r.rootKeyID }

// Sequence returns the revocation list's monotonic sequence number.
func (r *VerifiedRevocations) Sequence() uint64 { return r.sequence }

// ExpiresAt returns when this revocation list expires.
func (r *VerifiedRevocations) ExpiresAt() time.Time { return r.expiresAt }

// IsActive reports whether this revocation list is valid at now.
func (r *VerifiedRevocations) IsActive(now time.Time) bool {
	if r == nil {
		return false
	}
	u := now.UTC()
	return !u.Before(r.issuedAt.Add(-clockSkewGrace)) && u.Before(r.expiresAt)
}

// IsKeyRevoked reports whether releaseKeyID has been revoked.
func (r *VerifiedRevocations) IsKeyRevoked(releaseKeyID string) bool {
	if r == nil {
		return false
	}
	return r.revokedKeys[releaseKeyID]
}

// IsVersionWithdrawn reports whether version (or any +build metadata variant) is withdrawn.
func (r *VerifiedRevocations) IsVersionWithdrawn(version string) (WithdrawnVersion, bool) {
	if r == nil {
		return WithdrawnVersion{}, false
	}
	w, ok := r.withdrawn[canonicalVersionKey(version)]
	return w, ok
}

// VerifiedManifest holds an authenticated release manifest and its pinned archives.
type VerifiedManifest struct {
	releaseKeyID   string
	version        string
	channel        Channel
	commit         string
	sequence       uint64
	securityFix    bool
	publishedAt    time.Time
	expiresAt      time.Time
	delegNotBefore time.Time
	delegNotAfter  time.Time
	nowFn          func() time.Time
	artifacts      map[string]Artifact // keyed by arch ("amd64", "arm64")
}

// ReleaseKeyID returns the delegated release key ID that signed this manifest.
func (m *VerifiedManifest) ReleaseKeyID() string { return m.releaseKeyID }

// Version returns the verified release SemVer string.
func (m *VerifiedManifest) Version() string { return m.version }

// Channel returns the verified release channel.
func (m *VerifiedManifest) Channel() Channel { return m.channel }

// Commit returns the verified 40-char Git commit SHA.
func (m *VerifiedManifest) Commit() string { return m.commit }

// Sequence returns the manifest's monotonic per-channel sequence number.
func (m *VerifiedManifest) Sequence() uint64 { return m.sequence }

// SecurityFix reports whether this manifest was marked as an urgent security fix.
func (m *VerifiedManifest) SecurityFix() bool { return m.securityFix }

// ExpiresAt returns when this verified manifest expires (bounded by delegation NotAfter).
func (m *VerifiedManifest) ExpiresAt() time.Time {
	if m.delegNotAfter.Before(m.expiresAt) {
		return m.delegNotAfter
	}
	return m.expiresAt
}

// SignDelegation signs a KeyDelegation JSON payload with an offline root private key.
func SignDelegation(rootKeyID string, payload []byte, rootPriv ed25519.PrivateKey) (SignedEnvelope, error) {
	return signDomain(delegationDomain, rootKeyID, payload, rootPriv)
}

// SignRevocations signs a RevocationList JSON payload with an offline root private key.
func SignRevocations(rootKeyID string, payload []byte, rootPriv ed25519.PrivateKey) (SignedEnvelope, error) {
	return signDomain(revocationDomain, rootKeyID, payload, rootPriv)
}

// SignManifest signs a release Manifest JSON payload with a delegated release private key.
func SignManifest(releaseKeyID string, payload []byte, releasePriv ed25519.PrivateKey) (SignedEnvelope, error) {
	return signDomain(manifestDomain, releaseKeyID, payload, releasePriv)
}

func signDomain(domain, keyID string, payload []byte, priv ed25519.PrivateKey) (SignedEnvelope, error) {
	if !keyIDRe.MatchString(keyID) {
		return SignedEnvelope{}, errors.New("invalid signing key ID")
	}
	if len(priv) != ed25519.PrivateKeySize {
		return SignedEnvelope{}, errors.New("invalid Ed25519 private key length")
	}
	if len(payload) == 0 || len(payload) > maxEnvelopeBytes {
		return SignedEnvelope{}, errors.New("invalid payload size")
	}
	sig := ed25519.Sign(priv, domainPreimage(domain, keyID, payload))
	return SignedEnvelope{
		KeyID:     keyID,
		Payload:   slices.Clone(payload),
		Signature: hex.EncodeToString(sig),
	}, nil
}

func domainPreimage(domain, keyID string, payload []byte) []byte {
	msg := make([]byte, 0, len(domain)+len(keyID)+1+len(payload))
	msg = append(msg, domain...)
	msg = append(msg, keyID...)
	msg = append(msg, '\n')
	msg = append(msg, payload...)
	return msg
}

// DelegationVerifyOptions controls verification of an offline-signed KeyDelegation.
type DelegationVerifyOptions struct {
	RootKeys    map[string]ed25519.PublicKey // Offline root public keys only.
	Revocations *VerifiedRevocations         // Required fresh offline-signed revocation list.
	MinSequence uint64
	Now         func() time.Time
}

// VerifyDelegation verifies an offline-root-signed short-lived release key delegation.
// Fails closed if Revocations is nil or outside its validity window.
func VerifyDelegation(env SignedEnvelope, opts DelegationVerifyOptions) (*VerifiedDelegation, error) {
	if err := verifyEnvelopeSignature(delegationDomain, env, opts.RootKeys); err != nil {
		return nil, err
	}
	var doc KeyDelegation
	if err := decodeStrictJSON(env.Payload, &doc); err != nil {
		return nil, err
	}
	if doc.SchemaVersion != 1 {
		return nil, fmt.Errorf("%w: unsupported delegation schema_version %d", ErrInvalidDocument, doc.SchemaVersion)
	}
	minSeq := max(uint64(1), opts.MinSequence)
	if doc.Sequence < minSeq {
		return nil, fmt.Errorf("%w: delegation sequence %d < %d", ErrRollback, doc.Sequence, minSeq)
	}
	if !keyIDRe.MatchString(doc.ReleaseKeyID) {
		return nil, fmt.Errorf("%w: invalid release_key_id", ErrInvalidDocument)
	}
	if _, collidesRootID := opts.RootKeys[doc.ReleaseKeyID]; collidesRootID {
		return nil, fmt.Errorf("%w: release_key_id must not collide with an offline root key ID", ErrInvalidDocument)
	}
	if !pubKeyHexRe.MatchString(doc.ReleasePublicKey) {
		return nil, fmt.Errorf("%w: invalid release_public_key hex", ErrInvalidDocument)
	}
	relPubBytes, err := hex.DecodeString(doc.ReleasePublicKey)
	if err != nil || len(relPubBytes) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%w: invalid release public key", ErrInvalidDocument)
	}
	if subtle.ConstantTimeCompare(relPubBytes, ed25519IdentityPoint[:]) == 1 {
		return nil, fmt.Errorf("%w: degenerate Ed25519 identity public key", ErrInvalidDocument)
	}
	for _, rootPub := range opts.RootKeys {
		if subtle.ConstantTimeCompare(rootPub, relPubBytes) == 1 {
			return nil, fmt.Errorf("%w: delegated release key must not reuse an offline root key", ErrInvalidDocument)
		}
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()
	if doc.NotBefore.IsZero() || doc.NotAfter.IsZero() || !doc.NotAfter.After(doc.NotBefore) {
		return nil, fmt.Errorf("%w: invalid delegation validity window", ErrExpired)
	}
	if doc.NotAfter.Sub(doc.NotBefore) > MaxDelegationValidity {
		return nil, fmt.Errorf("%w: delegation lifetime exceeds %s", ErrExpired, MaxDelegationValidity)
	}
	if now.Before(doc.NotBefore.Add(-clockSkewGrace)) || !now.Before(doc.NotAfter) {
		return nil, fmt.Errorf("%w: delegation not active at %s", ErrExpired, now.Format(time.RFC3339))
	}

	if len(doc.AllowedChannels) == 0 {
		return nil, fmt.Errorf("%w: allowed_channels must not be empty", ErrInvalidDocument)
	}
	chMap := make(map[Channel]bool, len(doc.AllowedChannels))
	for _, ch := range doc.AllowedChannels {
		if !allowedChannels[ch] || chMap[ch] {
			return nil, fmt.Errorf("%w: invalid or duplicate channel %q", ErrInvalidDocument, ch)
		}
		chMap[ch] = true
	}

	if opts.Revocations == nil {
		return nil, ErrRevocationsRequired
	}
	if !opts.Revocations.IsActive(now) {
		return nil, fmt.Errorf("%w: revocation list not active at %s", ErrExpired, now.Format(time.RFC3339))
	}
	if opts.Revocations.IsKeyRevoked(doc.ReleaseKeyID) {
		return nil, fmt.Errorf("%w: %s", ErrKeyRevoked, doc.ReleaseKeyID)
	}

	return &VerifiedDelegation{
		rootKeyID:       env.KeyID,
		releaseKeyID:    doc.ReleaseKeyID,
		releasePubKey:   ed25519.PublicKey(relPubBytes),
		sequence:        doc.Sequence,
		allowedChannels: chMap,
		notBefore:       doc.NotBefore.UTC(),
		notAfter:        doc.NotAfter.UTC(),
	}, nil
}

// RevocationVerifyOptions controls verification of an offline-signed RevocationList.
type RevocationVerifyOptions struct {
	RootKeys    map[string]ed25519.PublicKey
	MinSequence uint64
	MaxValidity time.Duration // Defaults to 48h, capped at MaxAllowedRevocationValidity (7 days).
	Now         func() time.Time
}

// VerifyRevocations verifies an offline-root-signed key revocation and version withdrawal list.
func VerifyRevocations(env SignedEnvelope, opts RevocationVerifyOptions) (*VerifiedRevocations, error) {
	if err := verifyEnvelopeSignature(revocationDomain, env, opts.RootKeys); err != nil {
		return nil, err
	}
	var doc RevocationList
	if err := decodeStrictJSON(env.Payload, &doc); err != nil {
		return nil, err
	}
	if doc.SchemaVersion != 1 {
		return nil, fmt.Errorf("%w: unsupported revocation schema_version %d", ErrInvalidDocument, doc.SchemaVersion)
	}
	minSeq := max(uint64(1), opts.MinSequence)
	if doc.Sequence < minSeq {
		return nil, fmt.Errorf("%w: revocation sequence %d < %d", ErrRollback, doc.Sequence, minSeq)
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()
	maxValid := opts.MaxValidity
	if maxValid <= 0 {
		maxValid = DefaultMaxRevocationValidity
	}
	if maxValid > MaxAllowedRevocationValidity {
		maxValid = MaxAllowedRevocationValidity
	}
	if doc.IssuedAt.IsZero() || doc.ExpiresAt.IsZero() || !doc.ExpiresAt.After(doc.IssuedAt) {
		return nil, fmt.Errorf("%w: invalid revocation validity window", ErrExpired)
	}
	if doc.ExpiresAt.Sub(doc.IssuedAt) > maxValid {
		return nil, fmt.Errorf("%w: revocation validity exceeds %s", ErrExpired, maxValid)
	}
	if now.Before(doc.IssuedAt.Add(-clockSkewGrace)) || !now.Before(doc.ExpiresAt) {
		return nil, fmt.Errorf("%w: revocation list outside validity window", ErrExpired)
	}

	revKeys := make(map[string]bool, len(doc.RevokedReleaseKeys))
	for _, kid := range doc.RevokedReleaseKeys {
		if !keyIDRe.MatchString(kid) || revKeys[kid] {
			return nil, fmt.Errorf("%w: invalid or duplicate revoked key_id %q", ErrInvalidDocument, kid)
		}
		revKeys[kid] = true
	}

	withdrawn := make(map[string]WithdrawnVersion, len(doc.WithdrawnVersions))
	for _, w := range doc.WithdrawnVersions {
		if !isValidSemver(w.Version) {
			return nil, fmt.Errorf("%w: invalid withdrawn version %q", ErrInvalidDocument, w.Version)
		}
		if !isCleanSingleLine(w.Reason) || strings.TrimSpace(w.Reason) == "" || utf8.RuneCountInString(w.Reason) > maxReasonLen {
			return nil, fmt.Errorf("%w: invalid withdrawal reason for %s", ErrInvalidDocument, w.Version)
		}
		ck := canonicalVersionKey(w.Version)
		if _, dup := withdrawn[ck]; dup {
			return nil, fmt.Errorf("%w: duplicate withdrawn version %s", ErrInvalidDocument, w.Version)
		}
		withdrawn[ck] = w
	}

	return &VerifiedRevocations{
		rootKeyID:   env.KeyID,
		sequence:    doc.Sequence,
		issuedAt:    doc.IssuedAt.UTC(),
		expiresAt:   doc.ExpiresAt.UTC(),
		revokedKeys: revKeys,
		withdrawn:   withdrawn,
	}, nil
}

// ManifestVerifyOptions controls verification of a release Manifest against a VerifiedDelegation.
type ManifestVerifyOptions struct {
	Delegation      *VerifiedDelegation  // Required.
	Revocations     *VerifiedRevocations // Required fresh offline-signed revocation list.
	ExpectedChannel Channel              // Required: prevents channel-downgrade attacks.
	CurrentVersion  string               // Optional currently-installed SemVer; if set, manifest must be strictly newer.
	MinSequence     uint64               // Per-channel monotonic sequence floor (always >= 1).
	MaxValidity     time.Duration        // Defaults to 30 days, capped at MaxAllowedManifestValidity.
	Now             func() time.Time
}

// VerifyManifest verifies a release manifest signed by a delegated short-lived
// release key, enforcing mandatory ExpectedChannel and Revocations, delegation
// validity bounds on PublishedAt, key revocation, version withdrawal, monotonic
// per-channel sequence, optional SemVer anti-downgrade, non-prerelease stable
// versions, non-zero commit SHA provenance, 7-day beta-to-stable promotion
// (unless security_fix), and forward-compatible release archive metadata.
func VerifyManifest(env SignedEnvelope, opts ManifestVerifyOptions) (*VerifiedManifest, error) {
	if opts.Delegation == nil {
		return nil, ErrUntrustedKey
	}
	if !allowedChannels[opts.ExpectedChannel] {
		return nil, fmt.Errorf("%w: ExpectedChannel must be edge, beta, or stable", ErrChannelNotAllowed)
	}
	if opts.Revocations == nil {
		return nil, ErrRevocationsRequired
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()

	if now.Before(opts.Delegation.notBefore.Add(-clockSkewGrace)) || !now.Before(opts.Delegation.notAfter) {
		return nil, fmt.Errorf("%w: delegated release key expired", ErrExpired)
	}
	if !opts.Revocations.IsActive(now) {
		return nil, fmt.Errorf("%w: revocation list not active", ErrExpired)
	}
	if opts.Revocations.IsKeyRevoked(opts.Delegation.releaseKeyID) {
		return nil, fmt.Errorf("%w: %s", ErrKeyRevoked, opts.Delegation.releaseKeyID)
	}

	keys := map[string]ed25519.PublicKey{opts.Delegation.releaseKeyID: opts.Delegation.releasePubKey}
	if err := verifyEnvelopeSignature(manifestDomain, env, keys); err != nil {
		return nil, err
	}

	var doc Manifest
	if err := decodeStrictJSON(env.Payload, &doc); err != nil {
		return nil, err
	}
	if doc.SchemaVersion != 1 {
		return nil, fmt.Errorf("%w: unsupported manifest schema_version %d", ErrInvalidDocument, doc.SchemaVersion)
	}
	minSeq := max(uint64(1), opts.MinSequence)
	if doc.Sequence < minSeq {
		return nil, fmt.Errorf("%w: manifest sequence %d < %d", ErrRollback, doc.Sequence, minSeq)
	}
	if !isValidSemver(doc.Version) {
		return nil, fmt.Errorf("%w: invalid release version %q", ErrInvalidDocument, doc.Version)
	}
	if !allowedChannels[doc.Channel] {
		return nil, fmt.Errorf("%w: unknown channel %q", ErrInvalidDocument, doc.Channel)
	}
	if !opts.Delegation.allowedChannels[doc.Channel] {
		return nil, fmt.Errorf("%w: key %s cannot sign channel %s", ErrChannelNotAllowed, opts.Delegation.releaseKeyID, doc.Channel)
	}
	if doc.Channel != opts.ExpectedChannel {
		return nil, fmt.Errorf("%w: expected channel %s, got %s", ErrChannelNotAllowed, opts.ExpectedChannel, doc.Channel)
	}
	if doc.Channel == ChannelStable && hasPrerelease(doc.Version) {
		return nil, fmt.Errorf("%w: prerelease version %q cannot ship on stable", ErrInvalidDocument, doc.Version)
	}
	if opts.CurrentVersion != "" {
		cmp, err := CompareSemver(doc.Version, opts.CurrentVersion)
		if err != nil {
			return nil, fmt.Errorf("%w: compare version: %w", ErrInvalidDocument, err)
		}
		if cmp <= 0 {
			return nil, fmt.Errorf("%w: candidate %s is not newer than installed %s", ErrRollback, doc.Version, opts.CurrentVersion)
		}
	}
	if !commitSHARe.MatchString(doc.Commit) || doc.Commit == zeroCommitSHA {
		return nil, fmt.Errorf("%w: invalid non-zero 40-char lowercase Git commit SHA", ErrInvalidDocument)
	}

	maxValid := opts.MaxValidity
	if maxValid <= 0 {
		maxValid = DefaultMaxManifestValidity
	}
	if maxValid > MaxAllowedManifestValidity {
		maxValid = MaxAllowedManifestValidity
	}
	if doc.PublishedAt.IsZero() || doc.ExpiresAt.IsZero() || !doc.ExpiresAt.After(doc.PublishedAt) {
		return nil, fmt.Errorf("%w: invalid manifest validity window", ErrExpired)
	}
	if doc.ExpiresAt.Sub(doc.PublishedAt) > maxValid {
		return nil, fmt.Errorf("%w: manifest validity exceeds %s", ErrExpired, maxValid)
	}
	// Manifest must have been published inside its delegation's active window.
	if doc.PublishedAt.Before(opts.Delegation.notBefore) || !doc.PublishedAt.Before(opts.Delegation.notAfter) {
		return nil, fmt.Errorf("%w: manifest published_at outside delegation validity window", ErrExpired)
	}
	if now.Before(doc.PublishedAt.Add(-clockSkewGrace)) || !now.Before(doc.ExpiresAt) {
		return nil, fmt.Errorf("%w: manifest outside validity window", ErrExpired)
	}

	if w, withdrawn := opts.Revocations.IsVersionWithdrawn(doc.Version); withdrawn {
		return nil, fmt.Errorf("%w: %s (%s)", ErrVersionWithdrawn, doc.Version, w.Reason)
	}

	if err := validateChannelPromotion(doc, now); err != nil {
		return nil, err
	}

	if len(doc.Artifacts) == 0 {
		return nil, fmt.Errorf("%w: manifest contains no artifacts", ErrInvalidDocument)
	}
	artMap := make(map[string]Artifact, len(doc.Artifacts))
	for _, art := range doc.Artifacts {
		if !allowedArches[art.Arch] {
			return nil, fmt.Errorf("%w: unsupported artifact arch %q", ErrInvalidDocument, art.Arch)
		}
		if !archiveNameRe.MatchString(art.Name) || !strings.Contains(art.Name, "-linux-"+art.Arch+".") {
			return nil, fmt.Errorf("%w: invalid release archive name %q for arch %s", ErrInvalidDocument, art.Name, art.Arch)
		}
		if !sha256HexRe.MatchString(art.SHA256) {
			return nil, fmt.Errorf("%w: invalid artifact sha256 for %s", ErrInvalidDocument, art.Name)
		}
		if art.Size <= 0 || art.Size > maxArtifactBytes {
			return nil, fmt.Errorf("%w: invalid artifact size %d for %s", ErrInvalidDocument, art.Size, art.Name)
		}
		if _, dup := artMap[art.Arch]; dup {
			return nil, fmt.Errorf("%w: duplicate release archive for arch %s", ErrInvalidDocument, art.Arch)
		}
		artMap[art.Arch] = art
	}

	return &VerifiedManifest{
		releaseKeyID:   opts.Delegation.releaseKeyID,
		version:        doc.Version,
		channel:        doc.Channel,
		commit:         doc.Commit,
		sequence:       doc.Sequence,
		securityFix:    doc.SecurityFix,
		publishedAt:    doc.PublishedAt.UTC(),
		expiresAt:      doc.ExpiresAt.UTC(),
		delegNotBefore: opts.Delegation.notBefore,
		delegNotAfter:  opts.Delegation.notAfter,
		nowFn:          nowFn,
		artifacts:      artMap,
	}, nil
}

func validateChannelPromotion(doc Manifest, now time.Time) error {
	if doc.Channel != ChannelStable {
		if doc.BetaPublishedAt != nil {
			return fmt.Errorf("%w: beta_published_at is only valid on stable channel", ErrInvalidDocument)
		}
		return nil
	}
	if doc.BetaPublishedAt != nil {
		beta := doc.BetaPublishedAt.UTC()
		if beta.IsZero() || beta.Year() < minReleaseYear || beta.After(doc.PublishedAt) || beta.After(now) {
			return fmt.Errorf("%w: invalid beta_published_at timestamp", ErrPromotionPolicy)
		}
		if !doc.SecurityFix {
			if doc.PublishedAt.Sub(beta) < StablePromotionDelay || now.Sub(beta) < StablePromotionDelay {
				return fmt.Errorf("%w: beta soak shorter than %s", ErrPromotionPolicy, StablePromotionDelay)
			}
		}
		return nil
	}
	if !doc.SecurityFix {
		return fmt.Errorf("%w: missing beta_published_at for stable release", ErrPromotionPolicy)
	}
	return nil
}

// VerifyArtifact streams the release archive for arch from r, re-checking
// manifest and delegation lower/upper validity bounds AND re-checking rev
// (so a cached VerifiedManifest can never bypass a newer revocation list or
// expired revocation list), then verifies exact byte length and constant-time SHA-256.
func (m *VerifiedManifest) VerifyArtifact(arch string, rev *VerifiedRevocations, r io.Reader) (Artifact, error) {
	if m == nil || m.nowFn == nil {
		return Artifact{}, ErrInvalidDocument
	}
	if rev == nil {
		return Artifact{}, ErrRevocationsRequired
	}
	if r == nil {
		return Artifact{}, fmt.Errorf("%w: nil artifact reader", ErrArtifactMismatch)
	}

	now := m.nowFn().UTC()
	if now.Before(m.publishedAt.Add(-clockSkewGrace)) || !now.Before(m.expiresAt) {
		return Artifact{}, ErrExpired
	}
	if now.Before(m.delegNotBefore.Add(-clockSkewGrace)) || !now.Before(m.delegNotAfter) {
		return Artifact{}, ErrExpired
	}
	if !rev.IsActive(now) {
		return Artifact{}, fmt.Errorf("%w: revocation list not active", ErrExpired)
	}
	if rev.IsKeyRevoked(m.releaseKeyID) {
		return Artifact{}, fmt.Errorf("%w: %s", ErrKeyRevoked, m.releaseKeyID)
	}
	if w, withdrawn := rev.IsVersionWithdrawn(m.version); withdrawn {
		return Artifact{}, fmt.Errorf("%w: %s (%s)", ErrVersionWithdrawn, m.version, w.Reason)
	}

	art, ok := m.artifacts[arch]
	if !ok {
		return Artifact{}, fmt.Errorf("%w: arch %s", ErrArtifactNotFound, arch)
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(r, art.Size+1))
	if err != nil {
		return Artifact{}, err
	}
	if n != art.Size {
		return Artifact{}, fmt.Errorf("%w: got %d bytes, want %d", ErrArtifactMismatch, n, art.Size)
	}
	gotHex := hex.EncodeToString(h.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(gotHex), []byte(art.SHA256)) != 1 {
		return Artifact{}, fmt.Errorf("%w: sha256 mismatch for %s", ErrArtifactMismatch, art.Name)
	}
	return art, nil
}

// CompareSemver compares two valid SemVer 2.0.0 strings per SemVer §11
// (ignoring +build metadata), returning -1, 0, or +1.
func CompareSemver(a, b string) (int, error) {
	pa, err := parseSemver(a)
	if err != nil {
		return 0, err
	}
	pb, err := parseSemver(b)
	if err != nil {
		return 0, err
	}
	if pa.major != pb.major {
		return cmpInt(pa.major, pb.major), nil
	}
	if pa.minor != pb.minor {
		return cmpInt(pa.minor, pb.minor), nil
	}
	if pa.patch != pb.patch {
		return cmpInt(pa.patch, pb.patch), nil
	}
	if len(pa.pre) == 0 && len(pb.pre) == 0 {
		return 0, nil
	}
	if len(pa.pre) == 0 {
		return 1, nil // release > prerelease
	}
	if len(pb.pre) == 0 {
		return -1, nil
	}
	for i := 0; i < len(pa.pre) && i < len(pb.pre); i++ {
		if pa.pre[i] == pb.pre[i] {
			continue
		}
		na, errA := strconv.Atoi(pa.pre[i])
		nb, errB := strconv.Atoi(pb.pre[i])
		switch {
		case errA == nil && errB == nil:
			return cmpInt(na, nb), nil
		case errA == nil:
			return -1, nil // numeric < alphanumeric
		case errB == nil:
			return 1, nil
		default:
			return strings.Compare(pa.pre[i], pb.pre[i]), nil
		}
	}
	return cmpInt(len(pa.pre), len(pb.pre)), nil
}

type parsedSemver struct {
	major, minor, patch int
	pre                 []string
}

func parseSemver(v string) (parsedSemver, error) {
	if !isValidSemver(v) {
		return parsedSemver{}, fmt.Errorf("invalid semver %q", v)
	}
	if idx := strings.IndexByte(v, '+'); idx >= 0 {
		v = v[:idx]
	}
	var pre []string
	if idx := strings.IndexByte(v, '-'); idx >= 0 {
		pre = strings.Split(v[idx+1:], ".")
		v = v[:idx]
	}
	core := strings.Split(v, ".")
	maj, err := strconv.Atoi(core[0])
	if err != nil {
		return parsedSemver{}, err
	}
	minV, err := strconv.Atoi(core[1])
	if err != nil {
		return parsedSemver{}, err
	}
	pat, err := strconv.Atoi(core[2])
	if err != nil {
		return parsedSemver{}, err
	}
	return parsedSemver{major: maj, minor: minV, patch: pat, pre: pre}, nil
}

func cmpInt(a, b int) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func verifyEnvelopeSignature(domain string, env SignedEnvelope, trusted map[string]ed25519.PublicKey) error {
	if len(trusted) == 0 {
		return ErrUntrustedKey
	}
	if !keyIDRe.MatchString(env.KeyID) {
		return fmt.Errorf("%w: malformed key_id", ErrUntrustedKey)
	}
	pub, ok := trusted[env.KeyID]
	if !ok || len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("%w: unknown key_id %q", ErrUntrustedKey, env.KeyID)
	}
	if len(env.Payload) == 0 || len(env.Payload) > maxEnvelopeBytes {
		return fmt.Errorf("%w: invalid payload size", ErrInvalidDocument)
	}
	if !sigHexRe.MatchString(env.Signature) {
		return fmt.Errorf("%w: malformed signature hex", ErrInvalidSignature)
	}
	sigBytes, err := hex.DecodeString(env.Signature)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return fmt.Errorf("%w: invalid signature", ErrInvalidSignature)
	}
	if !ed25519.Verify(pub, domainPreimage(domain, env.KeyID, env.Payload), sigBytes) {
		return ErrInvalidSignature
	}
	return nil
}

func canonicalVersionKey(v string) string {
	v = strings.TrimSpace(v)
	if idx := strings.IndexByte(v, '+'); idx >= 0 {
		v = v[:idx]
	}
	return strings.ToLower(v)
}

func hasPrerelease(v string) bool {
	return strings.Contains(canonicalVersionKey(v), "-")
}

func isValidSemver(v string) bool {
	return len(v) > 0 && len(v) <= maxVersionLen && semverRe.MatchString(v)
}

func isCleanSingleLine(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

// decodeStrictJSON validates UTF-8, enforces root object, strict lowercase ASCII
// [a-z0-9_] keys (defeating encoding/json's Unicode EqualFold parser differential),
// O(1) duplicate-key detection with key count cap, DisallowUnknownFields, and EOF.
func decodeStrictJSON(data []byte, dst any) error {
	if !utf8.Valid(data) {
		return fmt.Errorf("%w: payload is not valid UTF-8", ErrInvalidDocument)
	}
	if err := checkStrictJSONObject(data); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidDocument, err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: trailing data after JSON document", ErrInvalidDocument)
	}
	return nil
}

func checkStrictJSONObject(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidDocument, err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return fmt.Errorf("%w: root JSON value must be an object", ErrInvalidDocument)
	}
	return walkObject(dec, 1)
}

func walkValue(dec *json.Decoder, depth int) error {
	if depth > maxJSONDepth {
		return fmt.Errorf("%w: JSON nesting depth exceeds %d", ErrInvalidDocument, maxJSONDepth)
	}
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidDocument, err)
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		return walkObject(dec, depth+1)
	case '[':
		for dec.More() {
			if err := walkValue(dec, depth+1); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidDocument, err)
		}
	}
	return nil
}

func walkObject(dec *json.Decoder, depth int) error {
	if depth > maxJSONDepth {
		return fmt.Errorf("%w: JSON nesting depth exceeds %d", ErrInvalidDocument, maxJSONDepth)
	}
	seen := make(map[string]struct{}, 16)
	for dec.More() {
		if len(seen) >= maxKeysPerObject {
			return fmt.Errorf("%w: JSON object exceeds %d keys", ErrInvalidDocument, maxKeysPerObject)
		}
		kTok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidDocument, err)
		}
		key, ok := kTok.(string)
		if !ok {
			return fmt.Errorf("%w: expected string key", ErrInvalidDocument)
		}
		// Enforce canonical lowercase ASCII snake_case keys to prevent encoding/json
		// EqualFold / Unicode long-s / uppercase field matching differentials.
		if !jsonKeyRe.MatchString(key) {
			return fmt.Errorf("%w: non-canonical JSON key %q", ErrInvalidDocument, key)
		}
		if _, dup := seen[key]; dup {
			return fmt.Errorf("%w: %q", ErrDuplicateJSONKey, key)
		}
		seen[key] = struct{}{}
		if err := walkValue(dec, depth); err != nil {
			return err
		}
	}
	if _, err := dec.Token(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidDocument, err)
	}
	return nil
}
