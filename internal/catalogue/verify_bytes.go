package catalogue

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"maps"
)

const maxEnvelopeBytes = 512 << 10

// DecodeEnvelope strictly parses a JSON-encoded SignedEnvelope, rejecting
// duplicate keys, unknown fields, and trailing tokens.
func DecodeEnvelope(raw []byte) (SignedEnvelope, error) {
	if len(raw) == 0 || len(raw) > maxEnvelopeBytes {
		return SignedEnvelope{}, fmt.Errorf("%w: envelope size out of bounds", ErrInvalidSignature)
	}
	var env SignedEnvelope
	if err := decodeStrictJSON(raw, &env); err != nil {
		return SignedEnvelope{}, fmt.Errorf("%w: %w", ErrInvalidSignature, err)
	}
	return env, nil
}

// VerifyIndexBytes strictly decodes a JSON SignedEnvelope and verifies its
// Ed25519 signature, validity window, monotonic sequence, and structure.
func VerifyIndexBytes(raw []byte, opts VerifyOptions) (*VerifiedIndex, error) {
	env, err := DecodeEnvelope(raw)
	if err != nil {
		return nil, err
	}
	return VerifyIndex(env, opts)
}

// BlockedMap returns a copy of all blocked versions in this verified index,
// keyed by appID -> canonicalVersion -> reason, so callers can persist newly
// learned withdrawals across offline restarts.
func (v *VerifiedIndex) BlockedMap() map[string]map[string]string {
	if len(v.blocked) == 0 {
		return nil
	}
	out := make(map[string]map[string]string, len(v.blocked))
	for appID, vers := range v.blocked {
		m := make(map[string]string, len(vers))
		for canonVer, b := range vers {
			m[canonVer] = b.Reason
		}
		out[appID] = m
	}
	return out
}

// CanonicalVersion returns the normalized version key used for blocklist lookup.
func CanonicalVersion(version string) string {
	return canonicalVersionKey(version)
}

// VerifyStoredRelease re-verifies previously stored signed catalogue files on
// disk for an already-installed app during an offline restart. It verifies the
// Ed25519 signature BEFORE parsing the payload, validates the manifest and
// SHA-256 digests, and intentionally skips ExpiresAt and global MinSequence
// checks so offline home servers can restart already-installed apps.
// Callers must still check any persisted newer blocklist before starting.
func VerifyStoredRelease(envRaw, manifestRaw, composeRaw []byte, trustedKeys map[string]ed25519.PublicKey, appID, version string) (AppManifest, ReleaseEntry, error) {
	if len(trustedKeys) == 0 {
		return AppManifest{}, ReleaseEntry{}, ErrUntrustedKey
	}
	env, err := DecodeEnvelope(envRaw)
	if err != nil {
		return AppManifest{}, ReleaseEntry{}, err
	}
	if !keyIDRe.MatchString(env.KeyID) {
		return AppManifest{}, ReleaseEntry{}, fmt.Errorf("%w: malformed key_id", ErrUntrustedKey)
	}
	pub, ok := trustedKeys[env.KeyID]
	if !ok || len(pub) != ed25519.PublicKeySize {
		return AppManifest{}, ReleaseEntry{}, fmt.Errorf("%w: unknown key_id %q", ErrUntrustedKey, env.KeyID)
	}
	if len(env.Payload) == 0 || len(env.Payload) > maxIndexBytes {
		return AppManifest{}, ReleaseEntry{}, fmt.Errorf("%w: invalid payload size", ErrInvalidSignature)
	}
	if !sigHexRe.MatchString(env.Signature) {
		return AppManifest{}, ReleaseEntry{}, fmt.Errorf("%w: signature must be 128 lowercase hex chars", ErrInvalidSignature)
	}
	sigBytes, err := hex.DecodeString(env.Signature)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return AppManifest{}, ReleaseEntry{}, fmt.Errorf("%w: malformed signature", ErrInvalidSignature)
	}
	// Cryptographic verification ALWAYS runs before parsing env.Payload.
	if !ed25519.Verify(pub, signingPreimage(env.KeyID, env.Payload), sigBytes) {
		return AppManifest{}, ReleaseEntry{}, ErrInvalidSignature
	}

	var idx Index
	if err := decodeStrictJSON(env.Payload, &idx); err != nil {
		return AppManifest{}, ReleaseEntry{}, err
	}
	if idx.SchemaVersion != 1 || idx.Sequence < 1 {
		return AppManifest{}, ReleaseEntry{}, fmt.Errorf("%w: invalid stored catalogue header", ErrInvalidManifest)
	}
	// Check if the stored envelope itself blocks this version.
	ck := canonicalVersionKey(version)
	for _, b := range idx.BlockedVersions[appID] {
		if canonicalVersionKey(b.Version) == ck {
			return AppManifest{}, ReleaseEntry{}, fmt.Errorf("%w: %s@%s (%s)", ErrVersionBlocked, appID, version, b.Reason)
		}
	}

	var rel ReleaseEntry
	found := false
	for _, app := range idx.Apps {
		if app.ID != appID {
			continue
		}
		for _, r := range app.Versions {
			if r.Version == version {
				rel = r
				found = true
				break
			}
		}
		break
	}
	if !found {
		return AppManifest{}, ReleaseEntry{}, fmt.Errorf("%w: %s@%s", ErrAppNotFound, appID, version)
	}
	if !sha256HexRe.MatchString(rel.ManifestSHA256) || !sha256HexRe.MatchString(rel.ComposeSHA256) {
		return AppManifest{}, ReleaseEntry{}, fmt.Errorf("%w: invalid SHA-256 digest", ErrInvalidManifest)
	}
	if len(manifestRaw) == 0 || len(manifestRaw) > maxManifestBytes {
		return AppManifest{}, ReleaseEntry{}, fmt.Errorf("%w: manifest size out of bounds", ErrInvalidManifest)
	}
	if len(composeRaw) == 0 || len(composeRaw) > maxComposeBytes {
		return AppManifest{}, ReleaseEntry{}, fmt.Errorf("%w: compose size out of bounds", ErrInvalidManifest)
	}
	mSum := sha256.Sum256(manifestRaw)
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(mSum[:])), []byte(rel.ManifestSHA256)) != 1 {
		return AppManifest{}, ReleaseEntry{}, fmt.Errorf("%w: manifest digest mismatch for %s@%s", ErrDigestMismatch, appID, version)
	}
	cSum := sha256.Sum256(composeRaw)
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(cSum[:])), []byte(rel.ComposeSHA256)) != 1 {
		return AppManifest{}, ReleaseEntry{}, fmt.Errorf("%w: compose digest mismatch for %s@%s", ErrDigestMismatch, appID, version)
	}
	var manifest AppManifest
	if err := decodeStrictJSON(manifestRaw, &manifest); err != nil {
		return AppManifest{}, ReleaseEntry{}, err
	}
	if manifest.ID != appID || manifest.Version != version {
		return AppManifest{}, ReleaseEntry{}, fmt.Errorf("%w: manifest id/version mismatch", ErrInvalidManifest)
	}
	if err := ValidateManifest(manifest); err != nil {
		return AppManifest{}, ReleaseEntry{}, err
	}
	return manifest, rel, nil
}

// MergeBlocked merges src into dst (creating dst if nil).
func MergeBlocked(dst, src map[string]map[string]string) map[string]map[string]string {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = make(map[string]map[string]string, len(src))
	}
	for appID, vers := range src {
		if dst[appID] == nil {
			dst[appID] = make(map[string]string, len(vers))
		}
		maps.Copy(dst[appID], vers)
	}
	return dst
}
