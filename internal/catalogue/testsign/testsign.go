// Package testsign signs app catalogues for tests using a deterministic key
// that anybody can compute. Production builds must never trust it; make release
// checks that no shipped binary embeds its public half.
package testsign

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/acasaorg/acasa/internal/catalogue"
)

// KeyID is the catalogue signing key_id used by test-signed envelopes.
const KeyID = catalogue.TestKeyID

// Private returns the deterministic Ed25519 private key for test catalogues.
func Private() ed25519.PrivateKey {
	seed := sha256.Sum256([]byte("acasa TEST CATALOGUE KEY that nobody may trust"))
	return ed25519.NewKeyFromSeed(seed[:])
}

// Public returns the base64-encoded public half of Private.
func Public() string {
	return base64.StdEncoding.EncodeToString(Private().Public().(ed25519.PublicKey))
}

// TrustedKeys returns a TrustedKeys map containing only the test key.
func TrustedKeys() map[string]ed25519.PublicKey {
	return map[string]ed25519.PublicKey{
		KeyID: Private().Public().(ed25519.PublicKey),
	}
}

// SignRelease builds and signs a single-app catalogue SignedEnvelope JSON for
// manifestJSON and composeYAML using Private.
func SignRelease(seq uint64, appID, version string, manifestJSON, composeYAML []byte, now time.Time) ([]byte, error) {
	mSum := sha256.Sum256(manifestJSON)
	cSum := sha256.Sum256(composeYAML)
	idx := catalogue.Index{
		SchemaVersion: 1,
		Sequence:      seq,
		IssuedAt:      now.UTC(),
		ExpiresAt:     now.UTC().Add(7 * 24 * time.Hour),
		Apps: []catalogue.AppIndexEntry{{
			ID: appID,
			Versions: []catalogue.ReleaseEntry{{
				Version:        version,
				ManifestSHA256: hex.EncodeToString(mSum[:]),
				ComposeSHA256:  hex.EncodeToString(cSum[:]),
				RolloutStage:   catalogue.StageFull,
				ReleasedAt:     now.UTC(),
			}},
		}},
	}
	return SignIndexJSON(idx)
}

// SignIndexJSON marshals idx, signs it with Private, and returns the marshaled
// SignedEnvelope JSON bytes.
func SignIndexJSON(idx catalogue.Index) ([]byte, error) {
	payload, err := json.Marshal(idx)
	if err != nil {
		return nil, err
	}
	env, err := catalogue.SignIndex(KeyID, payload, Private())
	if err != nil {
		return nil, err
	}
	return json.Marshal(env)
}
