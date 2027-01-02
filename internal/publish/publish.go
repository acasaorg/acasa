// Package publish changes the lists on the branches "releases" that every server
// reads. docs/architecture/releases.md has the steps. Only the owner publishes.
package publish

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/acasaorg/acasa/internal/catalogue"
	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/release"
)

// Archives measures the archives of a version, by processor.
func Archives(folder, version string) (map[string]channel.Archive, error) {
	archives := map[string]channel.Archive{}
	for _, processor := range []string{"amd64", "arm64"} {
		f, err := os.Open(filepath.Join(folder, channel.ArchiveName(version, processor))) //nolint:gosec // a tool for the owner
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		sum := sha256.New()
		size, err := io.Copy(sum, f)
		if err := errors.Join(err, f.Close()); err != nil {
			return nil, err
		}
		archives[processor] = channel.Archive{Size: size, SHA256: hex.EncodeToString(sum.Sum(nil))}
	}
	if len(archives) == 0 {
		return nil, fmt.Errorf("there is no archive of %s in %s", version, folder)
	}
	return archives, nil
}

// News reads what is new, one <language>.txt for each language.
func News(folder string) (map[string]string, error) {
	files, err := filepath.Glob(filepath.Join(folder, "*.txt"))
	if err != nil {
		return nil, err
	}
	news := map[string]string{}
	for _, file := range files {
		text, err := os.ReadFile(file) //nolint:gosec // the same
		if err != nil {
			return nil, err
		}
		news[strings.TrimSuffix(filepath.Base(file), ".txt")] = strings.TrimSpace(string(text))
	}
	if news["en"] == "" {
		return nil, fmt.Errorf("%s needs an en.txt that says what is new", folder)
	}
	return news, nil
}

// channels says who gets to know a version. The stable one that ends a beta is for
// the servers of that beta, too.
func channels(version string) []string {
	switch of := channel.Of(version); of {
	case "":
		return nil
	case "stable":
		return []string{"stable", "beta"}
	default:
		return []string{of}
	}
}

// Version adds a release to the lists in folder.
func Version(folder string, r channel.Release) error {
	if len(channels(r.Version)) == 0 {
		return fmt.Errorf("%q is no version for other servers. Was the tag missing, or a file changed?", r.Version)
	}
	for _, name := range channels(r.Version) {
		err := change(folder, name, r.Date, func(l *channel.List) error {
			for _, old := range l.Releases {
				// A beta that is further on doesn't stop a fix for the stable version.
				ahead := semver.Compare(old.Version, r.Version) >= 0
				if ahead && (channel.Of(old.Version) == channel.Of(r.Version) || channel.Of(r.Version) != "stable") {
					return fmt.Errorf("%s has %s already, and a new version must be higher", name, old.Version)
				}
			}
			l.Releases = append(l.Releases, r)
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Withdraw says that nobody should use a version any more.
func Withdraw(folder, version string, now time.Time) error {
	if len(channels(version)) == 0 {
		return fmt.Errorf("%q is no version", version)
	}
	for _, name := range channels(version) {
		err := change(folder, name, now, func(l *channel.List) error {
			if l.IsWithdrawn(version) || !slices.ContainsFunc(l.Releases, func(r channel.Release) bool { return r.Version == version }) {
				return fmt.Errorf("%s has no %s that can be withdrawn", name, version)
			}
			l.Withdrawn = append(l.Withdrawn, version)
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Script is what the address for a first installation shows: the one of the newest
// version that somebody may use. A beta has it only until there is a stable version.
// When nothing is left, nothing gets installed.
func Script(folder string) error {
	script := []byte("#!/bin/sh\necho 'acasa was not installed: there is no version at the moment. Please try again in some days.' >&2\nexit 1\n")
	for _, name := range []string{"stable", "beta"} {
		text, err := os.ReadFile(filepath.Join(folder, name, "release.json")) //nolint:gosec // the same
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		l, err := channel.Read(text, name)
		if err != nil {
			return err
		}
		best := ""
		for _, r := range l.Releases {
			if !l.IsWithdrawn(r.Version) && (best == "" || semver.Compare(r.Version, best) > 0) {
				best = r.Version
			}
		}
		if best != "" {
			if script, err = os.ReadFile(filepath.Join(folder, ScriptOf(best))); err != nil { //nolint:gosec // the same
				return err
			}
			break
		}
	}
	return write(filepath.Join(folder, "install.sh"), script)
}

// ScriptOf is where the branch keeps the script of each version.
func ScriptOf(version string) string { return filepath.Join("scripts", version+".sh") }

func change(folder, name string, now time.Time, edit func(*channel.List) error) error {
	path := filepath.Join(folder, name, "release.json")
	list := &channel.List{Channel: name}
	old, err := os.ReadFile(path) //nolint:gosec // the same
	switch {
	case err == nil:
		if list, err = channel.Read(old, name); err != nil {
			return err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if err := edit(list); err != nil {
		return err
	}
	list.Number++
	list.Made = now.UTC().Truncate(time.Second)
	text, err := lines(list)
	if err != nil {
		return err
	}
	if _, err := channel.Read(text, name); err != nil { // as every server will
		return err
	}
	return write(path, text)
}

// Apps adds the versions of these apps that the list doesn't have yet.
func Apps(folder string, bundle catalogue.StoreBundle, ids []string, now time.Time) error {
	return changeApps(folder, now, func(index *catalogue.Index) error {
		added := false
		for _, id := range ids {
			i := slices.IndexFunc(bundle.Apps, func(a catalogue.StoreApp) bool { return a.App.ID == id })
			if i < 0 {
				return fmt.Errorf("there is no app %q", id)
			}
			one, err := addApp(folder, index, bundle.Apps[i], now)
			if err != nil {
				return fmt.Errorf("%s: %w", id, err)
			}
			added = added || one
		}
		if !added {
			return errors.New("the list has all of these versions already")
		}
		return nil
	})
}

func changeApps(folder string, now time.Time, edit func(*catalogue.Index) error) error {
	path := filepath.Join(folder, "index.json")
	index := catalogue.Index{SchemaVersion: 1}
	old, err := os.ReadFile(path) //nolint:gosec // the same
	switch {
	case err == nil:
		if _, err := catalogue.ReadIndex(old, 1); err != nil {
			return err
		}
		if err := json.Unmarshal(old, &index); err != nil {
			return err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if err := edit(&index); err != nil {
		return err
	}
	index.Sequence++
	index.IssuedAt = now
	text, err := lines(index)
	if err != nil {
		return err
	}
	if _, err := catalogue.ReadIndex(text, index.Sequence); err != nil { // as every server will
		return err
	}
	return write(path, text)
}

// Block says that no server should install or update to a version of an app.
func Block(folder, id, version, reason string, now time.Time) error {
	return changeApps(folder, now, func(index *catalogue.Index) error {
		has := func(a catalogue.AppIndexEntry) bool {
			return a.ID == id && slices.ContainsFunc(a.Versions, func(r catalogue.ReleaseEntry) bool { return r.Version == version })
		}
		if !slices.ContainsFunc(index.Apps, has) {
			return fmt.Errorf("the list has no %s %s", id, version)
		}
		if index.BlockedVersions == nil {
			index.BlockedVersions = map[string][]catalogue.BlockedVersion{}
		}
		index.BlockedVersions[id] = append(index.BlockedVersions[id], catalogue.BlockedVersion{Version: version, Reason: reason})
		return nil
	})
}

func addApp(folder string, index *catalogue.Index, app catalogue.StoreApp, now time.Time) (added bool, _ error) {
	manifest, err := app.Manifest()
	if err != nil {
		return false, err
	}
	compose, version := []byte(app.ComposeYAML), app.App.Version
	entry := catalogue.ReleaseEntry{
		Version: version, ManifestSHA256: sum(manifest), ComposeSHA256: sum(compose),
		RolloutStage: catalogue.StageFull, ReleasedAt: now,
	}
	if _, err := entry.Check(app.App.ID, manifest, compose); err != nil {
		return false, err
	}
	i := slices.IndexFunc(index.Apps, func(a catalogue.AppIndexEntry) bool { return a.ID == app.App.ID })
	if i < 0 {
		i, index.Apps = len(index.Apps), append(index.Apps, catalogue.AppIndexEntry{ID: app.App.ID})
	}
	for _, old := range index.Apps[i].Versions {
		if old.Version != version {
			continue
		}
		if old.ManifestSHA256 != entry.ManifestSHA256 || old.ComposeSHA256 != entry.ComposeSHA256 {
			return false, fmt.Errorf("%s is out already with other files. Servers that have it would refuse to start it, so this needs a new version", version)
		}
		return false, nil
	}
	index.Apps[i].Versions = append(index.Apps[i].Versions, entry)
	to := filepath.Join(folder, app.App.ID, version)
	return true, errors.Join(write(filepath.Join(to, "manifest.json"), manifest), write(filepath.Join(to, "compose.yaml"), compose))
}

func sum(file []byte) string {
	s := sha256.Sum256(file)
	return hex.EncodeToString(s[:])
}

// lines is JSON that shows in a diff what has changed.
func lines(v any) ([]byte, error) {
	var text bytes.Buffer
	e := json.NewEncoder(&text)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	err := e.Encode(v)
	return text.Bytes(), err
}

func write(path string, text []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	return release.WriteFile(path, text, 0o600)
}
