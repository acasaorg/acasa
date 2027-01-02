package catalogue

import (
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
