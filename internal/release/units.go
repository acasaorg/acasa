package release

import (
	"errors"
	"io/fs"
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

// InstalledUnits returns the units of acasa that systemd has, the port first.
// Other units can have a name like acasa's, and belong to somebody else.
func (p Paths) InstalledUnits() ([]string, error) {
	us, err := UnitsOf(p.Current)
	if err != nil {
		return nil, err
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
	return slices.DeleteFunc(names, func(name string) bool {
		_, err := os.Lstat(filepath.Join(p.Units, name))
		return errors.Is(err, fs.ErrNotExist)
	}), nil
}

func isService(name string) int {
	if strings.HasSuffix(name, ".service") {
		return 1
	}
	return 0
}
