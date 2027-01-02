// Package testlist makes lists of releases for tests.
package testlist

import (
	"encoding/json/v2"

	"github.com/acasaorg/acasa/internal/channel"
)

// File returns a release.json, also a wrong one.
func File(l channel.List) []byte {
	text, err := json.Marshal(l)
	if err != nil {
		panic(err)
	}
	return text
}
