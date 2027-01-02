package channel

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/acasaorg/acasa/internal/release"
)

// SeenFile is the file in the folder of acasa-hostd. It isn't a part of what an
// update brings back, so going back doesn't make an old list good again.
const SeenFile = "releases.json"

type seenFile struct {
	List uint64 `json:"list"`
}

// LoadSeen reads the number that SaveSeen wrote. A damaged file is an error, because
// forgetting it would let somebody show an old list again.
func LoadSeen(path string) (uint64, error) {
	text, err := os.ReadFile(path) //nolint:gosec // our own path
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var s seenFile
	if err := json.Unmarshal(text, &s); err != nil {
		return 0, fmt.Errorf("%s is damaged: %w", path, err)
	}
	return s.List, nil
}

// SaveSeen replaces the file as a whole, for root alone.
func SaveSeen(path string, number uint64) error {
	text, err := json.Marshal(seenFile{List: number})
	if err != nil {
		return err
	}
	return release.WriteFile(path, append(text, '\n'), 0o600)
}
