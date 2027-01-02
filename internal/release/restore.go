package release

import (
	"errors"
	"path/filepath"
	"time"
)

// Restore is in the journal when acasa stays as it is and only gets other data.
// docs/design/2027-01-02-restore-in-the-updater.md has what is true on the disk in
// each step.
type Restore struct {
	// NewState says that the admins of acasa-hostd are replaced, too: its folder
	// state, and setup.json, which has the code for a server without an owner.
	NewState bool `json:"new_state,omitempty"`
	// Admins is what acasa-hostd must say about the admins afterwards. Empty means
	// the same as before.
	Admins string `json:"admins,omitempty"`
	// What was there before, known from the step Switch on.
	HadDatabase bool `json:"had_database,omitempty"`
	HadState    bool `json:"had_state,omitempty"`
	HadSetup    bool `json:"had_setup,omitempty"`
	// What acasa-hostd said about the admins before.
	Before string `json:"before,omitempty"`
}

// Before describes the data from before a restore.
type Before struct {
	Time     time.Time `json:"time"`
	Version  string    `json:"version"`
	Admins   string    `json:"admins"`
	Database bool      `json:"database"`
	State    bool      `json:"state"` // the restore replaced the state of acasa-hostd
}

const beforeFile = "before.json"

// Incoming is where the new data waits for the updater: acasa.db and maybe
// acasa.db-wal, as the user of acasad, and with NewState the folder state and
// maybe setup.json. acasa-hostd deletes a code as soon as it finds an admin, so it
// can't wait in its own place.
func (p Paths) Incoming() string { return filepath.Join(p.Updater, "incoming") }

// Aside is where the updater keeps the data from before until the new one works.
func (p Paths) Aside() string { return filepath.Join(p.Updater, "aside") }

// BeforeRestore keeps the data from before the last restore, for --undo.
func (p Paths) BeforeRestore() string { return filepath.Join(p.Home, "backup/before-restore") }

// LoadBefore returns nil when there is nothing to go back to.
func LoadBefore(folder string) (*Before, error) {
	return readJSON[Before](filepath.Join(folder, beforeFile))
}

// Save writes the description into the folder with the data.
func (b Before) Save(folder string) error {
	return writeJSON(filepath.Join(folder, beforeFile), b, 0o600)
}

func (j Journal) check() error {
	if !versionText.MatchString(j.From) || !versionText.MatchString(j.To) || (j.From == j.To) != (j.Restore != nil) {
		return errors.New("its versions don't fit")
	}
	return nil
}
