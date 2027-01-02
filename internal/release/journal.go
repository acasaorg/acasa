package release

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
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

// Known is false for a step that this version doesn't have. The updater then
// changes nothing.
func (s Step) Known() bool {
	return slices.Contains([]Step{Asked, Copy, Switch, Undo, Undone, Keep}, s)
}

// Journal exists only while an update is open.
type Journal struct {
	ID     string `json:"id"`
	From   string `json:"from"`
	To     string `json:"to"`
	Step   Step   `json:"step"`
	Reason string `json:"reason,omitempty"` // why it goes back
	// Restore is there when the data changes and not the version. An older updater
	// calls such a journal damaged, and touches nothing.
	Restore *Restore `json:"restore,omitempty"`
}

// Result is how the last update ended.
type Result struct {
	ID     string `json:"id"`
	From   string `json:"from"`
	To     string `json:"to"`
	Worked bool   `json:"worked"`
	Reason string `json:"reason,omitempty"`
	// Restored says that this was a restore, and From and To are the same.
	Restored bool      `json:"restored,omitempty"`
	Time     time.Time `json:"time"`
}

const (
	journalFile = "journal.json"
	resultFile  = "result.json"
	// The next update replaces the result above. But acasa-hostd may look only later
	// whether a restore worked, and then the data of apps depends on it.
	restoredFile = "restore-result.json"
)

// JournalPath is where the journal is, for messages.
func JournalPath(updater string) string { return filepath.Join(updater, journalFile) }

// ErrDamaged says that the journal can be read, but means nothing. The updater
// then changes nothing any more, also after a restart.
var ErrDamaged = errors.New("the journal of the update is damaged")

// OpenUpdate returns the journal in the updater's folder, or nil. A damaged one
// is an error, because nobody may start another update over it. The versions are
// names of folders that get deleted, so they must be there.
func OpenUpdate(updater string) (*Journal, error) {
	j, err := readJSON[Journal](filepath.Join(updater, journalFile))
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDamaged, err)
	}
	if j == nil {
		return nil, nil
	}
	if j.check() != nil {
		return nil, fmt.Errorf("%w: it has the versions %q and %q", ErrDamaged, j.From, j.To)
	}
	return j, nil
}

// LastUpdate returns how the last update ended, or nil.
func LastUpdate(updater string) (*Result, error) {
	return readJSON[Result](filepath.Join(updater, resultFile))
}

// Save writes the journal. The update is open from now on.
func (j Journal) Save(updater string) error {
	return writeJSON(filepath.Join(updater, journalFile), j, 0o600)
}

// Begin opens the update and puts the unpacked release in its place. The old
// version runs on until the updater starts.
func (j Journal) Begin(p Paths) error {
	// In this order, a release that nobody wants any more is always in the journal.
	if err := j.Save(p.Updater); err != nil {
		return err
	}
	return Place(p.Release(j.To))
}

// Forget ends an update that the updater never started.
func (j Journal) Forget(p Paths) error {
	if j.Restore != nil { // its version is the one that runs
		return errors.Join(RemoveAll(p.Incoming()), j.Close(p.Updater))
	}
	target := p.Release(j.To)
	return errors.Join(RemoveAll(target), RemoveAll(Staged(target)), j.Close(p.Updater))
}

// RemoveLeftovers deletes what a power cut left behind before an update was open.
// Then nothing says so at the next start of the server. Only for a finished
// installation without an open update.
func (p Paths) RemoveLeftovers(version string) error {
	if used, err := os.Readlink(p.Current); err != nil || used != version {
		return errors.Join(fmt.Errorf("%s doesn't lead to %s. Run the installer again", p.Current, version), err)
	}
	return errors.Join(p.RemoveOtherReleases(version), RemoveAll(p.Incoming()), RemoveOld(p.Updater, filepath.Dir(p.BeforeRestore())), RemoveNewFiles(p.Updater, p.Releases))
}

// Close ends the update.
func (j Journal) Close(updater string) error { return Remove(filepath.Join(updater, journalFile)) }

// LastRestore returns how the last restore ended, or nil.
func LastRestore(updater string) (*Result, error) {
	return readJSON[Result](filepath.Join(updater, restoredFile))
}

// Save writes the result.
func (r Result) Save(updater string) error {
	if r.Restored {
		if err := writeJSON(filepath.Join(updater, restoredFile), r, 0o600); err != nil {
			return err
		}
	}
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
