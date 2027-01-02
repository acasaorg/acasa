// Package catalogue implements signed acasa app catalogue verification,
// acasa-apps manifest and JSON-Schema settings validation, server-side secret
// generation, deterministic rollout bucketing, and bad-version blocklist
// enforcement. It intentionally imports neither Docker nor compose-go so both
// acasad (app store / update checks) and acasa-hostd (verified installs) can
// share it cleanly across the root boundary.
// See docs/architecture/apps.md, docs/architecture/app-updates.md,
// docs/architecture/releases.md, and docs/design/2026-12-24-app-catalogue.md.
package catalogue

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/mod/semver"
)

const (
	// signatureDomain separates catalogue signatures from plugin and core release signatures.
	signatureDomain = "acasa-catalogue-v1\n"
	rolloutDomain   = "acasa-rollout-v1\n"

	// DefaultMaxIndexValidity caps how long a signed catalogue snapshot may remain valid.
	DefaultMaxIndexValidity = 14 * 24 * time.Hour

	maxIndexBytes       = 4 << 20 // 4 MiB
	maxManifestBytes    = 512 << 10
	maxComposeBytes     = 512 << 10
	maxSchemaDepth      = 8
	maxSettingKeyLen    = 64
	maxSettingValLen    = 4096
	maxSettingsCount    = 128
	maxPatternLen       = 256
	maxPatternRepeatSum = 64
	maxEnumValues       = 64
	minSecretBytes      = 16
	maxSecretBytes      = 64
	maxExtraPorts       = 16
	maxExceptions       = 16
	maxGeneratedSecrets = 32
	maxVersionLen       = 64
	maxTextFieldLen     = 256
	maxDescriptionLen   = 160
	maxRolloutBasisPts  = 10000
	canaryRolloutBPS    = 500  // first 5%
	earlyRolloutBPS     = 3000 // first 5% + next 25% = 30%
	fullRolloutBPS      = 10000
	maxExactFloat64Int  = 1 << 53
)

var (
	// ErrInvalidSignature is returned when an Ed25519 catalogue signature fails verification.
	ErrInvalidSignature = errors.New("catalogue signature verification failed")
	// ErrUntrustedKey is returned when no trusted public key matches the signature or none are configured.
	ErrUntrustedKey = errors.New("no trusted catalogue signing key")
	// ErrExpiredIndex is returned when a signed catalogue index is expired or outside its validity window.
	ErrExpiredIndex = errors.New("catalogue index is expired or outside its validity window")
	// ErrIndexRollback is returned when a catalogue index sequence number goes backwards.
	ErrIndexRollback = errors.New("catalogue index sequence number rolled back")
	// ErrDuplicateJSONKey is returned when a JSON payload contains duplicate (including case-folded) object keys.
	ErrDuplicateJSONKey = errors.New("duplicate JSON key in catalogue document")
	// ErrInvalidManifest is returned when an app manifest violates structural or policy rules.
	ErrInvalidManifest = errors.New("invalid app manifest")
	// ErrDigestMismatch is returned when manifest or compose bytes do not match the signed SHA-256 digest.
	ErrDigestMismatch = errors.New("app payload SHA-256 does not match signed catalogue index")
	// ErrAppNotFound is returned when an app or version is absent from the signed catalogue.
	ErrAppNotFound = errors.New("app or version not found in catalogue")
	// ErrVersionBlocked is returned when a version is marked bad in the catalogue blocklist.
	ErrVersionBlocked = errors.New("app version is marked bad and blocked from installation")
	// ErrInvalidSettings is returned when user-provided settings fail the app's JSON Schema.
	ErrInvalidSettings = errors.New("app settings failed schema validation")
	// ErrInvalidRollout is returned for malformed server IDs or rollout stages.
	ErrInvalidRollout = errors.New("invalid rollout parameters")

	// Matches acasa-apps/schema/app.schema.json id pattern, bounded to 48 chars.
	appIDRe      = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	keyIDRe      = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	serviceRe    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
	settingKeyRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
	maintainerRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	dataFolderRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	minAcasaRe   = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	serverIDRe   = regexp.MustCompile(`^[A-Za-z0-9._-]{8,128}$`)
	envVarRe     = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	sha256HexRe  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	sigHexRe     = regexp.MustCompile(`^[0-9a-f]{128}$`)
	// Strict SemVer 2.0.0 without leading-zero numeric pre-release identifiers.
	semverRe = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)(?:\.(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*))*)?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)

	allowedCategories = map[string]bool{
		"ai": true, "photos": true, "media": true, "files": true, "documents": true,
		"home": true, "network": true, "passwords": true, "monitoring": true, "tools": true,
	}
	allowedGPU = map[string]bool{
		"none": true, "optional": true, "required": true,
	}
	// Matches acasa-apps/schema/app.schema.json exception kinds.
	allowedExceptionKinds = map[string]bool{
		"privileged":    true,
		"host-network":  true,
		"docker-socket": true,
	}
	allowedSecretFormats = map[string]bool{
		"hex":       true,
		"base64url": true,
		"alphanum":  true,
	}

	reservedEnvExact = map[string]bool{
		"APP_DATA": true, "PATH": true, "HOME": true, "USER": true, "LOGNAME": true,
		"SHELL": true, "TMPDIR": true, "PWD": true, "IFS": true, "ENV": true,
		"HTTP_PROXY": true, "HTTPS_PROXY": true, "ALL_PROXY": true, "NO_PROXY": true,
	}
	reservedEnvPrefixes = []string{
		"ACASA_", "COMPOSE_", "DOCKER_", "LD_", "SSL_", "GODEBUG",
	}
)

// RolloutStage identifies the release wave of a catalogue app version.
type RolloutStage string

const (
	// StageCanary targets the first 5% of servers.
	StageCanary RolloutStage = "canary_5"
	// StageEarly targets the first 5% + next 25% (30% total).
	StageEarly RolloutStage = "early_30"
	// StageFull targets 100% of servers.
	StageFull RolloutStage = "full_100"
)

// SignedEnvelope wraps canonical catalogue index bytes with a detached Ed25519
// signature bound to KeyID.
type SignedEnvelope struct {
	KeyID     string `json:"key_id"`
	Payload   []byte `json:"payload"`   // Raw JSON bytes of Index (base64 in JSON).
	Signature string `json:"signature"` // Lowercase hex-encoded 64-byte Ed25519 signature over domain + KeyID + "\n" + Payload.
}

// Index is the signed root catalogue document listing apps, versions, digests,
// rollout waves, and blocked bad versions.
type Index struct {
	SchemaVersion   int                         `json:"schema_version"`
	Sequence        uint64                      `json:"sequence"`
	IssuedAt        time.Time                   `json:"issued_at"`
	ExpiresAt       time.Time                   `json:"expires_at"`
	Apps            []AppIndexEntry             `json:"apps"`
	BlockedVersions map[string][]BlockedVersion `json:"blocked_versions,omitempty"`
}

// AppIndexEntry indexes one curated app and its signed release versions.
type AppIndexEntry struct {
	ID       string         `json:"id"`
	Versions []ReleaseEntry `json:"versions"`
}

// ReleaseEntry pins a single app version to exact SHA-256 digests and rollout metadata.
type ReleaseEntry struct {
	Version        string       `json:"version"`
	ManifestSHA256 string       `json:"manifest_sha256"`
	ComposeSHA256  string       `json:"compose_sha256"`
	RolloutStage   RolloutStage `json:"rollout_stage"`
	SecurityFix    bool         `json:"security_fix,omitempty"`
	ReleasedAt     time.Time    `json:"released_at"`
}

// BlockedVersion records a withdrawn/bad app version that must never be installed.
type BlockedVersion struct {
	Version  string `json:"version"`
	Reason   string `json:"reason"`
	Advisory string `json:"advisory,omitempty"`
}

// WebEndpoint declares where the gateway reaches the app's web interface.
type WebEndpoint struct {
	Service string `json:"service"`
	Port    int    `json:"port"`
}

// ExtraPort declares a non-gateway port (e.g. AdGuard Home DNS) matching acasa-apps/schema/app.schema.json.
type ExtraPort struct {
	Service  string `json:"service"`
	Port     int    `json:"port"`
	Protocol string `json:"protocol"` // "tcp" or "udp"
	Purpose  string `json:"purpose"`
}

// HealthCheckSpec declares the HTTP health endpoint path checked behind the gateway.
type HealthCheckSpec struct {
	Path string `json:"path"`
}

// ExceptionSpec declares a service-scoped Compose policy exception matching acasa-apps/schema/app.schema.json.
type ExceptionSpec struct {
	Service string `json:"service"`
	Kind    string `json:"kind"` // "privileged", "host-network", or "docker-socket"
	Reason  string `json:"reason"`
}

// SecretSpec declares a server-generated secret injected into the app environment.
type SecretSpec struct {
	Name   string `json:"name"`
	EnvVar string `json:"env_var"`
	Format string `json:"format"` // "hex", "base64url", or "alphanum"
	Bytes  int    `json:"bytes"`  // 16..64 bytes of entropy (128..512 bits)
}

// SettingProperty describes a single property in an app's settings JSON Schema.
type SettingProperty struct {
	Type        string   `json:"type"` // "string", "integer", "boolean"
	EnvVar      string   `json:"env_var"`
	Default     any      `json:"default,omitempty"`
	MinLength   *int     `json:"minLength,omitempty"`
	MaxLength   *int     `json:"maxLength,omitempty"`
	Pattern     string   `json:"pattern,omitempty"`
	Minimum     *int64   `json:"minimum,omitempty"`
	Maximum     *int64   `json:"maximum,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Description string   `json:"description,omitempty"`
}

// SettingsSchema is the strict JSON Schema subset accepted for app.yaml settings.
type SettingsSchema struct {
	Type                 string                     `json:"type"`
	AdditionalProperties *bool                      `json:"additionalProperties,omitempty"`
	Required             []string                   `json:"required,omitempty"`
	Properties           map[string]SettingProperty `json:"properties,omitempty"`
}

// AppManifest represents a verified app.yaml (serialized as canonical JSON)
// aligned with acasa-apps/schema/app.schema.json.
type AppManifest struct {
	Schema              string          `json:"$schema,omitempty"`
	ID                  string          `json:"id"`
	Name                string          `json:"name"`
	Description         string          `json:"description"`
	Category            string          `json:"category"`
	Version             string          `json:"version"`
	Source              string          `json:"source"`
	Maintainers         []string        `json:"maintainers"`
	Example             bool            `json:"example,omitempty"`
	MinimumAcasaVersion string          `json:"minimumAcasaVersion,omitempty"`
	Web                 WebEndpoint     `json:"web"`
	Ports               []ExtraPort     `json:"ports,omitempty"`
	HealthCheck         HealthCheckSpec `json:"healthCheck"`
	Data                []string        `json:"data"`
	MinimumMemoryMB     int             `json:"minimumMemoryMB"`
	GPU                 string          `json:"gpu"`
	NetworkIdentity     bool            `json:"networkIdentity"`
	Settings            *SettingsSchema `json:"settings,omitempty"`
	Secrets             []SecretSpec    `json:"secrets,omitempty"`
	Exceptions          []ExceptionSpec `json:"exceptions,omitempty"`
}

// HasNonGatewayPorts reports whether the app exposes ports outside the gateway
// (meaning data is marked at risk during an update health check).
func (m AppManifest) HasNonGatewayPorts() bool {
	return len(m.Ports) > 0
}

// HasSecurityExceptions reports whether any service in the app requires
// privileged mode, host networking, or Docker socket access.
func (m AppManifest) HasSecurityExceptions() bool {
	return len(m.Exceptions) > 0
}

// ExceptionServices returns the service names explicitly granted exception kind
// ("privileged", "host-network", or "docker-socket") in this signed manifest.
func (m AppManifest) ExceptionServices(kind string) []string {
	var services []string
	for _, ex := range m.Exceptions {
		if ex.Kind == kind {
			services = append(services, ex.Service)
		}
	}
	return services
}

// GeneratedSecrets holds server-generated secret values mapped by EnvVar.
// String, GoString, and LogValue redact all values; MarshalJSON and MarshalText
// refuse serialization so secrets cannot leak accidentally.
type GeneratedSecrets struct {
	values map[string]string
}

// Values returns a fresh copy of the secret env var map.
func (g GeneratedSecrets) Values() map[string]string {
	out := make(map[string]string, len(g.values))
	for k, v := range g.values {
		out[k] = v
	}
	return out
}

// String redacts secret values, printing only env var names.
func (g GeneratedSecrets) String() string {
	keys := make([]string, 0, len(g.values))
	for k := range g.values {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return fmt.Sprintf("GeneratedSecrets{vars:%v, values:<redacted>}", keys)
}

// GoString redacts secret values.
func (g GeneratedSecrets) GoString() string { return g.String() }

// LogValue redacts secret values for slog.
func (g GeneratedSecrets) LogValue() slog.Value {
	keys := make([]string, 0, len(g.values))
	for k := range g.values {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return slog.GroupValue(slog.Any("secret_vars", keys))
}

// MarshalJSON refuses to serialize secret material.
func (GeneratedSecrets) MarshalJSON() ([]byte, error) {
	return nil, errors.New("refusing to serialize GeneratedSecrets to JSON")
}

// MarshalText refuses to serialize secret material.
func (GeneratedSecrets) MarshalText() ([]byte, error) {
	return nil, errors.New("refusing to serialize GeneratedSecrets to text")
}

// VerifyOptions controls catalogue signature, freshness, and anti-rollback checks.
type VerifyOptions struct {
	TrustedKeys map[string]ed25519.PublicKey // KeyID -> Ed25519 public key (catalogue key only!)
	MinSequence uint64                       // Reject indexes with Sequence < MinSequence (always >= 1).
	MaxValidity time.Duration                // Max allowed ExpiresAt - IssuedAt; defaults to DefaultMaxIndexValidity.
	Now         func() time.Time             // Clock for verification and cached-index expiry checks; defaults to time.Now.
}

// VerifiedIndex is an immutable authenticated catalogue index. Every query
// re-checks expiry so cached indexes cannot outlive a withdrawn version.
type VerifiedIndex struct {
	keyID     string
	sequence  uint64
	issuedAt  time.Time
	expiresAt time.Time
	nowFn     func() time.Time
	apps      map[string]map[string]ReleaseEntry
	canonApps map[string]map[string]string // appID -> canonicalVersion -> exactVersion
	blocked   map[string]map[string]BlockedVersion
}

// KeyID returns the authenticated catalogue signing key ID.
func (v *VerifiedIndex) KeyID() string { return v.keyID }

// Sequence returns the verified monotonic catalogue sequence number.
func (v *VerifiedIndex) Sequence() uint64 { return v.sequence }

// ExpiresAt returns when this signed index expires.
func (v *VerifiedIndex) ExpiresAt() time.Time { return v.expiresAt }

// IsExpired reports whether the signed catalogue index has expired at now.
func (v *VerifiedIndex) IsExpired(now time.Time) bool {
	if now.IsZero() {
		now = v.nowFn().UTC()
	}
	return !now.Before(v.expiresAt)
}

// RolloutDecision explains whether a server is eligible for a catalogue release.
type RolloutDecision struct {
	Eligible         bool
	BypassedSecurity bool
	BucketBPS        uint16 // 0..9999 deterministic bucket
	ThresholdBPS     uint16 // 500, 3000, or 10000
	Stage            RolloutStage
}

func signingPreimage(keyID string, payload []byte) []byte {
	msg := make([]byte, 0, len(signatureDomain)+len(keyID)+1+len(payload))
	msg = append(msg, signatureDomain...)
	msg = append(msg, keyID...)
	msg = append(msg, '\n')
	msg = append(msg, payload...)
	return msg
}

// SignIndex signs raw catalogue Index JSON bytes with a domain-separated Ed25519
// signature bound to keyID and wraps them in a SignedEnvelope.
func SignIndex(keyID string, payload []byte, priv ed25519.PrivateKey) (SignedEnvelope, error) {
	if !keyIDRe.MatchString(keyID) {
		return SignedEnvelope{}, errors.New("invalid catalogue signing key ID")
	}
	if len(priv) != ed25519.PrivateKeySize {
		return SignedEnvelope{}, errors.New("invalid Ed25519 private key length")
	}
	if len(payload) == 0 || len(payload) > maxIndexBytes {
		return SignedEnvelope{}, errors.New("invalid catalogue index payload size")
	}
	sig := ed25519.Sign(priv, signingPreimage(keyID, payload))
	return SignedEnvelope{
		KeyID:     keyID,
		Payload:   slices.Clone(payload),
		Signature: hex.EncodeToString(sig),
	}, nil
}

// VerifyIndex verifies the KeyID-bound Ed25519 signature, validity window,
// maximum index lifetime, monotonic sequence >= 1, case-insensitive duplicate
// JSON keys, and structural invariants of a signed catalogue envelope.
func VerifyIndex(env SignedEnvelope, opts VerifyOptions) (*VerifiedIndex, error) {
	if len(opts.TrustedKeys) == 0 {
		return nil, ErrUntrustedKey
	}
	if !keyIDRe.MatchString(env.KeyID) {
		return nil, fmt.Errorf("%w: malformed key_id", ErrUntrustedKey)
	}
	pub, ok := opts.TrustedKeys[env.KeyID]
	if !ok || len(pub) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%w: unknown key_id %q", ErrUntrustedKey, env.KeyID)
	}
	if len(env.Payload) == 0 || len(env.Payload) > maxIndexBytes {
		return nil, fmt.Errorf("%w: invalid payload size", ErrInvalidSignature)
	}
	if !sigHexRe.MatchString(env.Signature) {
		return nil, fmt.Errorf("%w: signature must be 128 lowercase hex chars", ErrInvalidSignature)
	}
	sigBytes, err := hex.DecodeString(env.Signature)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return nil, fmt.Errorf("%w: malformed signature", ErrInvalidSignature)
	}
	if !ed25519.Verify(pub, signingPreimage(env.KeyID, env.Payload), sigBytes) {
		return nil, ErrInvalidSignature
	}

	var idx Index
	if err := decodeStrictJSON(env.Payload, &idx); err != nil {
		return nil, err
	}
	if idx.SchemaVersion != 1 {
		return nil, fmt.Errorf("%w: unsupported schema_version %d", ErrInvalidManifest, idx.SchemaVersion)
	}
	minSeq := max(uint64(1), opts.MinSequence)
	if idx.Sequence < minSeq {
		return nil, fmt.Errorf("%w: got %d < min %d", ErrIndexRollback, idx.Sequence, minSeq)
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()
	maxValidity := opts.MaxValidity
	if maxValidity <= 0 {
		maxValidity = DefaultMaxIndexValidity
	}
	if idx.IssuedAt.IsZero() || idx.ExpiresAt.IsZero() || !idx.ExpiresAt.After(idx.IssuedAt) {
		return nil, fmt.Errorf("%w: invalid issued_at/expires_at", ErrExpiredIndex)
	}
	if idx.ExpiresAt.Sub(idx.IssuedAt) > maxValidity {
		return nil, fmt.Errorf("%w: index validity window %s exceeds max %s", ErrExpiredIndex, idx.ExpiresAt.Sub(idx.IssuedAt), maxValidity)
	}
	// Allow 5-minute clock skew on IssuedAt, strict upper bound on ExpiresAt.
	if now.Before(idx.IssuedAt.Add(-5*time.Minute)) || !now.Before(idx.ExpiresAt) {
		return nil, fmt.Errorf("%w: now=%s valid=%s..%s", ErrExpiredIndex, now.Format(time.RFC3339), idx.IssuedAt.Format(time.RFC3339), idx.ExpiresAt.Format(time.RFC3339))
	}

	appsMap := make(map[string]map[string]ReleaseEntry, len(idx.Apps))
	canonApps := make(map[string]map[string]string, len(idx.Apps))
	for _, entry := range idx.Apps {
		if !isValidAppID(entry.ID) {
			return nil, fmt.Errorf("%w: invalid app id %q", ErrInvalidManifest, entry.ID)
		}
		if _, dup := appsMap[entry.ID]; dup {
			return nil, fmt.Errorf("%w: duplicate app id %q", ErrInvalidManifest, entry.ID)
		}
		vers := make(map[string]ReleaseEntry, len(entry.Versions))
		canon := make(map[string]string, len(entry.Versions))
		for _, rel := range entry.Versions {
			if !isValidSemver(rel.Version) {
				return nil, fmt.Errorf("%w: invalid version %q for %s", ErrInvalidManifest, rel.Version, entry.ID)
			}
			if rel.ReleasedAt.IsZero() {
				return nil, fmt.Errorf("%w: missing released_at for %s@%s", ErrInvalidManifest, entry.ID, rel.Version)
			}
			if !sha256HexRe.MatchString(rel.ManifestSHA256) || !sha256HexRe.MatchString(rel.ComposeSHA256) {
				return nil, fmt.Errorf("%w: invalid SHA-256 digest for %s@%s", ErrInvalidManifest, entry.ID, rel.Version)
			}
			if _, err := stageThresholdBPS(rel.RolloutStage); err != nil {
				return nil, fmt.Errorf("%w: %s@%s: %w", ErrInvalidManifest, entry.ID, rel.Version, err)
			}
			ck := canonicalVersionKey(rel.Version)
			if prev, dup := canon[ck]; dup {
				return nil, fmt.Errorf("%w: duplicate canonical version %s@%s (conflicts with %s)", ErrInvalidManifest, entry.ID, rel.Version, prev)
			}
			vers[rel.Version] = rel
			canon[ck] = rel.Version
		}
		appsMap[entry.ID] = vers
		canonApps[entry.ID] = canon
	}

	blockedMap := make(map[string]map[string]BlockedVersion, len(idx.BlockedVersions))
	for appID, list := range idx.BlockedVersions {
		if !isValidAppID(appID) {
			return nil, fmt.Errorf("%w: invalid blocked app id %q", ErrInvalidManifest, appID)
		}
		bm := make(map[string]BlockedVersion, len(list))
		for _, b := range list {
			if !isValidSemver(b.Version) {
				return nil, fmt.Errorf("%w: invalid blocked version %q for %s", ErrInvalidManifest, b.Version, appID)
			}
			if strings.TrimSpace(b.Reason) == "" || len(b.Reason) > maxTextFieldLen {
				return nil, fmt.Errorf("%w: invalid blocked reason for %s@%s", ErrInvalidManifest, appID, b.Version)
			}
			ck := canonicalVersionKey(b.Version)
			if _, dup := bm[ck]; dup {
				return nil, fmt.Errorf("%w: duplicate blocked version %s@%s", ErrInvalidManifest, appID, b.Version)
			}
			bm[ck] = b
		}
		blockedMap[appID] = bm
	}

	return &VerifiedIndex{
		keyID:     env.KeyID,
		sequence:  idx.Sequence,
		issuedAt:  idx.IssuedAt.UTC(),
		expiresAt: idx.ExpiresAt.UTC(),
		nowFn:     nowFn,
		apps:      appsMap,
		canonApps: canonApps,
		blocked:   blockedMap,
	}, nil
}

// IsBlocked reports whether appID@version (or any SemVer build-metadata /
// case variant of it) is marked bad in the signed index.
func (v *VerifiedIndex) IsBlocked(appID, version string) (BlockedVersion, bool) {
	if bm, ok := v.blocked[appID]; ok {
		if b, found := bm[canonicalVersionKey(version)]; found {
			return b, true
		}
	}
	return BlockedVersion{}, false
}

// LookupRelease looks up an installable release entry, re-checking index
// freshness and ALWAYS refusing any version present in BlockedVersions.
func (v *VerifiedIndex) LookupRelease(appID, version string) (ReleaseEntry, error) {
	if v.IsExpired(v.nowFn().UTC()) {
		return ReleaseEntry{}, ErrExpiredIndex
	}
	if b, blocked := v.IsBlocked(appID, version); blocked {
		return ReleaseEntry{}, fmt.Errorf("%w: %s@%s (%s)", ErrVersionBlocked, appID, version, b.Reason)
	}
	vers, ok := v.apps[appID]
	if !ok {
		return ReleaseEntry{}, fmt.Errorf("%w: app %q", ErrAppNotFound, appID)
	}
	rel, ok := vers[version]
	if !ok {
		return ReleaseEntry{}, fmt.Errorf("%w: %s@%s", ErrAppNotFound, appID, version)
	}
	return rel, nil
}

// Newest returns the newest version of an app that is released to everybody and
// isn't blocked. There is none when the index has expired.
func (v *VerifiedIndex) Newest(appID string) (string, bool) {
	newest := ""
	for version, rel := range v.apps[appID] {
		if _, err := v.LookupRelease(appID, version); err != nil || rel.RolloutStage != StageFull {
			continue
		}
		if newest == "" || semver.Compare("v"+version, "v"+newest) > 0 {
			newest = version
		}
	}
	return newest, newest != ""
}

// AllNewest returns Newest for every app that has one.
func (v *VerifiedIndex) AllNewest() map[string]string {
	out := make(map[string]string, len(v.apps))
	for id := range v.apps {
		if version, ok := v.Newest(id); ok {
			out[id] = version
		}
	}
	return out
}

// VerifyReleasePayloads verifies that the signed index is unexpired, the
// version is not blocked, the raw manifest and compose bytes match the signed
// SHA-256 digests, and the manifest passes all acasa-apps schema & policy rules.
func (v *VerifiedIndex) VerifyReleasePayloads(appID, version string, manifestJSON, composeYAML []byte) (AppManifest, ReleaseEntry, error) {
	rel, err := v.LookupRelease(appID, version)
	if err != nil {
		return AppManifest{}, ReleaseEntry{}, err
	}
	manifest, err := rel.Check(appID, manifestJSON, composeYAML)
	return manifest, rel, err
}

// Entry returns what the list says about a version, also when it is blocked now. It
// is for the files of an app that a server has already.
func (v *VerifiedIndex) Entry(appID, version string) (ReleaseEntry, bool) {
	rel, ok := v.apps[appID][version]
	return rel, ok
}

// Check compares the raw files of this version with their checksums, and then reads
// the manifest.
func (rel ReleaseEntry) Check(appID string, manifestJSON, composeYAML []byte) (AppManifest, error) {
	if len(manifestJSON) == 0 || len(manifestJSON) > maxManifestBytes {
		return AppManifest{}, fmt.Errorf("%w: manifest size out of bounds", ErrInvalidManifest)
	}
	if len(composeYAML) == 0 || len(composeYAML) > maxComposeBytes {
		return AppManifest{}, fmt.Errorf("%w: compose size out of bounds", ErrInvalidManifest)
	}

	mSum := sha256.Sum256(manifestJSON)
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(mSum[:])), []byte(rel.ManifestSHA256)) != 1 {
		return AppManifest{}, fmt.Errorf("%w: manifest digest mismatch for %s@%s", ErrDigestMismatch, appID, rel.Version)
	}
	cSum := sha256.Sum256(composeYAML)
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(cSum[:])), []byte(rel.ComposeSHA256)) != 1 {
		return AppManifest{}, fmt.Errorf("%w: compose digest mismatch for %s@%s", ErrDigestMismatch, appID, rel.Version)
	}

	var manifest AppManifest
	if err := decodeStrictJSON(manifestJSON, &manifest); err != nil {
		return AppManifest{}, err
	}
	if manifest.ID != appID || manifest.Version != rel.Version {
		return AppManifest{}, fmt.Errorf("%w: manifest id/version %s@%s does not match requested %s@%s",
			ErrInvalidManifest, manifest.ID, manifest.Version, appID, rel.Version)
	}
	if err := ValidateManifest(manifest); err != nil {
		return AppManifest{}, err
	}
	return manifest, nil
}

// EvaluateRollout deterministically decides whether a server with serverID
// should receive appID@version under its current rollout stage.
// Expired indexes return ErrExpiredIndex; blocked versions ALWAYS return
// ErrVersionBlocked; security fixes bypass staged rollout.
func (v *VerifiedIndex) EvaluateRollout(serverID, appID, version string) (RolloutDecision, error) {
	rel, err := v.LookupRelease(appID, version)
	if err != nil {
		return RolloutDecision{}, err
	}
	return evaluateReleaseRollout(serverID, appID, rel)
}

func evaluateReleaseRollout(serverID, appID string, rel ReleaseEntry) (RolloutDecision, error) {
	if !serverIDRe.MatchString(serverID) {
		return RolloutDecision{}, fmt.Errorf("%w: serverID must match %s", ErrInvalidRollout, serverIDRe.String())
	}
	if !isValidAppID(appID) || !isValidSemver(rel.Version) {
		return RolloutDecision{}, fmt.Errorf("%w: invalid app/version", ErrInvalidRollout)
	}
	threshold, err := stageThresholdBPS(rel.RolloutStage)
	if err != nil {
		return RolloutDecision{}, err
	}

	h := sha256.New()
	_, _ = h.Write([]byte(rolloutDomain))
	_, _ = h.Write([]byte(serverID))
	_, _ = h.Write([]byte("\n"))
	_, _ = h.Write([]byte(appID))
	_, _ = h.Write([]byte("\n"))
	_, _ = h.Write([]byte(canonicalVersionKey(rel.Version)))
	sum := h.Sum(nil)
	bucket := uint16(binary.BigEndian.Uint64(sum[:8]) % maxRolloutBasisPts) //nolint:gosec // modulo 10000 always fits in uint16

	if rel.SecurityFix {
		return RolloutDecision{
			Eligible:         true,
			BypassedSecurity: true,
			BucketBPS:        bucket,
			ThresholdBPS:     fullRolloutBPS,
			Stage:            rel.RolloutStage,
		}, nil
	}
	return RolloutDecision{
		Eligible:         bucket < threshold,
		BypassedSecurity: false,
		BucketBPS:        bucket,
		ThresholdBPS:     threshold,
		Stage:            rel.RolloutStage,
	}, nil
}

// ValidateManifest validates structural and security invariants of an
// acasa-apps AppManifest, including service-scoped exceptions, non-gateway
// ports, reserved env vars, settings schema defaults/enums, and secret specs.
func ValidateManifest(m AppManifest) error {
	if !isValidAppID(m.ID) {
		return fmt.Errorf("%w: invalid app id %q", ErrInvalidManifest, m.ID)
	}
	if !isValidSemver(m.Version) {
		return fmt.Errorf("%w: invalid version %q", ErrInvalidManifest, m.Version)
	}
	if err := validateSafeText("name", m.Name, 1, maxTextFieldLen); err != nil {
		return err
	}
	if err := validateSafeText("description", m.Description, 1, maxDescriptionLen); err != nil {
		return err
	}
	if !allowedCategories[m.Category] {
		return fmt.Errorf("%w: unsupported category %q", ErrInvalidManifest, m.Category)
	}
	if !strings.HasPrefix(m.Source, "https://") || len(m.Source) > maxTextFieldLen || !isCleanSingleLine(m.Source) {
		return fmt.Errorf("%w: source must be an https:// URL", ErrInvalidManifest)
	}
	if len(m.Maintainers) == 0 || len(m.Maintainers) > 32 {
		return fmt.Errorf("%w: at least one maintainer is required", ErrInvalidManifest)
	}
	seenMaint := make(map[string]bool, len(m.Maintainers))
	for _, maint := range m.Maintainers {
		if !maintainerRe.MatchString(maint) || seenMaint[maint] {
			return fmt.Errorf("%w: invalid or duplicate maintainer %q", ErrInvalidManifest, maint)
		}
		seenMaint[maint] = true
	}
	if m.MinimumAcasaVersion != "" && !minAcasaRe.MatchString(m.MinimumAcasaVersion) {
		return fmt.Errorf("%w: invalid minimumAcasaVersion %q", ErrInvalidManifest, m.MinimumAcasaVersion)
	}
	if !serviceRe.MatchString(m.Web.Service) || m.Web.Port < 1 || m.Web.Port > 65535 {
		return fmt.Errorf("%w: invalid web endpoint %+v", ErrInvalidManifest, m.Web)
	}
	if !strings.HasPrefix(m.HealthCheck.Path, "/") || len(m.HealthCheck.Path) > maxTextFieldLen || !isCleanSingleLine(m.HealthCheck.Path) {
		return fmt.Errorf("%w: invalid healthCheck.path %q", ErrInvalidManifest, m.HealthCheck.Path)
	}
	if m.MinimumMemoryMB < 1 || m.MinimumMemoryMB > 1<<20 {
		return fmt.Errorf("%w: minimumMemoryMB must be >= 1", ErrInvalidManifest)
	}
	if !allowedGPU[m.GPU] {
		return fmt.Errorf("%w: unsupported gpu value %q", ErrInvalidManifest, m.GPU)
	}

	seenData := make(map[string]bool, len(m.Data))
	for _, folder := range m.Data {
		if !dataFolderRe.MatchString(folder) || seenData[folder] {
			return fmt.Errorf("%w: invalid or duplicate data folder %q", ErrInvalidManifest, folder)
		}
		seenData[folder] = true
	}

	if len(m.Ports) > maxExtraPorts {
		return fmt.Errorf("%w: too many extra ports", ErrInvalidManifest)
	}
	type portKey struct {
		port  int
		proto string
	}
	seenPorts := make(map[portKey]bool, len(m.Ports))
	for _, ep := range m.Ports {
		if !serviceRe.MatchString(ep.Service) {
			return fmt.Errorf("%w: invalid extra port service %q", ErrInvalidManifest, ep.Service)
		}
		if ep.Port < 1 || ep.Port > 65535 {
			return fmt.Errorf("%w: invalid extra port %d", ErrInvalidManifest, ep.Port)
		}
		if ep.Protocol != "tcp" && ep.Protocol != "udp" {
			return fmt.Errorf("%w: invalid extra port protocol %q", ErrInvalidManifest, ep.Protocol)
		}
		if err := validateSafeText("port purpose", ep.Purpose, 1, maxTextFieldLen); err != nil {
			return err
		}
		pk := portKey{port: ep.Port, proto: ep.Protocol}
		if seenPorts[pk] {
			return fmt.Errorf("%w: duplicate extra port %d/%s", ErrInvalidManifest, ep.Port, ep.Protocol)
		}
		seenPorts[pk] = true
	}

	if len(m.Exceptions) > maxExceptions {
		return fmt.Errorf("%w: too many exceptions", ErrInvalidManifest)
	}
	type excKey struct {
		service string
		kind    string
	}
	seenExc := make(map[excKey]bool, len(m.Exceptions))
	for _, ex := range m.Exceptions {
		if !serviceRe.MatchString(ex.Service) {
			return fmt.Errorf("%w: invalid exception service %q", ErrInvalidManifest, ex.Service)
		}
		if !allowedExceptionKinds[ex.Kind] {
			return fmt.Errorf("%w: unknown exception kind %q", ErrInvalidManifest, ex.Kind)
		}
		if err := validateSafeText("exception reason", ex.Reason, 1, maxTextFieldLen); err != nil {
			return err
		}
		ek := excKey{service: ex.Service, kind: ex.Kind}
		if seenExc[ek] {
			return fmt.Errorf("%w: duplicate exception %s/%s", ErrInvalidManifest, ex.Service, ex.Kind)
		}
		seenExc[ek] = true
	}

	if len(m.Secrets) > maxGeneratedSecrets {
		return fmt.Errorf("%w: too many secrets", ErrInvalidManifest)
	}
	usedEnvVars := make(map[string]bool, len(m.Secrets))
	seenSecretNames := make(map[string]bool, len(m.Secrets))
	for _, sec := range m.Secrets {
		if err := validateSafeText("secret name", sec.Name, 1, maxSettingKeyLen); err != nil {
			return err
		}
		if seenSecretNames[sec.Name] {
			return fmt.Errorf("%w: duplicate secret name %q", ErrInvalidManifest, sec.Name)
		}
		seenSecretNames[sec.Name] = true
		if err := validateAppEnvVar(sec.EnvVar); err != nil {
			return err
		}
		if usedEnvVars[sec.EnvVar] {
			return fmt.Errorf("%w: duplicate env_var %q", ErrInvalidManifest, sec.EnvVar)
		}
		if !allowedSecretFormats[sec.Format] {
			return fmt.Errorf("%w: unsupported secret format %q", ErrInvalidManifest, sec.Format)
		}
		if sec.Bytes < minSecretBytes || sec.Bytes > maxSecretBytes {
			return fmt.Errorf("%w: secret %s bytes must be %d..%d", ErrInvalidManifest, sec.Name, minSecretBytes, maxSecretBytes)
		}
		usedEnvVars[sec.EnvVar] = true
	}

	if m.Settings != nil {
		if _, err := compileSettingsSchema(*m.Settings, usedEnvVars); err != nil {
			return err
		}
	}
	return nil
}

func compileSettingsSchema(s SettingsSchema, usedEnvVars map[string]bool) (map[string]*regexp.Regexp, error) {
	if s.Type != "object" {
		return nil, fmt.Errorf("%w: settings.type must be 'object'", ErrInvalidManifest)
	}
	if s.AdditionalProperties != nil && *s.AdditionalProperties {
		return nil, fmt.Errorf("%w: settings.additionalProperties must not be true", ErrInvalidManifest)
	}
	if len(s.Properties) > maxSettingsCount {
		return nil, fmt.Errorf("%w: too many settings properties", ErrInvalidManifest)
	}

	compiled := make(map[string]*regexp.Regexp)
	for key, prop := range s.Properties {
		if !settingKeyRe.MatchString(key) {
			return nil, fmt.Errorf("%w: invalid setting key %q", ErrInvalidManifest, key)
		}
		if err := validateAppEnvVar(prop.EnvVar); err != nil {
			return nil, err
		}
		if usedEnvVars[prop.EnvVar] {
			return nil, fmt.Errorf("%w: env_var %q collides with another setting or secret", ErrInvalidManifest, prop.EnvVar)
		}
		usedEnvVars[prop.EnvVar] = true

		switch prop.Type {
		case "string":
			if prop.Minimum != nil || prop.Maximum != nil {
				return nil, fmt.Errorf("%w: setting %q minimum/maximum not valid for string", ErrInvalidManifest, key)
			}
			if prop.MinLength != nil && (*prop.MinLength < 0 || *prop.MinLength > maxSettingValLen) {
				return nil, fmt.Errorf("%w: setting %q invalid minLength", ErrInvalidManifest, key)
			}
			if prop.MaxLength != nil && (*prop.MaxLength < 0 || *prop.MaxLength > maxSettingValLen) {
				return nil, fmt.Errorf("%w: setting %q invalid maxLength", ErrInvalidManifest, key)
			}
			if prop.MinLength != nil && prop.MaxLength != nil && *prop.MinLength > *prop.MaxLength {
				return nil, fmt.Errorf("%w: setting %q minLength > maxLength", ErrInvalidManifest, key)
			}
			if prop.Pattern != "" {
				re, err := compileSafeRegex(prop.Pattern)
				if err != nil {
					return nil, fmt.Errorf("%w: setting %q invalid regex pattern: %w", ErrInvalidManifest, key, err)
				}
				compiled[key] = re
			}
			if len(prop.Enum) > maxEnumValues {
				return nil, fmt.Errorf("%w: setting %q too many enum values", ErrInvalidManifest, key)
			}
			seenEnum := make(map[string]bool, len(prop.Enum))
			for _, ev := range prop.Enum {
				if seenEnum[ev] {
					return nil, fmt.Errorf("%w: setting %q duplicate enum value %q", ErrInvalidManifest, key, ev)
				}
				seenEnum[ev] = true
				if _, err := validateSingleSetting(key, prop, ev, compiled[key]); err != nil {
					return nil, fmt.Errorf("%w: setting %q invalid enum value: %w", ErrInvalidManifest, key, err)
				}
			}

		case "integer":
			if prop.MinLength != nil || prop.MaxLength != nil || prop.Pattern != "" || len(prop.Enum) > 0 {
				return nil, fmt.Errorf("%w: setting %q string keywords not valid for integer", ErrInvalidManifest, key)
			}
			if prop.Minimum != nil && prop.Maximum != nil && *prop.Minimum > *prop.Maximum {
				return nil, fmt.Errorf("%w: setting %q minimum > maximum", ErrInvalidManifest, key)
			}

		case "boolean":
			if prop.MinLength != nil || prop.MaxLength != nil || prop.Pattern != "" || len(prop.Enum) > 0 || prop.Minimum != nil || prop.Maximum != nil {
				return nil, fmt.Errorf("%w: setting %q numeric/string keywords not valid for boolean", ErrInvalidManifest, key)
			}

		default:
			return nil, fmt.Errorf("%w: setting %q unsupported type %q", ErrInvalidManifest, key, prop.Type)
		}

		if prop.Default != nil {
			if _, err := validateSingleSetting(key, prop, prop.Default, compiled[key]); err != nil {
				return nil, fmt.Errorf("%w: setting %q invalid default: %w", ErrInvalidManifest, key, err)
			}
		}
	}

	seenReq := make(map[string]bool, len(s.Required))
	for _, req := range s.Required {
		if _, ok := s.Properties[req]; !ok {
			return nil, fmt.Errorf("%w: required setting %q not declared in properties", ErrInvalidManifest, req)
		}
		if seenReq[req] {
			return nil, fmt.Errorf("%w: duplicate required setting %q", ErrInvalidManifest, req)
		}
		seenReq[req] = true
	}
	return compiled, nil
}

// DecodeSettingsJSON strictly parses a JSON settings object using json.Number
// (preventing float64 precision loss on 64-bit integers) while rejecting
// duplicate keys and trailing data.
func DecodeSettingsJSON(data []byte) (map[string]any, error) {
	if len(data) == 0 || len(data) > maxManifestBytes {
		return nil, fmt.Errorf("%w: settings payload size out of bounds", ErrInvalidSettings)
	}
	if err := checkStrictJSONObject(data); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSettings, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSettings, err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: trailing data after settings JSON", ErrInvalidSettings)
	}
	return out, nil
}

// ValidateAndResolveSettings validates user-supplied settings against the
// manifest's Settings schema, applies defaults, rejects unknown keys and
// explicit JSON nulls, and returns the resulting environment variable map.
func ValidateAndResolveSettings(m AppManifest, input map[string]any) (map[string]string, error) {
	if err := ValidateManifest(m); err != nil {
		return nil, err
	}
	if m.Settings == nil {
		if len(input) > 0 {
			return nil, fmt.Errorf("%w: app accepts no settings", ErrInvalidSettings)
		}
		return map[string]string{}, nil
	}

	usedEnv := make(map[string]bool, len(m.Secrets))
	for _, s := range m.Secrets {
		usedEnv[s.EnvVar] = true
	}
	compiled, err := compileSettingsSchema(*m.Settings, usedEnv)
	if err != nil {
		return nil, err
	}

	for k := range input {
		if _, ok := m.Settings.Properties[k]; !ok {
			return nil, fmt.Errorf("%w: unknown setting %q", ErrInvalidSettings, k)
		}
	}

	requiredSet := make(map[string]bool, len(m.Settings.Required))
	for _, r := range m.Settings.Required {
		requiredSet[r] = true
	}

	env := make(map[string]string, len(m.Settings.Properties))
	for key, prop := range m.Settings.Properties {
		val, provided := input[key]
		if provided && val == nil {
			return nil, fmt.Errorf("%w: setting %q must not be null", ErrInvalidSettings, key)
		}
		if !provided {
			if prop.Default != nil {
				val = prop.Default
			} else if requiredSet[key] {
				return nil, fmt.Errorf("%w: required setting %q is missing", ErrInvalidSettings, key)
			} else {
				continue
			}
		}

		strVal, err := validateSingleSetting(key, prop, val, compiled[key])
		if err != nil {
			return nil, err
		}
		env[prop.EnvVar] = strVal
	}
	return env, nil
}

func validateSingleSetting(key string, prop SettingProperty, val any, compiledRe *regexp.Regexp) (string, error) {
	switch prop.Type {
	case "string":
		s, ok := val.(string)
		if !ok {
			return "", fmt.Errorf("%w: setting %q must be a string", ErrInvalidSettings, key)
		}
		if len(s) > maxSettingValLen {
			return "", fmt.Errorf("%w: setting %q exceeds max length", ErrInvalidSettings, key)
		}
		if !isCleanSingleLine(s) {
			return "", fmt.Errorf("%w: setting %q contains invalid UTF-8 or control/line-break characters", ErrInvalidSettings, key)
		}
		rlen := utf8.RuneCountInString(s)
		if prop.MinLength != nil && rlen < *prop.MinLength {
			return "", fmt.Errorf("%w: setting %q shorter than minLength %d", ErrInvalidSettings, key, *prop.MinLength)
		}
		if prop.MaxLength != nil && rlen > *prop.MaxLength {
			return "", fmt.Errorf("%w: setting %q longer than maxLength %d", ErrInvalidSettings, key, *prop.MaxLength)
		}
		if len(prop.Enum) > 0 && !slices.Contains(prop.Enum, s) {
			return "", fmt.Errorf("%w: setting %q not in allowed enum", ErrInvalidSettings, key)
		}
		if compiledRe != nil && !compiledRe.MatchString(s) {
			return "", fmt.Errorf("%w: setting %q does not match pattern", ErrInvalidSettings, key)
		}
		return s, nil

	case "integer":
		iv, ok := toExactInt64(val)
		if !ok {
			return "", fmt.Errorf("%w: setting %q must be an exact integer", ErrInvalidSettings, key)
		}
		if prop.Minimum != nil && iv < *prop.Minimum {
			return "", fmt.Errorf("%w: setting %q below minimum %d", ErrInvalidSettings, key, *prop.Minimum)
		}
		if prop.Maximum != nil && iv > *prop.Maximum {
			return "", fmt.Errorf("%w: setting %q above maximum %d", ErrInvalidSettings, key, *prop.Maximum)
		}
		return strconv.FormatInt(iv, 10), nil

	case "boolean":
		b, ok := val.(bool)
		if !ok {
			return "", fmt.Errorf("%w: setting %q must be a boolean", ErrInvalidSettings, key)
		}
		return strconv.FormatBool(b), nil

	default:
		return "", fmt.Errorf("%w: unsupported type %q", ErrInvalidSettings, prop.Type)
	}
}

func toExactInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case int32:
		return int64(n), true
	case json.Number:
		iv, err := n.Int64()
		return iv, err == nil
	case float64:
		// Reject beyond IEEE-754's exact integer range (+/- 2^53) to prevent
		// silent precision loss; callers with 64-bit ints should use DecodeSettingsJSON.
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n || math.Abs(n) >= maxExactFloat64Int {
			return 0, false
		}
		return int64(n), true
	default:
		return 0, false
	}
}

// GenerateSecrets creates cryptographically random secrets on the user's server
// for every SecretSpec declared in the manifest, delivering at least 8*spec.Bytes
// bits of entropy for every supported format ("hex", "base64url", "alphanum").
func GenerateSecrets(specs []SecretSpec) (GeneratedSecrets, error) {
	if len(specs) > maxGeneratedSecrets {
		return GeneratedSecrets{}, fmt.Errorf("%w: too many secrets", ErrInvalidManifest)
	}
	values := make(map[string]string, len(specs))
	seenNames := make(map[string]bool, len(specs))
	for _, spec := range specs {
		if err := validateSafeText("secret name", spec.Name, 1, maxSettingKeyLen); err != nil {
			return GeneratedSecrets{}, err
		}
		if seenNames[spec.Name] {
			return GeneratedSecrets{}, fmt.Errorf("%w: duplicate secret name %q", ErrInvalidManifest, spec.Name)
		}
		seenNames[spec.Name] = true
		if err := validateAppEnvVar(spec.EnvVar); err != nil {
			return GeneratedSecrets{}, err
		}
		if _, dup := values[spec.EnvVar]; dup {
			return GeneratedSecrets{}, fmt.Errorf("%w: duplicate secret env_var %q", ErrInvalidManifest, spec.EnvVar)
		}
		if spec.Bytes < minSecretBytes || spec.Bytes > maxSecretBytes {
			return GeneratedSecrets{}, fmt.Errorf("%w: secret %s bytes must be %d..%d", ErrInvalidManifest, spec.Name, minSecretBytes, maxSecretBytes)
		}
		switch spec.Format {
		case "hex":
			buf := make([]byte, spec.Bytes)
			if _, err := rand.Read(buf); err != nil {
				return GeneratedSecrets{}, err
			}
			values[spec.EnvVar] = hex.EncodeToString(buf)
		case "base64url":
			buf := make([]byte, spec.Bytes)
			if _, err := rand.Read(buf); err != nil {
				return GeneratedSecrets{}, err
			}
			values[spec.EnvVar] = base64.RawURLEncoding.EncodeToString(buf)
		case "alphanum":
			// Scale character length so base-62 output carries at least spec.Bytes*8 bits of entropy.
			charLen := int(math.Ceil(float64(spec.Bytes*8) / math.Log2(float64(len(alphanumAlphabet)))))
			s, err := randomAlphaNum(charLen)
			if err != nil {
				return GeneratedSecrets{}, err
			}
			values[spec.EnvVar] = s
		default:
			return GeneratedSecrets{}, fmt.Errorf("%w: unsupported secret format %q", ErrInvalidManifest, spec.Format)
		}
	}
	return GeneratedSecrets{values: values}, nil
}

const alphanumAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

func randomAlphaNum(length int) (string, error) {
	const limit = 256 - (256 % len(alphanumAlphabet)) // 248: uniform rejection sampling
	out := make([]byte, 0, length)
	buf := make([]byte, length*2)
	for len(out) < length {
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		for _, b := range buf {
			if int(b) >= limit {
				continue
			}
			out = append(out, alphanumAlphabet[int(b)%len(alphanumAlphabet)])
			if len(out) == length {
				break
			}
		}
	}
	return string(out), nil
}

// canonicalVersionKey normalizes a SemVer 2.0.0 string for blocklist and
// duplicate-release matching by stripping +build metadata and lowercasing
// pre-release identifiers so 2.0.9+build1 can never evade a block on 2.0.9.
func canonicalVersionKey(version string) string {
	v := strings.TrimSpace(version)
	if idx := strings.IndexByte(v, '+'); idx >= 0 {
		v = v[:idx]
	}
	return strings.ToLower(v)
}

func isValidAppID(id string) bool {
	return len(id) >= 2 && len(id) <= 48 && appIDRe.MatchString(id)
}

func isValidSemver(v string) bool {
	return len(v) > 0 && len(v) <= maxVersionLen && semverRe.MatchString(v)
}

func validateAppEnvVar(name string) error {
	if !envVarRe.MatchString(name) {
		return fmt.Errorf("%w: invalid env_var %q", ErrInvalidManifest, name)
	}
	if reservedEnvExact[name] {
		return fmt.Errorf("%w: env_var %q is reserved by acasa/host", ErrInvalidManifest, name)
	}
	for _, prefix := range reservedEnvPrefixes {
		if strings.HasPrefix(name, prefix) {
			return fmt.Errorf("%w: env_var %q uses reserved prefix %q", ErrInvalidManifest, name, prefix)
		}
	}
	if strings.HasSuffix(name, "_PROXY") {
		return fmt.Errorf("%w: env_var %q is reserved", ErrInvalidManifest, name)
	}
	return nil
}

func validateSafeText(field, s string, minRunes, maxRunes int) error {
	trimmed := strings.TrimSpace(s)
	if !isCleanSingleLine(trimmed) {
		return fmt.Errorf("%w: %s contains invalid UTF-8 or control characters", ErrInvalidManifest, field)
	}
	n := utf8.RuneCountInString(trimmed)
	if n < minRunes || n > maxRunes {
		return fmt.Errorf("%w: %s length %d outside %d..%d", ErrInvalidManifest, field, n, minRunes, maxRunes)
	}
	return nil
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

func compileSafeRegex(pattern string) (*regexp.Regexp, error) {
	if len(pattern) > maxPatternLen || !utf8.ValidString(pattern) {
		return nil, errors.New("pattern too long or invalid UTF-8")
	}
	ast, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return nil, err
	}
	if err := checkRegexComplexity(ast, 0); err != nil {
		return nil, err
	}
	return regexp.Compile(pattern)
}

func checkRegexComplexity(re *syntax.Regexp, repeatFactor int) error {
	if re == nil {
		return nil
	}
	if re.Op == syntax.OpRepeat {
		factor := max(re.Min, re.Max)
		if factor > maxPatternRepeatSum {
			return errors.New("regex repeat count exceeds limit")
		}
		if repeatFactor > 0 && factor > 1 {
			return errors.New("nested counted regex quantifiers are not allowed")
		}
		repeatFactor = max(repeatFactor, factor)
	}
	for _, sub := range re.Sub {
		if err := checkRegexComplexity(sub, repeatFactor); err != nil {
			return err
		}
	}
	return nil
}

func stageThresholdBPS(stage RolloutStage) (uint16, error) {
	switch stage {
	case StageCanary:
		return canaryRolloutBPS, nil
	case StageEarly:
		return earlyRolloutBPS, nil
	case StageFull:
		return fullRolloutBPS, nil
	default:
		return 0, fmt.Errorf("%w: unknown rollout stage %q", ErrInvalidRollout, stage)
	}
}

// decodeStrictJSON parses a root JSON object while rejecting duplicate object
// keys (case-insensitively via strings.EqualFold to defeat encoding/json's
// EqualFold struct-tag matching), excessive nesting depth, unknown fields,
// float64 integer coercion (UseNumber), and trailing tokens.
func decodeStrictJSON(data []byte, dst any) error {
	if err := checkStrictJSONObject(data); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidManifest, err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: trailing data after JSON document", ErrInvalidManifest)
	}
	return nil
}

func checkStrictJSONObject(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidManifest, err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return fmt.Errorf("%w: root JSON value must be an object", ErrInvalidManifest)
	}
	return walkObjectNoDuplicateKeys(dec, 1)
}

func walkNoDuplicateKeys(dec *json.Decoder, depth int) error {
	if depth > maxSchemaDepth {
		return fmt.Errorf("%w: JSON nesting depth exceeds %d", ErrInvalidManifest, maxSchemaDepth)
	}
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidManifest, err)
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		return walkObjectNoDuplicateKeys(dec, depth+1)
	case '[':
		for dec.More() {
			if err := walkNoDuplicateKeys(dec, depth+1); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidManifest, err)
		}
	}
	return nil
}

func walkObjectNoDuplicateKeys(dec *json.Decoder, depth int) error {
	if depth > maxSchemaDepth {
		return fmt.Errorf("%w: JSON nesting depth exceeds %d", ErrInvalidManifest, maxSchemaDepth)
	}
	seen := make([]string, 0, 8)
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidManifest, err)
		}
		key, ok := kTok.(string)
		if !ok {
			return fmt.Errorf("%w: expected string key", ErrInvalidManifest)
		}
		for _, prev := range seen {
			if strings.EqualFold(prev, key) {
				return fmt.Errorf("%w: %q conflicts with %q", ErrDuplicateJSONKey, key, prev)
			}
		}
		seen = append(seen, key)
		if err := walkNoDuplicateKeys(dec, depth); err != nil {
			return err
		}
	}
	if _, err := dec.Token(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidManifest, err)
	}
	return nil
}
