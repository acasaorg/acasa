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

// LoadSeen reads the numbers that Save wrote. A damaged file is an error, because
// forgetting them would let somebody show an old list again.
func LoadSeen(path string) (Seen, error) {
	text, err := os.ReadFile(path) //nolint:gosec // our own path
	if errors.Is(err, fs.ErrNotExist) {
		return Seen{}, nil
	}
	if err != nil {
		return Seen{}, err
	}
	var s Seen
	if err := json.Unmarshal(text, &s); err != nil {
		return Seen{}, fmt.Errorf("%s is damaged: %w", path, err)
	}
	return s, nil
}

// Save replaces the file as a whole, for root alone.
func (s Seen) Save(path string) error {
	text, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return release.WriteFile(path, append(text, '\n'), 0o600)
}
