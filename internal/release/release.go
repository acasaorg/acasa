// Package release knows where acasa lives on a server, what belongs to one
// release, and how to replace files so that a power cut leaves the old one or
// the new one. The updater uses it, so it needs nothing but the standard
// library and golang.org/x/sys.
package release

import (
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

// Paths says where everything is. docs/design/2026-12-24-installation.md has the
// owners, the rights and the reasons.
type Paths struct {
	Home     string // everything that changes
	Releases string
	Current  string // a link to the release that runs
	Core     string // the only folder that acasad can write to
	Hostd    string
	Apps     string // root-only parent of per-app data folders
	Updater  string
	State    string // which version the data belongs to
	Config   string
	Units    string
	// OtherUnits have the units of packages. One of acasa with the same name would
	// hide it.
	OtherUnits []string
	PortFile   string
	UsersFile  string
	Command    string
	Lock       string // held while an update runs
	HostSocket string // of acasa-hostd
	Alone      string // held while a command of "acasa" changes the installation
	Runtime    string // units until the next start of the server
	Private    string // while it exists, only this server reaches acasad
}

// At returns the paths below a folder. It is "/" on a server, and another one
// in tests.
func At(root string) Paths {
	home, units := filepath.Join(root, "var/lib/acasa"), filepath.Join(root, "etc/systemd/system")
	return Paths{
		Home:       home,
		Releases:   filepath.Join(home, "releases"),
		Current:    filepath.Join(home, "releases/current"),
		Core:       filepath.Join(home, "core"),
		Hostd:      filepath.Join(home, "hostd"),
		Apps:       filepath.Join(home, "apps"),
		Updater:    filepath.Join(home, "updater"),
		State:      filepath.Join(home, "installation.json"),
		Config:     filepath.Join(root, "etc/acasa"),
		Units:      units,
		OtherUnits: []string{filepath.Join(root, "usr/local/lib/systemd/system"), filepath.Join(root, "usr/lib/systemd/system")},
		PortFile:   filepath.Join(units, "acasad.socket.d/port.conf"),
		UsersFile:  filepath.Join(root, "etc/sysusers.d/acasa.conf"),
		Command:    filepath.Join(root, "usr/local/bin/acasa"),
		Lock:       filepath.Join(root, "run/acasa-updater.lock"),
		HostSocket: filepath.Join(root, "run/acasa/hostd.sock"),
		Alone:      filepath.Join(root, "run/acasa-install.lock"),
		Runtime:    filepath.Join(root, "run/systemd/system"),
		// In /run, so a power cut removes it. systemd sorts these by name, so this
		// one comes after port.conf, and after what an administrator has added.
		Private: filepath.Join(root, "run/systemd/system/acasad.socket.d/zzz-acasa-private.conf"),
	}
}

// Account is the Linux user of acasad.
const Account = "acasa"

// SocketUnit holds the port of the web interface.
const SocketUnit = "acasad.socket"

// The units that replace and repair the others. They change last, and only
// after an update has worked.
const (
	UpdateUnit  = "acasa-update.service"
	RecoverUnit = "acasa-recover.service"
)

// DownloadUnit hands a downloaded archive to "acasa update". A unit of its own
// goes on while acasa-hostd is replaced.
const DownloadUnit = "acasa-get-update.service"

// AskForDownloadUnit is for acasa-hostd, which has no right to start units.
// acasa-get-update.path sees the file, and starts DownloadUnit once.
func AskForDownloadUnit(hostd string) error {
	return os.WriteFile(filepath.Join(hostd, "start-update"), []byte(time.Now().Format(time.RFC3339)+"\n"), 0o600)
}

// Downloads is where acasa-hostd collects an archive, inside its own folder.
func Downloads(hostd string) string { return filepath.Join(hostd, "download") }

// Archive is the name of one that is complete and right. Its version is in the
// name, because somebody has to be told also when it can't be unpacked.
func Archive(hostd, version string) string {
	return filepath.Join(Downloads(hostd), version+archiveEnd)
}

const archiveEnd = ".tar.gz"

// Downloaded finds the archive that waits to be installed.
func Downloaded(hostd string) (path, version string, err error) {
	entries, err := os.ReadDir(Downloads(hostd))
	if err != nil {
		return "", "", err
	}
	for _, e := range entries {
		if version, ok := strings.CutSuffix(e.Name(), archiveEnd); ok && versionText.MatchString(version) {
			return Archive(hostd, version), version, nil
		}
	}
	return "", "", errors.New("no downloaded version waits")
}

// What every release has. A newer one may have more. acasa-filed isn't here: it
// has no use yet, and going back must never fail because of a program that
// nothing needs.
var (
	programs = []string{"acasa", "acasa-hostd", "acasa-updater", "acasad"}
	units    = []string{"acasad.service", SocketUnit, "acasa-hostd.service", UpdateUnit, RecoverUnit}
	folders  = []string{"bin", "units"}
)

const versionFile = "version"

var (
	programName = regexp.MustCompile(`^acasa[a-z0-9-]*$`)
	unitName    = regexp.MustCompile(`^acasa[a-z0-9-]*@?\.(service|socket|timer|path|slice|target)$`) // with @, a template
	shareName   = regexp.MustCompile(`^share(/[0-9A-Za-z_@+][0-9A-Za-z_@+.-]*)+$`)
	// It is the name of a folder, too.
	versionText = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+([.+-][0-9A-Za-z.+-]*)?$`)
)

// Whole checks that a folder has everything that each release needs.
func Whole(release string) error {
	for folder, names := range map[string][]string{"bin": programs, "units": units} {
		for _, name := range names {
			info, err := os.Lstat(filepath.Join(release, folder, name))
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("%s is not a file", name)
			}
		}
	}
	return nil
}

// Version checks that a folder has a whole release for this processor, and
// returns its version.
func Version(release string) (string, error) {
	if err := Whole(release); err != nil {
		return "", err
	}
	text, err := os.ReadFile(filepath.Join(release, versionFile)) //nolint:gosec // our own path
	if err != nil {
		return "", err
	}
	version := strings.TrimSpace(string(text))
	if !versionText.MatchString(version) {
		return "", fmt.Errorf("%q is not a version", version)
	}
	if err := marked(release); err != nil {
		return "", err
	}
	return version, forThisProcessor(filepath.Join(release, "bin"))
}

// forThisProcessor looks at every program in a folder. A script fits everywhere,
// but the command and the updater have to be programs.
func forThisProcessor(folder string) error {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return err
	}
	want := map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64}[runtime.GOARCH]
	for _, e := range entries {
		f, err := elf.Open(filepath.Join(folder, e.Name()))
		var format *elf.FormatError
		if (errors.As(err, &format) || errors.Is(err, io.EOF)) && e.Name() != "acasa" && e.Name() != "acasa-updater" {
			continue
		}
		if err != nil {
			return fmt.Errorf("%s: %w", e.Name(), err)
		}
		if err := f.Close(); err != nil {
			return err
		}
		if f.Machine != want {
			return fmt.Errorf("%s is for another processor (%s)", e.Name(), f.Machine)
		}
	}
	return nil
}

// mayHave says whether a release can have this file. Everything else in an
// archive is a mistake or an attack.
func mayHave(name string) bool {
	folder, file := path.Split(name)
	switch folder {
	case "":
		return file == versionFile
	case "bin/":
		return programName.MatchString(file)
	case "units/":
		return unitName.MatchString(file)
	}
	return shareName.MatchString(name) // whatever later versions need
}

func modeOf(name string) os.FileMode {
	if strings.HasPrefix(name, "bin/") {
		return 0o755
	}
	return 0o644
}

// files lists what a release has, such as bin/acasad.
func files(release string) ([]string, error) {
	names := []string{versionFile}
	for _, folder := range folders {
		entries, err := os.ReadDir(filepath.Join(release, folder))
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			name := folder + "/" + e.Name()
			if !mayHave(name) || !e.Type().IsRegular() {
				return nil, fmt.Errorf("%s doesn't belong to a release", name)
			}
			names = append(names, name)
		}
	}
	err := filepath.WalkDir(filepath.Join(release, "share"), func(path string, e fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // most releases have none
		}
		if err != nil || e.IsDir() {
			return err
		}
		name, err := filepath.Rel(release, path)
		if err == nil && (!mayHave(name) || !e.Type().IsRegular()) {
			err = fmt.Errorf("%s doesn't belong to a release", name)
		}
		names = append(names, name)
		return err
	})
	return names, err
}

// foldersOf returns every folder that these files are in, and their own.
func foldersOf(names []string) []string {
	all := []string{"."}
	for _, name := range names {
		for folder := path.Dir(name); folder != "."; folder = path.Dir(folder) {
			if !slices.Contains(all, folder) {
				all = append(all, folder)
			}
		}
	}
	return all
}

// Staged is a release that waits next to its place.
func Staged(target string) string { return target + ".partial" }

// Stage copies a release next to its place, unless it is there already. Place
// finishes the work. In between, acasa stops.
func Stage(from, target string) error {
	if err := RemoveAll(Staged(target)); err != nil {
		return err
	}
	if same, err := sameRelease(from, target); err != nil || same {
		return err
	}
	names, err := files(from)
	if err != nil {
		return err
	}
	return fill(target, func(add func(name string, from io.Reader) error) error {
		for _, name := range names {
			if err := func() error {
				f, err := os.Open(filepath.Join(from, name)) //nolint:gosec // our own paths
				if err != nil {
					return err
				}
				defer func() { _ = f.Close() }()
				return add(name, f)
			}(); err != nil {
				return err
			}
		}
		return nil
	})
}

func fill(target string, each func(add func(name string, from io.Reader) error) error) error {
	partial := Staged(target)
	if err := RemoveAll(partial); err != nil {
		return err
	}
	for _, folder := range folders {
		if err := os.MkdirAll(filepath.Join(partial, folder), 0o755); err != nil { //nolint:gosec // everybody may read programs
			return err
		}
	}
	var names []string
	if err := each(func(name string, from io.Reader) error {
		names = append(names, name)
		if err := os.MkdirAll(filepath.Join(partial, path.Dir(name)), 0o755); err != nil { //nolint:gosec // the same
			return err
		}
		return write(filepath.Join(partial, name), from, modeOf(name))
	}); err != nil {
		return errors.Join(err, RemoveAll(partial))
	}
	// A strict umask of the caller would lock acasad out of its own program.
	for _, folder := range foldersOf(names) {
		if err := os.Chmod(filepath.Join(partial, folder), 0o755); err != nil { //nolint:gosec // everybody may read programs
			return err
		}
	}
	return Flush(partial)
}

// Place puts a staged release in its place, if there is one.
func Place(target string) error {
	if _, err := os.Lstat(Staged(target)); errors.Is(err, fs.ErrNotExist) {
		return nil // the right one is there
	}
	if err := RemoveAll(target); err != nil {
		return err
	}
	return Replace(Staged(target), target)
}

func hasMode(path string, mode os.FileMode) (bool, error) {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().Perm() == mode, err
}

// sameRelease says whether b has everything of a, and the rights that it needs.
func sameRelease(a, b string) (bool, error) {
	names, err := files(a)
	if err != nil {
		return false, err
	}
	if others, err := files(b); err != nil || !slices.Equal(names, others) {
		return false, nil //nolint:nilerr // then it isn't
	}
	for _, folder := range foldersOf(names) {
		if ok, err := hasMode(filepath.Join(b, folder), 0o755); err != nil || !ok {
			return false, err
		}
	}
	for _, name := range names {
		if ok, err := hasMode(filepath.Join(b, name), modeOf(name)); err != nil || !ok {
			return false, err
		}
		if same, err := SameFile(filepath.Join(a, name), filepath.Join(b, name)); err != nil || !same {
			return false, err
		}
		if strings.HasPrefix(name, "bin/") {
			if ok, err := labelled(filepath.Join(b, name)); err != nil || !ok {
				return false, err
			}
		}
	}
	return true, nil
}

// PlaceUpdater replaces the updater and its two units by those of a release.
func (p Paths) PlaceUpdater(release string) error {
	if err := CopyFile(filepath.Join(release, "bin/acasa-updater"), filepath.Join(p.Updater, "acasa-updater"), 0o755); err != nil {
		return err
	}
	for _, unit := range []string{UpdateUnit, RecoverUnit} {
		if err := p.PlaceUnit(release, unit); err != nil {
			return err
		}
	}
	return nil
}
