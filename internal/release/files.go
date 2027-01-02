package release

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Changed runs after every change on the disk. Tests use it to stop there, as a
// power cut would.
var Changed = func() {}

// Space runs before every write into a file. Tests use it for a full disk.
var Space = func() error { return nil }

// MakeFolder also repairs the owner and the rights of an existing folder. A
// link in its place is refused, because it could lead anywhere.
func MakeFolder(path string, mode os.FileMode, uid, gid int) error {
	if err := os.Mkdir(path, mode); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY, 0) //nolint:gosec // our own paths
	if err != nil {
		return err
	}
	return errors.Join(f.Chown(uid, gid), f.Chmod(mode), f.Close())
}

// SameFile compares the contents.
func SameFile(a, b string) (bool, error) {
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

// CopyFile is WriteFile with the content of another file.
func CopyFile(from, to string, mode os.FileMode) error {
	in, err := os.Open(from) //nolint:gosec // our own paths
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	return write(to, in, mode)
}

// WriteFile replaces a file as a whole: after a power cut, it is the old or the
// new one.
func WriteFile(path string, text []byte, mode os.FileMode) error {
	return write(path, bytes.NewReader(text), mode)
}

// newFiles is the start of the name of a file that isn't in its place yet.
const newFiles = ".acasa-new-"

// RemoveNewFiles removes what a power cut left behind in these folders.
func RemoveNewFiles(folders ...string) error {
	for _, folder := range folders {
		left, err := filepath.Glob(filepath.Join(folder, newFiles+"*"))
		if err != nil {
			return err
		}
		for _, path := range left {
			if err := Remove(path); err != nil {
				return err
			}
		}
	}
	return nil
}

func write(path string, from io.Reader, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), newFiles+"*")
	if err != nil {
		return err
	}
	if err = Space(); err == nil {
		_, err = io.Copy(f, from)
	}
	if err == nil && mode&0o111 != 0 {
		err = label(f)
	}
	if err := errors.Join(err, f.Chmod(mode), f.Sync(), f.Close()); err != nil {
		return errors.Join(err, os.Remove(f.Name()))
	}
	return Replace(f.Name(), path)
}

// programLabel is what SELinux calls a program. It lets systemd start one only
// with such a label, and files in /var/lib get another.
const programLabel = "system_u:object_r:bin_t:s0"

// HasSELinux says whether SELinux is on, also when it only warns.
func HasSELinux() bool {
	_, err := os.Stat("/sys/fs/selinux/enforce")
	return err == nil
}

// enforced says whether SELinux forbids something, and doesn't only warn.
func enforced() bool {
	text, err := os.ReadFile("/sys/fs/selinux/enforce")
	return err != nil || strings.TrimSpace(string(text)) != "0"
}

// label marks a program, on systems that have labels.
func label(f *os.File) error {
	if !HasSELinux() {
		return nil
	}
	if err := unix.Fsetxattr(int(f.Fd()), "security.selinux", []byte(programLabel+"\x00"), 0); err != nil && enforced() { //nolint:gosec // a file number always fits
		return fmt.Errorf("SELinux doesn't let acasa mark its programs: %w", err)
	}
	return nil
}

// labelled says whether a program still has its label. Without SELinux, none needs one.
func labelled(path string) (bool, error) {
	if !HasSELinux() {
		return true, nil
	}
	text := make([]byte, 256)
	n, err := unix.Lgetxattr(path, "security.selinux", text)
	if !enforced() {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	return strings.Contains(string(text[:n]), ":bin_t:"), nil
}

// Program is where the command leads.
func (p Paths) Program() string { return filepath.Join(p.Current, "bin/acasa") }

// managed is the first line of every file that acasa gives to systemd. Whoever
// replaces or removes one looks for it, also in another version of acasa, so it
// can never change.
const managed = "# Managed by acasa."

// usersLine is the same for the description of the Linux user.
const usersLine = "# The user of acasad. It can't sign in."

// IsOurs says whether a file for systemd is acasa's, or isn't there. A link is
// never acasa's.
func IsOurs(path string) (bool, error) { return startsWith(path, managed) }

// UsersFileIsOurs is IsOurs for the description of the Linux user.
func (p Paths) UsersFileIsOurs() (bool, error) { return startsWith(p.UsersFile, usersLine) }

// SaveUsersFile describes the Linux user of acasad.
func (p Paths) SaveUsersFile() error {
	if err := os.MkdirAll(filepath.Dir(p.UsersFile), 0o755); err != nil { //nolint:gosec // everybody may read it
		return err
	}
	return WriteFile(p.UsersFile, fmt.Appendf(nil, "%s\nu %s - \"acasa\" %s\n", usersLine, Account, p.Core), 0o644)
}

func startsWith(path, line string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return false, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW, 0) //nolint:gosec // our own paths
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	start, err := io.ReadAll(io.LimitReader(f, 4096))
	first, _, _ := strings.Cut(string(start), "\n")
	return strings.TrimSuffix(first, "\r") == line, err
}

// CommandIsOurs says whether the command is acasa's own link, or isn't there.
func (p Paths) CommandIsOurs() (bool, error) {
	info, err := os.Lstat(p.Command)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil || info.Mode()&fs.ModeSymlink == 0 {
		return false, err
	}
	to, err := os.Readlink(p.Command)
	return to == p.Program(), err
}

// Link replaces a link as a whole.
func Link(to, path string) error {
	part := filepath.Join(filepath.Dir(path), newFiles+rand.Text())
	if err := os.Symlink(to, part); err != nil {
		return err
	}
	if err := Replace(part, path); err != nil {
		return errors.Join(err, Remove(part))
	}
	return nil
}

// Replace is on the disk when it returns. So after a power cut, no later step is
// there without the earlier ones.
func Replace(from, to string) error {
	if err := os.Rename(from, to); err != nil { //nolint:forbidigo // only acasa's own files, which the installer replaces on purpose
		return err
	}
	Changed()
	folder, err := os.Open(filepath.Dir(to))
	if err != nil {
		return err
	}
	return errors.Join(folder.Sync(), folder.Close())
}

// Remove succeeds when the file is gone already.
func Remove(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	Changed()
	return nil
}

// RemoveEmpty removes a folder, unless somebody has put something into it.
func RemoveEmpty(folder string) error {
	if err := os.Remove(folder); err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, unix.ENOTEMPTY) && !errors.Is(err, unix.EEXIST) {
		return err
	}
	return nil
}

// Reserve fills a new file, so that its space is there when it is deleted.
func Reserve(path string, size int64) error {
	if err := RemoveAll(path); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // our own path
	if err != nil {
		return err
	}
	// Random, because some disks keep zeros without any space.
	if err = Space(); err == nil {
		_, err = io.CopyN(f, rand.Reader, size)
	}
	return errors.Join(err, f.Sync(), f.Close())
}

// RemoveAll removes a file, a link or a folder with everything in it. It never
// follows a link.
func RemoveAll(path string) error {
	if err := os.RemoveAll(path); err != nil {
		return err
	}
	Changed()
	return nil
}

// clearTime is far more than a few files need.
const clearTime = 10 * time.Second

// Clear takes away whatever has this name, in a folder that a program without
// root rights can write to. A folder there can be so deep or so full that nobody
// can delete it. Then it stays under another name, and nothing waits for it.
func Clear(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return Remove(path)
	}
	away := filepath.Join(filepath.Dir(path), oldFolders+rand.Text())
	if err := Replace(path, away); err != nil {
		return err
	}
	deleteOld(away)
	return nil
}

const oldFolders = ".acasa-old-"

// RemoveOld deletes what Clear didn't finish in these folders, because of a power
// cut or a strange folder.
func RemoveOld(folders ...string) error {
	for _, folder := range folders {
		left, err := filepath.Glob(filepath.Join(folder, oldFolders+"*"))
		if err != nil {
			return err
		}
		for _, path := range left {
			deleteOld(path)
			Changed()
		}
	}
	return nil
}

func deleteOld(away string) {
	deleted := make(chan error, 1)
	go func() { deleted <- os.RemoveAll(away) }()
	select {
	case err := <-deleted:
		if err != nil {
			slog.Warn("a folder that doesn't belong here can't be deleted", "path", away, "error", err)
		}
	case <-time.After(clearTime):
		slog.Warn("a folder that doesn't belong here takes too long to delete", "path", away)
	}
}

// CopyFolder copies a folder that has only files, for root alone.
func CopyFolder(from, to string) error {
	if err := RemoveAll(to); err != nil {
		return err
	}
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	if err := os.Mkdir(to, 0o700); err != nil {
		return err
	}
	for _, e := range entries {
		if err := CopyFile(filepath.Join(from, e.Name()), filepath.Join(to, e.Name()), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// Flush writes everything on the disks behind these folders.
func Flush(folders ...string) error {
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

// Space returns how much is free for an update, and how much it needs: a new
// release, and two copies of the database. An archive comes on top.
func (p Paths) Space() (free, needed int64, err error) {
	var disk unix.Statfs_t
	if err := unix.Statfs(p.Core, &disk); err != nil {
		return 0, 0, err
	}
	needed = MaxSize
	for _, name := range []string{"acasa.db", "acasa.db-wal"} {
		if info, err := os.Lstat(filepath.Join(p.Core, name)); err == nil {
			needed += 2 * info.Size()
		}
	}
	return int64(disk.Bavail) * int64(disk.Bsize), needed, nil //nolint:gosec,unconvert // no disk is that large
}

// RemoveReleases keeps the program that is running until everything else is gone.
func (p Paths) RemoveReleases() error {
	version, err := os.Readlink(p.Current)
	if errors.Is(err, fs.ErrNotExist) {
		return RemoveAll(p.Releases)
	}
	if err != nil {
		return err
	}
	if err := p.RemoveOtherReleases(version); err != nil {
		return err
	}
	if err := removeOthers(p.Release(version), "bin"); err != nil {
		return err
	}
	if err := removeOthers(filepath.Join(p.Release(version), "bin"), "acasa"); err != nil {
		return err
	}
	return RemoveAll(p.Releases)
}

// RemoveOtherReleases keeps one release, and the link to it.
func (p Paths) RemoveOtherReleases(version string) error {
	return removeOthers(p.Releases, filepath.Base(p.Current), version)
}

// Release is the folder of a version.
func (p Paths) Release(version string) string { return filepath.Join(p.Releases, version) }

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
		if err := RemoveAll(filepath.Join(folder, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// State is what stays known about an installation, also after an uninstall.
type State struct {
	Version  string `json:"version"`  // the version that the data belongs to
	Finished bool   `json:"finished"` // it answered at least once, and wasn't removed
}

// LoadState knows nothing when the file is missing or damaged. That is safe:
// acasad itself refuses a database of a newer version.
func (p Paths) LoadState() (State, error) {
	s, err := readJSON[State](p.State)
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return State{}, err
	}
	if s == nil {
		return State{}, nil //nolint:nilerr // said above
	}
	return *s, nil
}

// SaveState replaces the file as a whole.
func (p Paths) SaveState(s State) error { return writeJSON(p.State, s, 0o644) }

// DefaultPort is the one of the unit itself.
const DefaultPort = 80

const portLine = "ListenStream="

// SavePort writes a drop-in file next to the unit, unless it isn't needed.
func (p Paths) SavePort(port int) error {
	if port == DefaultPort {
		return Remove(p.PortFile)
	}
	if err := os.MkdirAll(filepath.Dir(p.PortFile), 0o755); err != nil { //nolint:gosec // systemd's own rights for it
		return err
	}
	// The empty line removes the port of the unit itself.
	return WriteFile(p.PortFile, listenOn(strconv.Itoa(port)), 0o644)
}

func listenOn(address string) []byte {
	return fmt.Appendf(nil, "%s\n[Socket]\n%s\n%s%s\n", managed, portLine, portLine, address)
}

// fromOutside are the units that bring visitors from another network.
var fromOutside = []string{"acasa-tailscale.socket", "acasa-tailscale.service", "acasa-headscale.socket", "acasa-headscale.service"}

// never is a condition that isn't met, so systemd skips the unit.
const never = managed + "\n[Unit]\nConditionPathExists=!/\n"

func (p Paths) skips(unit string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(p.Private)), unit+".d", filepath.Base(p.Private))
}

// OnlyHere lets nobody but this server reach acasad, until Everybody or until the
// server starts again.
func (p Paths) OnlyHere(port int) error {
	files := map[string][]byte{p.Private: listenOn("127.0.0.1:" + strconv.Itoa(port))}
	for _, unit := range fromOutside {
		files[p.skips(unit)] = []byte(never)
	}
	for path, text := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // systemd's own rights for it
			return err
		}
		if err := WriteFile(path, text, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// Everybody ends OnlyHere.
func (p Paths) Everybody() error {
	errs := []error{Remove(p.Private)}
	for _, unit := range fromOutside {
		errs = append(errs, Remove(p.skips(unit)))
	}
	return errors.Join(errs...)
}

// Port returns the port of the web interface.
func (p Paths) Port() (int, error) {
	text, err := os.ReadFile(p.PortFile)
	if errors.Is(err, fs.ErrNotExist) {
		return DefaultPort, nil
	}
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(text)) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), portLine); ok && value != "" {
			return strconv.Atoi(value)
		}
	}
	return 0, fmt.Errorf("%s has no port", p.PortFile)
}

// Locked says whether another program holds the lock. It needs no right to write.
func Locked(path string) (bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0) //nolint:gosec // our own path
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	err = unix.Flock(int(f.Fd()), unix.LOCK_SH|unix.LOCK_NB) //nolint:gosec // a file number always fits
	if errors.Is(err, unix.EWOULDBLOCK) {
		return true, f.Close()
	}
	return false, errors.Join(err, f.Close())
}

// Lock makes sure that only one program does something. Linux lets go of the
// lock when that program ends, however it ends.
func Lock(path string) (unlock func(), free bool, err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600) //nolint:gosec // our own path
	if err != nil {
		return nil, false, err
	}
	err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) //nolint:gosec // a file number always fits
	if errors.Is(err, unix.EWOULDBLOCK) {
		return nil, false, f.Close()
	}
	if err != nil {
		return nil, false, errors.Join(err, f.Close())
	}
	return func() {
		// Closing isn't enough: a program that is just being started still has a copy.
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN) //nolint:gosec // as above
		_ = f.Close()
	}, true, nil
}
