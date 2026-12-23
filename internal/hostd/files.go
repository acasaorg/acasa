package hostd

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// replaceJSON replaces a file as a whole. After a power cut, either the old or
// the new content is there, never a mix and never nothing.
func replaceJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".new-*") // only root can read it
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return errors.Join(err, os.Remove(f.Name()))
	}
	if err := os.Rename(f.Name(), path); err != nil { //nolint:forbidigo // replacing our own file is the point
		return errors.Join(err, os.Remove(f.Name()))
	}
	return syncFolder(filepath.Dir(path))
}

// removeFile succeeds when the file is already gone.
func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return syncFolder(filepath.Dir(path))
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path) //nolint:gosec // always one of our own files
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func syncFolder(path string) error {
	d, err := os.Open(path) //nolint:gosec // always our own folder
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
