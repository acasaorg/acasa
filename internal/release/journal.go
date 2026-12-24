package release

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Step is how far an update is. docs/design/2026-12-24-self-update.md has what is
// true on the disk in each of them.
type Step string

// The steps of an update.
const (
	Asked  Step = "asked"  // nothing has happened yet
	Copy   Step = "copy"   // the copy of the data may be incomplete, the rest is untouched
	Switch Step = "switch" // the copy is complete, the rest can be old, new or mixed
	Undo   Step = "undo"   // going back has begun. A copy that is missing is in its place already
	Undone Step = "undone" // the old version is back, and may have changed its data since
	Keep   Step = "keep"   // the new version works. There is no way back
)

// Journal exists only while an update is open.
type Journal struct {
	ID     string `json:"id"`
	From   string `json:"from"`
	To     string `json:"to"`
	Step   Step   `json:"step"`
	Reason string `json:"reason,omitempty"` // why it goes back
}

// Result is how the last update ended.
type Result struct {
	ID     string    `json:"id"`
	From   string    `json:"from"`
	To     string    `json:"to"`
	Worked bool      `json:"worked"`
	Reason string    `json:"reason,omitempty"`
	Time   time.Time `json:"time"`
}

const (
	journalFile = "journal.json"
	resultFile  = "result.json"
)

// OpenUpdate returns the journal in the updater's folder, or nil. A damaged one
// is an error, because nobody may start another update over it.
func OpenUpdate(updater string) (*Journal, error) {
	return readJSON[Journal](filepath.Join(updater, journalFile))
}

// LastUpdate returns how the last update ended, or nil.
func LastUpdate(updater string) (*Result, error) {
	return readJSON[Result](filepath.Join(updater, resultFile))
}

// Save writes the journal. The update is open from now on.
func (j Journal) Save(updater string) error {
	return writeJSON(filepath.Join(updater, journalFile), j, 0o600)
}

// Close ends the update.
func (j Journal) Close(updater string) error { return Remove(filepath.Join(updater, journalFile)) }

// Save writes the result.
func (r Result) Save(updater string) error {
	return writeJSON(filepath.Join(updater, resultFile), r, 0o600)
}

func readJSON[T any](path string) (*T, error) {
	text, err := os.ReadFile(path) //nolint:gosec // our own path
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	v := new(T)
	if err := json.Unmarshal(text, v); err != nil {
		return nil, err
	}
	return v, nil
}

func writeJSON(path string, v any, mode os.FileMode) error {
	text, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return WriteFile(path, append(text, '\n'), mode)
}
