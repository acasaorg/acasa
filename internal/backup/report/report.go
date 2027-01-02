// Package report says how the backups of this server are doing. The command
// writes it, acasa-hostd passes it on, and it has nothing secret in it.
package report

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/acasaorg/acasa/internal/release"
)

// Report is about the backups in the folder that is set up now.
type Report struct {
	SetUp    time.Time `json:"set_up"`
	Good     int       `json:"good"`      // how many backups passed their test
	LastGood time.Time `json:"last_good"` // zero when none did
	LastTry  time.Time `json:"last_try"`
	Problem  Problem   `json:"problem,omitempty"` // of the last try
	Since    time.Time `json:"since"`             // of the first try in a row with a problem
	// IDs of apps that the last good backup doesn't have, or "*" for all of them.
	MissingApps []string `json:"missing_apps,omitempty"`
}

// Problem is why a backup didn't work.
type Problem string

// The problems that somebody can do something about have a name of their own.
const (
	Missing  Problem = "missing"   // the disk isn't connected
	Full     Problem = "full"      // the server or the backup disk
	Damaged  Problem = "damaged"   // what is in the folder
	WrongKey Problem = "wrong_key" // or the folder of another server
	Apps     Problem = "apps"      // the backup is good, but without some of them
	Other    Problem = "other"
)

// Late is how old the last good backup may get. A backup runs every night.
const Late = 48 * time.Hour

// IsLate says whether there has been no good backup for too long. A time in the
// future means that the clock was wrong, and says nothing.
func (r Report) IsLate(now time.Time) bool {
	last := r.LastGood
	if last.IsZero() {
		last = r.SetUp
	}
	return now.Sub(last) > Late
}

func path(hostd string) string { return filepath.Join(hostd, "backup-status.json") }

// Save replaces the report.
func Save(hostd string, r Report) error {
	text, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return release.WriteFile(path(hostd), append(text, '\n'), 0o600)
}

// Load returns nil when no backups are set up.
func Load(hostd string) (*Report, error) {
	f, err := os.OpenFile(path(hostd), os.O_RDONLY|unix.O_NOFOLLOW, 0) //nolint:gosec // our own path
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var r Report
	if err := json.NewDecoder(io.LimitReader(f, 64<<10)).Decode(&r); err != nil {
		return nil, fmt.Errorf("the report about the backups is damaged: %w", err)
	}
	return &r, nil
}
