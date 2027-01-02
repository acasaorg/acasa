package catalogue

import (
	"crypto/ed25519"
	"encoding/base64"
)

// TestKeyID is the key_id paired with the test-only catalogue signing key.
const TestKeyID = "acasa-catalogue-test-1"

// catalogueKey is the base64-encoded Ed25519 public key trusted for signed app
// catalogues. Production builds leave it empty until real catalogue signing
// keys exist; test builds inject the deterministic test key via -ldflags when
// TEST_SITE is set.
var (
	catalogueKeyID = TestKeyID
	catalogueKey   string
)

// TrustedKeys returns the compiled-in trusted catalogue public keys, or nil
// when this build trusts no catalogue key yet.
func TrustedKeys() map[string]ed25519.PublicKey {
	if catalogueKey == "" {
		return nil
	}
	pub, err := base64.StdEncoding.DecodeString(catalogueKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		panic("catalogue: the trusted catalogue key of this build is damaged")
	}
	return map[string]ed25519.PublicKey{catalogueKeyID: ed25519.PublicKey(pub)}
}
