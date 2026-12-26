// Package testsign signs lists of releases for tests, with keys that everybody
// can calculate from the texts below. So no server may ever trust them: a real
// build has another key or none. Real keys are only made and used by the owner,
// see docs/architecture/releases.md.
package testsign

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"time"

	"github.com/acasaorg/acasa/internal/channel"
)

func key(text string) ed25519.PrivateKey {
	seed := sha256.Sum256([]byte("acasa TEST KEY that nobody may trust: " + text))
	return ed25519.NewKeyFromSeed(seed[:])
}

// Offline takes the place of the offline key.
func Offline() ed25519.PrivateKey { return key("offline") }

// Release takes the place of the release key with this number.
func Release(number uint64) ed25519.PrivateKey { return key("release " + string(rune('0'+number%10))) }

// Public is what a build for tests trusts.
func Public() string {
	return base64.StdEncoding.EncodeToString(Offline().Public().(ed25519.PublicKey))
}

// Sign signs any content, also a wrong one.
func Sign(purpose string, by ed25519.PrivateKey, content any) channel.Signed {
	text, err := json.Marshal(content)
	if err != nil {
		panic(err)
	}
	return channel.Signed{Content: text, Signature: ed25519.Sign(by, append([]byte(purpose), text...))}
}

// KeyFor returns the entry of a release key for all channels, for 90 days.
func KeyFor(number uint64, now time.Time) channel.Key {
	return channel.Key{
		Number: number, Key: Release(number).Public().(ed25519.PublicKey),
		Channels: []string{"stable", "beta", "edge"}, Ends: now.Add(90 * 24 * time.Hour),
	}
}

// File returns a whole release.json, signed by the release key with this number.
func File(number uint64, l channel.List) []byte {
	return Join(Sign(channel.KeyPurpose, Offline(), KeyFor(number, l.Made)), Sign(channel.ListPurpose, Release(number), l))
}

// Join puts two signed parts into a release.json.
func Join(key, list channel.Signed) []byte {
	text, err := json.Marshal(channel.File{Key: key, List: list})
	if err != nil {
		panic(err)
	}
	return text
}
