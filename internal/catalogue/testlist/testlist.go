// Package testlist makes lists of apps for tests.
package testlist

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/acasaorg/acasa/internal/catalogue"
)

// Text returns a list as GitHub has it, also a wrong one.
func Text(index catalogue.Index) []byte {
	text, err := json.Marshal(index)
	if err != nil {
		panic(err)
	}
	return text
}

// OneApp returns a list with one version of one app, for everybody.
func OneApp(number uint64, id, version string, manifest, compose []byte, now time.Time) []byte {
	return Text(catalogue.Index{SchemaVersion: 1, Sequence: number, IssuedAt: now.UTC(), Apps: []catalogue.AppIndexEntry{{
		ID: id,
		Versions: []catalogue.ReleaseEntry{{
			Version: version, ManifestSHA256: Sum(manifest), ComposeSHA256: Sum(compose),
			RolloutStage: catalogue.StageFull, ReleasedAt: now.UTC(),
		}},
	}}})
}

// Sum is the checksum of a file, as the list has it.
func Sum(file []byte) string {
	s := sha256.Sum256(file)
	return hex.EncodeToString(s[:])
}
