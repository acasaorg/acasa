package installer

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// makeFolder also repairs the owner and the rights of an existing folder. A
// link in its place is refused, because it could lead anywhere.
func makeFolder(path string, mode os.FileMode, uid, gid int) error {
	if err := os.Mkdir(path, mode); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY, 0) //nolint:gosec // our own paths
	if err != nil {
		return err
	}
	return errors.Join(f.Chown(uid, gid), f.Chmod(mode), f.Close())
}

// stageRelease copies a release next to its place, unless it is there already.
// placeRelease finishes the work. In between, acasa stops.
func stageRelease(from, target string) error {
	partial := target + ".partial"
	if err := os.RemoveAll(partial); err != nil {
		return err
	}
	if same, err := sameRelease(from, target); err != nil || same {
		return err
	}
	for folder, names := range map[string][]string{"bin": programs, "units": units} {
		if err := os.MkdirAll(filepath.Join(partial, folder), 0o755); err != nil { //nolint:gosec // everybody may read programs
			return err
		}
		mode := os.FileMode(0o644)
		if folder == "bin" {
			mode = 0o755
		}
		for _, name := range names {
			if err := copyFile(filepath.Join(from, folder, name), filepath.Join(partial, folder, name), mode); err != nil {
				return err
			}
		}
	}
	// A strict umask of the caller would lock acasad out of its own program.
	for _, folder := range []string{partial, filepath.Join(partial, "bin"), filepath.Join(partial, "units")} {
		if err := os.Chmod(folder, 0o755); err != nil { //nolint:gosec // everybody may read programs
			return err
		}
	}
	return flush(partial)
}

func placeRelease(target string) error {
	partial := target + ".partial"
	if _, err := os.Lstat(partial); errors.Is(err, fs.ErrNotExist) {
		return nil // the right one is there
	}
	if err := os.RemoveAll(target); err != nil {
		return err
	}
	return replace(partial, target)
}

// sameRelease says whether b has everything of a, and the rights that it needs.
func sameRelease(a, b string) (bool, error) {
	if err := complete(b); err != nil {
		return false, nil //nolint:nilerr // then it isn't
	}
	if ok, err := hasMode(b, 0o755); err != nil || !ok {
		return false, err
	}
	for folder, names := range map[string][]string{"bin": programs, "units": units} {
		if ok, err := hasMode(filepath.Join(b, folder), 0o755); err != nil || !ok {
			return false, err
		}
		mode := os.FileMode(0o644)
		if folder == "bin" {
			mode = 0o755
		}
		for _, name := range names {
			if ok, err := hasMode(filepath.Join(b, folder, name), mode); err != nil || !ok {
				return false, err
			}
			same, err := sameFile(filepath.Join(a, folder, name), filepath.Join(b, folder, name))
			if err != nil || !same {
				return false, err
			}
		}
	}
	return true, nil
}

func hasMode(path string, mode os.FileMode) (bool, error) {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().Perm() == mode, err
}

func sameFile(a, b string) (bool, error) {
	x, err := os.Open(a) //nolint:gosec // our own paths
	if err != nil {
		return false, err
	}
	defer func() { _ = x.Close() }()
	y, err := os.Open(b) //nolint:gosec // our own paths
	if err != nil {
		return false, err
	}
	defer func() { _ = y.Close() }()
	p, q := make([]byte, 1<<16), make([]byte, 1<<16)
	for {
		n, errX := io.ReadFull(x, p)
		m, errY := io.ReadFull(y, q)
		if !bytes.Equal(p[:n], q[:m]) {
			return false, nil
		}
		if errX != nil || errY != nil {
			end := func(err error) bool { return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) }
			if end(errX) && end(errY) {
				return true, nil
			}
			return false, errors.Join(errX, errY)
		}
	}
}

func copyFile(from, to string, mode os.FileMode) error {
	in, err := os.Open(from) //nolint:gosec // our own paths
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	return write(to, in, mode)
}

func writeFile(path string, text []byte, mode os.FileMode) error {
	return write(path, bytes.NewReader(text), mode)
}

// newFiles is the start of the name of a file that isn't in its place yet.
const newFiles = ".acasa-new-"

// removeNewFiles removes what a power cut left behind.
func removeNewFiles() error {
	for _, folder := range []string{home, unitsDir, filepath.Dir(portFile), filepath.Dir(usersFile), filepath.Dir(command)} {
		left, err := filepath.Glob(filepath.Join(folder, newFiles+"*"))
		if err != nil {
			return err
		}
		for _, path := range left {
			if err := remove(path); err != nil {
				return err
			}
		}
	}
	return nil
}

// write replaces a file as a whole: after a power cut, it is the old or the new one.
func write(path string, from io.Reader, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), newFiles+"*")
	if err != nil {
		return err
	}
	_, err = io.Copy(f, from)
	if err := errors.Join(err, f.Chmod(mode), f.Sync(), f.Close()); err != nil {
		return errors.Join(err, os.Remove(f.Name()))
	}
	return replace(f.Name(), path)
}

const managedMarker = "# Managed by acasa."

// isOurUnit says whether a systemd unit or drop-in file carries acasa's marker,
// or isn't there at all. Symlinks and other special files are never ours.
func isOurUnit(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return false, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW, 0) //nolint:gosec // our unit paths
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	head, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return false, err
	}
	first, _, _ := strings.Cut(string(head), "\n")
	return strings.TrimRight(first, "\r") == managedMarker, nil
}

// isOurs says whether the command is acasa's own link, or isn't there at all.
func isOurs(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil || info.Mode()&fs.ModeSymlink == 0 {
		return false, err
	}
	to, err := os.Readlink(path)
	return to == program, err
}

func link(to, path string) error {
	part := filepath.Join(filepath.Dir(path), newFiles+rand.Text())
	if err := os.Symlink(to, part); err != nil {
		return err
	}
	if err := replace(part, path); err != nil {
		return errors.Join(err, remove(part))
	}
	return nil
}

// replace is on the disk when it returns. So after a power cut, no later step is
// there without the earlier ones.
func replace(from, to string) error {
	if err := os.Rename(from, to); err != nil { //nolint:forbidigo // only acasa's own files, which the installer replaces on purpose
		return err
	}
	folder, err := os.Open(filepath.Dir(to))
	if err != nil {
		return err
	}
	return errors.Join(folder.Sync(), folder.Close())
}

func remove(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func removeEmptyDir(path string) error {
	if err := os.Remove(path); err != nil &&
		!errors.Is(err, fs.ErrNotExist) &&
		!errors.Is(err, unix.ENOTEMPTY) &&
		!errors.Is(err, unix.EEXIST) {
		return err
	}
	return nil
}

// flush writes everything on the disks behind these folders.
func flush(folders ...string) error {
	for _, path := range folders {
		f, err := os.Open(path) //nolint:gosec // our own paths
		if err != nil {
			return err
		}
		if err := errors.Join(unix.Syncfs(int(f.Fd())), f.Close()); err != nil { //nolint:gosec // a file number always fits
			return fmt.Errorf("%s can't be saved: %w", path, err)
		}
	}
	return nil
}

// removeReleases keeps the program that is running until everything else is gone.
func removeReleases() error {
	version, err := os.Readlink(current)
	if errors.Is(err, fs.ErrNotExist) {
		return os.RemoveAll(releases)
	}
	if err != nil {
		return err
	}
	if err := removeOthers(releases, filepath.Base(current), version); err != nil {
		return err
	}
	if err := removeOthers(filepath.Join(releases, version), "bin"); err != nil {
		return err
	}
	if err := removeOthers(filepath.Join(releases, version, "bin"), "acasa"); err != nil {
		return err
	}
	return os.RemoveAll(releases)
}

// removeOthers empties a folder except for some names.
func removeOthers(folder string, keep ...string) error {
	entries, err := os.ReadDir(folder)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // a power cut left only a part of the release
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if slices.Contains(keep, e.Name()) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(folder, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// state is what stays known about an installation, also after an uninstall.
type state struct {
	Version  string `json:"version"`  // the version that the data belongs to
	Finished bool   `json:"finished"` // it answered at least once, and wasn't removed
}

func loadState() (state, error) { return readState(stateFile) }

// readState knows nothing when the file is missing or damaged. That is safe:
// acasad itself refuses a database of a newer version.
func readState(path string) (state, error) {
	var s state
	text, err := os.ReadFile(path) //nolint:gosec // our own path
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if json.Unmarshal(text, &s) != nil {
		return state{}, nil //nolint:nilerr // said above
	}
	return s, nil
}

func saveState(s state) error {
	text, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return writeFile(stateFile, append(text, '\n'), 0o644)
}

const portLine = "ListenStream="

func savePort(port int) error {
	if port == defaultPort {
		return remove(portFile)
	}
	if err := os.MkdirAll(filepath.Dir(portFile), 0o755); err != nil { //nolint:gosec // systemd's own rights for it
		return err
	}
	// The empty line removes the port of the unit itself.
	return writeFile(portFile, fmt.Appendf(nil, "%s\n[Socket]\n%s\n%s%d\n", managedMarker, portLine, portLine, port), 0o644)
}

func readPort() (int, error) {
	text, err := os.ReadFile(portFile)
	if errors.Is(err, fs.ErrNotExist) {
		return defaultPort, nil
	}
	if err != nil {
		return 0, err
	}
	return parsePort(string(text))
}

func parsePort(text string) (int, error) {
	for line := range strings.Lines(text) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), portLine); ok && value != "" {
			return strconv.Atoi(value)
		}
	}
	return 0, fmt.Errorf("%s has no port", portFile)
}
