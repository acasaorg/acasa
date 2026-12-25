// Package brand is the only place that knows the product name and the paths
// built from it. The web interface reads the same brand.json at build time.
package brand

import (
	_ "embed"
	"encoding/json"
	"runtime/debug"
)

//go:embed brand.json
var raw []byte

// Name is the product name shown to people.
var Name = mustName()

func mustName() string {
	var b struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &b); err != nil || b.Name == "" {
		panic("brand.json must hold a name")
	}
	return b.Name
}

// version replaces the one that Go records. Only tests of the update use it:
// make release TEST_VERSION=v99.0.0
var version string

// Version is the version Go recorded in the binary, or "devel" when it was
// built outside a repository.
func Version() string {
	if version != "" {
		return version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return "devel"
	}
	return info.Main.Version
}
