package hostd

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/acasaorg/acasa/internal/release"
)

// These functions are for the command that restores a backup. It runs as root
// while acasa-hostd runs, so none of them changes what acasa-hostd uses.

// Admins returns the accounts that may prove something to acasa-hostd. Without
// any, waiting says whether the server has a setup code, or damaged files.
func Admins(dir string) (accounts []string, waiting bool) {
	v := vault{dir: dir}
	var c savedAdmins
	err := readJSON(v.path(credentialsFile), &c)
	if err == nil {
		err = c.check()
	}
	if err == nil {
		return slices.Sorted(maps.Keys(c.Admins)), false
	}
	if errors.Is(err, fs.ErrNotExist) {
		_, err = v.readSetup()
		if err == nil {
			return nil, true
		}
	}
	slog.Debug("no admin counts", "error", err)
	return nil, false
}

// StateForRestore fills the folder to with what acasa-hostd gets besides a
// restored database: everything that it has now, except for the admins. They come
// from kept, a folder from before an earlier restore. Without it, the server waits
// for its owner, and this returns the setup code.
func StateForRestore(dir, kept, to string) (code string, err error) {
	next := filepath.Join(to, filepath.Dir(credentialsFile))
	if err := os.Mkdir(next, 0o700); err != nil {
		return "", err
	}
	from := filepath.Join(dir, filepath.Dir(credentialsFile))
	entries, err := os.ReadDir(from)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	admins := filepath.Base(credentialsFile)
	for _, e := range entries {
		if e.Name() == admins {
			continue
		}
		if !e.Type().IsRegular() {
			return "", fmt.Errorf("%s doesn't belong into %s", e.Name(), from)
		}
		if err := release.CopyFile(filepath.Join(from, e.Name()), filepath.Join(next, e.Name()), 0o600); err != nil {
			return "", err
		}
	}
	if kept == "" {
		return (&vault{dir: to}).newCode()
	}
	err = release.CopyFile(filepath.Join(kept, admins), filepath.Join(next, admins), 0o600)
	if errors.Is(err, fs.ErrNotExist) { // they were lost then, too
		return "", nil
	}
	return "", err
}
