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

// Each channel counts its own lists, and a server that leaves a beta changes channel.
type seenFile struct {
	Lists map[string]uint64 `json:"lists"`
}

// LoadSeen reads the number that SaveSeen wrote for a channel. A damaged file is an
// error, because forgetting it would let somebody show an old list again.
func LoadSeen(path, channel string) (uint64, error) {
	s, err := readSeen(path)
	return s.Lists[channel], err
}

// SaveSeen replaces the file as a whole, for root alone.
func SaveSeen(path, channel string, number uint64) error {
	s, err := readSeen(path)
	if err != nil {
		return err
	}
	if s.Lists == nil {
		s.Lists = map[string]uint64{}
	}
	s.Lists[channel] = number
	text, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return release.WriteFile(path, append(text, '\n'), 0o600)
}

func readSeen(path string) (s seenFile, _ error) {
	text, err := os.ReadFile(path) //nolint:gosec // our own path
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(text, &s); err != nil {
		return seenFile{}, fmt.Errorf("%s is damaged: %w", path, err)
	}
	return s, nil
}
