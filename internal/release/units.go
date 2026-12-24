package release

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Units are what a release gives to systemd, without the updater's own two. What
// lets visitors or the clock start something comes last.
type Units []Unit

// Unit is one of them.
type Unit struct {
	Name   string
	starts bool // by itself, with the server
}

// UnitsOf reads the units of a release. One that is gone has none.
func UnitsOf(release string) (Units, error) {
	entries, err := os.ReadDir(filepath.Join(release, "units"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil // deleted already
	}
	if err != nil {
		return nil, err
	}
	var services, others Units
	for _, e := range entries {
		name := e.Name()
		if !unitName.MatchString(name) || name == UpdateUnit || name == RecoverUnit {
			continue
		}
		text, err := os.ReadFile(filepath.Join(release, "units", name)) //nolint:gosec // our own path
		if err != nil {
			return nil, err
		}
		u := readUnit(name, string(text))
		if strings.HasSuffix(name, ".service") {
			services = append(services, u)
		} else {
			others = append(others, u)
		}
	}
	return append(services, others...), nil
}

// readUnit finds out what an update has to know. A template such as
// acasa-filed@.service never runs under that name, and a job that a timer starts
// has no [Install] section.
func readUnit(name, text string) Unit {
	installs := slices.ContainsFunc(strings.Split(text, "\n"), func(line string) bool { return strings.TrimSpace(line) == "[Install]" })
	return Unit{Name: name, starts: installs && !strings.Contains(name, "@")}
}

// All returns every name.
func (us Units) All() []string { return us.names(func(Unit) bool { return true }) }

// Starting returns those that start with the server.
func (us Units) Starting() []string { return us.names(func(u Unit) bool { return u.starts }) }

// Core says whether acasa is of no use without this unit. Any other one may have
// nothing to do on a server, and end.
func Core(unit string) bool { return slices.Contains(units, unit) }

func (us Units) names(want func(Unit) bool) []string {
	var names []string
	for _, u := range us {
		if want(u) {
			names = append(names, u.Name)
		}
	}
	return names
}

// ToStop returns what stops these units: the port first, or the next visitor
// would start acasad again. For a template, that is everything made from it. A
// slice stays, because stopping it kills whatever is inside, such as apps. And so
// does "acasa update", which has started the updater and waits for its end.
func ToStop(names []string) []string {
	names = slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		return strings.HasSuffix(name, ".slice") || name == DownloadUnit
	})
	slices.Reverse(names)
	for i, name := range names {
		names[i] = strings.Replace(name, "@.", "@*.", 1)
	}
	return names
}

// marked checks that acasa will know the units of a release again.
func marked(release string) error {
	us, err := UnitsOf(release)
	if err != nil {
		return err
	}
	for _, name := range append(us.All(), UpdateUnit, RecoverUnit) {
		if ours, err := IsOurs(filepath.Join(release, "units", name)); err != nil {
			return err
		} else if !ours {
			return fmt.Errorf("%s doesn't begin with %q", name, managed)
		}
	}
	return nil
}

// ForeignUnits returns the files that are in the way of these releases, because
// somebody else has made them.
func (p Paths) ForeignUnits(releases ...string) ([]string, error) {
	names := slices.Clone(units)
	for _, release := range releases {
		us, err := UnitsOf(release)
		if err != nil {
			return nil, err
		}
		names = append(names, us.All()...)
	}
	slices.Sort(names)
	var foreign []string
	for _, name := range slices.Compact(names) {
		path := filepath.Join(p.Units, name)
		if ours, err := IsOurs(path); err != nil {
			return nil, err
		} else if !ours {
			foreign = append(foreign, path)
		}
		for _, folder := range p.OtherUnits {
			path := filepath.Join(folder, name)
			if _, err := os.Lstat(path); err == nil {
				foreign = append(foreign, path)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
		}
	}
	return foreign, nil
}

// PlaceUnit gives a unit of a release to systemd. It never replaces a file of
// somebody else. The commands refuse to start with one there, so it is new.
func (p Paths) PlaceUnit(release, name string) error {
	path := filepath.Join(p.Units, name)
	if ours, err := IsOurs(path); err != nil {
		return err
	} else if !ours {
		slog.Warn("a unit stays as it is, because it isn't acasa's", "path", path)
		return nil
	}
	return CopyFile(filepath.Join(release, "units", name), path, 0o644)
}

// InstalledUnits returns the units of acasa that systemd has, the port first.
// Others have the name of one, and belong to somebody else.
func (p Paths) InstalledUnits() (ours, others []string, err error) {
	us, err := UnitsOf(p.Current)
	if err != nil {
		return nil, nil, err
	}
	names := us.All()
	for _, name := range units { // also when the release is damaged
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	slices.SortStableFunc(names, func(a, b string) int {
		return isService(b) - isService(a)
	})
	slices.Reverse(names)
	for _, name := range names {
		path := filepath.Join(p.Units, name)
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if own, err := IsOurs(path); err != nil {
			return nil, nil, err
		} else if own {
			ours = append(ours, name)
		} else {
			others = append(others, name)
		}
	}
	return ours, others, nil
}

func isService(name string) int {
	if strings.HasSuffix(name, ".service") {
		return 1
	}
	return 0
}
