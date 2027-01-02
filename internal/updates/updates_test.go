package updates

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/release"
)

const oldVersion, newVersion = "v1.0.0", "v1.1.0"

// server pretends systemd and the programs of both versions, on real files.
type server struct {
	t       *testing.T
	p       release.Paths
	broken  bool   // the new version doesn't work
	state   string // what the old version says about the admins
	after   string // what the new one says
	silent  bool   // the old version doesn't answer
	updater string // what the new updater says
	refused string // the unit of the new updater that fails
	running []string

	savedLater bool // the old version is back, and somebody has changed something
}

const savedLater = "saved later"

func newServer(t *testing.T, broken bool) *server {
	t.Helper()
	s := &server{t: t, p: release.At(t.TempDir()), broken: broken, state: "ready", after: "ready", updater: "acasa-updater " + newVersion}
	for _, folder := range []string{s.p.Core, s.p.Hostd + "/state", s.p.Updater, s.p.Units, s.p.Runtime, filepath.Dir(s.p.Lock)} {
		s.must(os.MkdirAll(folder, 0o700))
	}
	for version, units := range map[string]string{
		oldVersion: "acasad.service acasad.socket acasa-hostd.service acasa-gone.service",
		newVersion: "acasad.service acasad.socket acasa-hostd.service acasa-fresh.socket acasa-filed@.service acasa-filed@.socket acasa-job.service acasa-job.timer",
	} {
		for _, unit := range append(strings.Fields(units), release.UpdateUnit, release.RecoverUnit) {
			s.write(s.p.Release(version)+"/units/"+unit, s.unitText(unit, version))
		}
		for _, program := range []string{"acasa", "acasa-filed", "acasa-hostd", "acasa-updater", "acasad"} {
			s.write(s.p.Release(version)+"/bin/"+program, version)
		}
	}
	s.must(os.Symlink(oldVersion, s.p.Current))
	s.must(s.p.SaveState(release.State{Version: oldVersion, Finished: true}))
	units, err := release.UnitsOf(s.p.Release(oldVersion))
	s.must(err)
	for _, unit := range append(units.All(), release.UpdateUnit, release.RecoverUnit) {
		s.write(s.p.Units+"/"+unit, s.unitText(unit, oldVersion))
	}
	s.write(s.p.Updater+"/acasa-updater", oldVersion)
	s.write(s.p.Core+"/acasa.db", oldVersion)
	s.write(s.p.Core+"/acasa.db-wal", oldVersion)
	s.write(s.p.Hostd+"/state/admins", oldVersion)
	s.write(s.p.Hostd+"/audit.jsonl", "start")
	s.must(release.Journal{ID: "one", From: oldVersion, To: newVersion, Step: release.Asked}.Save(s.p.Updater))
	s.running = units.All()
	return s
}

// unitText makes a unit that starts with the server, except for templates and jobs.
func (s *server) unitText(name, version string) string {
	version = "# Managed by acasa.\n# " + version
	switch {
	case name == release.UpdateUnit:
		return version + "\n[Service]\nExecStart=" + s.p.Updater + "/acasa-updater run\n"
	case name == release.RecoverUnit:
		return version + "\n[Service]\nExecStart=" + s.p.Updater + "/acasa-updater recover\n[Install]\n"
	case strings.Contains(name, "@"):
		return version + "\n[Install]\nDefaultInstance=x\n"
	case name == "acasa-job.service":
		return version + "\n[Service]\nType=oneshot\n"
	}
	return version + "\n[Install]\n"
}

func (s *server) must(err error) {
	s.t.Helper()
	if err != nil {
		s.t.Fatal(err)
	}
}

func (s *server) write(path, text string) {
	s.t.Helper()
	s.must(errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(text), 0o600)))
}

func (s *server) read(path string) string {
	text, err := os.ReadFile(path) //nolint:gosec // in the test's own folder
	if err != nil {
		return "nothing"
	}
	return string(text)
}

// Stop is what systemd does.
func (s *server) Stop(_ context.Context, units ...string) error {
	release.Changed()
	s.running = slices.DeleteFunc(s.running, func(unit string) bool {
		return slices.ContainsFunc(units, func(pattern string) bool {
			ok, err := filepath.Match(pattern, unit)
			s.must(err)
			return ok
		})
	})
	return nil
}

// skipped says whether systemd doesn't start the unit, whatever asks for it.
func (s *server) skipped(unit string) bool {
	text := s.read(filepath.Join(filepath.Dir(filepath.Dir(s.p.Private)), unit+".d", filepath.Base(s.p.Private)))
	return strings.Contains(text, "ConditionPathExists=!/\n")
}

// Start lets the version that is in place change the data.
func (s *server) Start(_ context.Context, units ...string) error {
	if strings.HasPrefix(units[0], trial) {
		return s.startTrial(units)
	}
	version := s.version()
	s.whole(version)
	j, err := release.OpenUpdate(s.p.Updater)
	s.must(err)
	private := s.read(s.p.Private) != "nothing"
	if want := version == newVersion && j != nil && j.Step == release.Switch; private != want {
		s.t.Errorf("%s starts, and only this server reaches it: %v", version, private)
	}
	if skipped := s.skipped("acasa-tailscale.service") && s.skipped("acasa-headscale.socket"); skipped != private {
		s.t.Errorf("%s starts, and nobody comes from outside: %v", version, skipped)
	}
	for _, unit := range units {
		if s.read(s.p.Units+"/"+unit) != s.unitText(unit, version) || strings.Contains(unit, "@") || unit == "acasa-job.service" {
			s.t.Errorf("%s starts from another version, or never should", unit)
		}
	}
	s.running = append(s.running, units...)
	if version == newVersion && j != nil && j.Step == release.Switch {
		s.write(s.p.Core+"/"+fresh, "from somebody who has taken over acasad")
	} else if s.read(s.p.Core+"/"+fresh) != "nothing" {
		s.t.Error("half a copy is there when acasad starts for good")
	}
	if version == newVersion {
		s.running = append(s.running, "acasa-filed@ana.service") // acasa-hostd starts it
		s.write(s.p.Core+"/acasa.db-wal", newVersion)
		s.write(s.p.Core+"/acasa.db", newVersion)
		s.write(s.p.Hostd+"/state/admins", newVersion)
		s.write(s.p.Hostd+"/state/more", newVersion)
		s.write(s.p.Hostd+"/audit.jsonl", "start, new")
	} else if s.read(s.p.Core+"/acasa.db-wal") == "nothing" {
		s.write(s.p.Core+"/acasa.db-wal", savedLater) // nothing may delete it again
		s.savedLater = true
	}
	release.Changed()
	if version == newVersion && s.broken {
		return errors.New("acasad.service\nfailed")
	}
	return nil
}

// startTrial runs the new updater, while the old version goes on.
func (s *server) startTrial(units []string) error {
	if len(units) != 2 || s.version() != oldVersion || !slices.Contains(s.running, "acasad.service") {
		s.t.Errorf("%v are tried while %v run", units, s.running)
	}
	program := s.p.Release(newVersion) + "/bin/acasa-updater"
	for _, unit := range units {
		text := s.read(s.p.Runtime + "/" + unit)
		if strings.Contains(text, s.p.Updater) || !strings.Contains(text, "ExecStart="+program+" recover\n") && !strings.Contains(text, "ExecStart="+program+" version\n") {
			s.t.Errorf("%s tries %q", unit, text)
		}
		if unit == s.refused {
			return errors.New("it doesn't start")
		}
	}
	return nil
}

func (s *server) Version(_ context.Context, program string) (string, error) {
	if program != s.p.Release(newVersion)+"/bin/acasa-updater" {
		s.t.Errorf("asks %s", program)
	}
	if s.updater == "" {
		return "", errors.New("exit status 1")
	}
	return s.updater, nil
}

func (s *server) State(_ context.Context, port int) (string, error) {
	if s.silent {
		return "", errors.New("connection refused")
	}
	if port != release.DefaultPort || s.version() != oldVersion {
		s.t.Errorf("asks %s on port %d", s.version(), port)
	}
	return s.state, nil
}

// StartLater is systemd at the start of a server. What was there runs anyway.
func (s *server) StartLater(_ context.Context, units ...string) error {
	version := s.version()
	s.whole(version)
	for _, unit := range units {
		if s.read(s.p.Units+"/"+unit) != s.unitText(unit, version) {
			s.t.Errorf("%s starts from another version", unit)
		}
	}
	s.running = append(s.running, units...)
	return nil
}

func (s *server) Enable(context.Context, ...string) error  { return nil }
func (s *server) Disable(context.Context, ...string) error { return nil }
func (s *server) Reload(context.Context) error             { return nil }

func (s *server) CopyDatabase(_ context.Context, acasad, database, to string) error {
	if len(s.running) > 0 || acasad != s.p.Release(oldVersion)+"/bin/acasad" {
		s.t.Errorf("%s copies while %v run", acasad, s.running)
	}
	s.write(to, "half a copy")
	release.Changed()
	s.write(to, s.read(database))
	return nil
}

func (s *server) Works(ctx context.Context, version, state string, port int, units []string) error {
	if want := []string{"acasa-hostd.service", "acasad.service", "acasa-fresh.socket", "acasa-job.timer", "acasad.socket"}; !slices.Equal(units, want) {
		s.t.Errorf("watches %v", units)
	}
	return Check{
		Get: func(_ context.Context, _ string, to any) error {
			switch to := to.(type) {
			case *struct{ Version string }:
				to.Version = version
			case *struct{ State string }:
				to.State = s.after
			}
			return nil
		},
		Start: func(context.Context, string) (string, error) { return "", nil },
		Fails: func(context.Context, string) error { return nil },
	}.Works(ctx, version, state, port, units)
}

func (s *server) version() string {
	version, err := os.Readlink(s.p.Current)
	s.must(err)
	return version
}

// whole checks that everything belongs to one version.
func (s *server) whole(version string) {
	s.t.Helper()
	state, err := s.p.LoadState()
	s.must(err)
	got := []string{s.version(), state.Version, s.read(s.p.Core + "/acasa.db"), s.read(s.p.Hostd + "/state/admins")}
	old := slices.Equal(got[2:], []string{oldVersion, oldVersion}) && s.read(s.p.Hostd+"/state/more") == "nothing"
	switch wal := s.read(s.p.Core + "/acasa.db-wal"); {
	case got[0] != version || got[1] != version:
		s.t.Errorf("%s runs with %v", version, got)
	case version == oldVersion && (!old || wal == newVersion):
		s.t.Errorf("the old version gets the data %v and %s", got, wal)
	}
}

// done checks a server after an update has ended.
func (s *server) done(version string) {
	s.t.Helper()
	s.whole(version)
	units, err := release.UnitsOf(s.p.Release(version))
	s.must(err)
	var installed []string
	entries, err := os.ReadDir(s.p.Units)
	s.must(err)
	for _, e := range entries {
		installed = append(installed, e.Name())
		if got := s.read(s.p.Units + "/" + e.Name()); got != s.unitText(e.Name(), version) {
			s.t.Errorf("%s is from %s", e.Name(), got)
		}
	}
	if len(installed) != len(units)+2 {
		s.t.Errorf("these units are installed: %v", installed)
	}
	if got := s.read(s.p.Updater + "/acasa-updater"); got != version {
		s.t.Errorf("the updater is from %s", got)
	}
	left := func(folder string, want ...string) {
		s.t.Helper()
		var got []string
		entries, err := os.ReadDir(folder)
		s.must(err)
		for _, e := range entries {
			got = append(got, e.Name())
		}
		if !slices.Equal(got, want) {
			s.t.Errorf("%s has %v", folder, got)
		}
	}
	if names, err := filepath.Glob(s.p.Runtime + "/" + trial + "*"); err != nil || len(names) > 0 {
		s.t.Errorf("the trial left %v, %v", names, err)
	}
	left(s.p.Releases, "current", version)
	left(s.p.Updater, "acasa-updater", "result.json")
	if s.savedLater && s.read(s.p.Core+"/acasa.db-wal") != savedLater {
		s.t.Error("what somebody saved after going back is gone")
	}
	if s.read(s.p.Core+"/"+fresh) != "nothing" || s.read(s.p.Private) != "nothing" {
		s.t.Error("something is left over")
	}
	if s.read(s.p.Hostd+"/audit.jsonl") == "nothing" {
		s.t.Error("the audit log is gone")
	}
	r, err := release.LastUpdate(s.p.Updater)
	s.must(err)
	if r == nil || r.ID != "one" || r.Worked != (version == newVersion) || r.Worked != (r.Reason == "") {
		s.t.Errorf("the result is %+v", r)
	}
}

// restart is a start of the server. systemd decides at once what will start, and
// lets it wait for Recover. Whatever Recover brings back later isn't part of it.
func (s *server) restart() error {
	s.running = nil
	var there []string
	entries, err := os.ReadDir(s.p.Units)
	s.must(err)
	for _, e := range entries {
		there = append(there, e.Name())
	}
	if err := s.run().Recover(s.t.Context()); err != nil {
		return err
	}
	units, err := release.UnitsOf(s.p.Release(s.version()))
	s.must(err)
	for _, unit := range units.Starting() {
		if slices.Contains(there, unit) && !slices.Contains(s.running, unit) {
			s.running = append(s.running, unit)
		}
	}
	return nil
}

// allRun checks that also those units run that only this version has.
func (s *server) allRun() {
	s.t.Helper()
	units, err := release.UnitsOf(s.p.Release(s.version()))
	s.must(err)
	for _, unit := range units.Starting() {
		if !slices.Contains(s.running, unit) {
			s.t.Errorf("%s doesn't run, only %v", unit, s.running)
		}
	}
}

func (s *server) run() Updater { return Updater{Paths: s.p, System: s, Now: time.Now, Reserve: 1} }

func TestUpdate(t *testing.T) {
	for _, broken := range []bool{false, true} {
		s := newServer(t, broken)
		s.must(s.run().Run(t.Context()))
		s.done(map[bool]string{false: newVersion, true: oldVersion}[broken])
		if len(s.running) == 0 {
			t.Error("nothing runs")
		}
		if broken && slices.Contains(s.running, "acasa-filed@ana.service") {
			t.Error("a program of the new version still runs")
		}
	}
}

var errPowerCut = errors.New("power cut")

// cut runs something until the disk has changed n times, and then no further.
func cut(t *testing.T, n int, run func() error) (wasCut bool) {
	t.Helper()
	release.Changed = func() {
		if n--; n < 0 {
			panic(errPowerCut)
		}
	}
	defer func() {
		release.Changed = func() {}
		if r := recover(); r != nil {
			if err, ok := r.(error); !ok || !errors.Is(err, errPowerCut) {
				panic(r)
			}
			wasCut = true
		}
	}()
	if err := run(); err != nil {
		t.Fatal(err)
	}
	return false
}

// The power goes after every change, and once more after every change of the
// repair. A crash of the updater alone is the same, but acasa may still run.
func TestPowerCutsEverywhere(t *testing.T) {
	kinds := map[string]func(s *server) error{
		"the server starts again": func(s *server) error {
			s.must(errors.Join(os.RemoveAll(s.p.Runtime), os.MkdirAll(s.p.Runtime, 0o700))) // /run is new after a start
			return s.restart()
		},
		"somebody runs recover": func(s *server) error {
			return s.restart()
		},
		"systemd starts it again": func(s *server) error { return s.run().Run(t.Context()) },
	}
	for name, again := range kinds {
		for _, broken := range []bool{false, true} {
			first := 0
			for ; ; first++ {
				second, last := 0, false
				for ; ; second++ {
					s := newServer(t, broken)
					if !cut(t, first, func() error { return s.run().Run(t.Context()) }) {
						last = true
						break
					}
					again2 := cut(t, second, func() error { return again(s) })
					if again2 {
						s.must(again(s))
					}
					if _, err := os.Lstat(s.p.Updater + "/journal.json"); err == nil {
						t.Fatal("the update is still open")
					}
					r, err := release.LastUpdate(s.p.Updater)
					s.must(err)
					if r == nil { // it was cut before the first line of the journal changed
						t.Fatal("no result")
					}
					s.done(map[bool]string{true: newVersion, false: oldVersion}[r.Worked])
					s.allRun()
					if r.Worked && broken {
						t.Error("the broken version stays")
					}
					if t.Failed() {
						t.Fatalf("%s, broken: %v, cut after %d and %d changes", name, broken, first, second)
					}
					if !again2 {
						break
					}
				}
				if last {
					break
				}
			}
			if first < 20 {
				t.Errorf("only %d changes", first)
			}
			t.Logf("%s, broken: %v: %d places to cut", name, broken, first)
		}
	}
}

// When something is missing or unknown, the safest is to touch nothing.
func TestWhatTheUpdaterCantKnow(t *testing.T) {
	for name, damage := range map[string]func(s *server){
		"a lost release": func(s *server) { s.must(os.RemoveAll(s.p.Release(oldVersion))) },
		"no version": func(s *server) {
			s.write(s.p.Updater+"/journal.json", `{"id": "one", "from": "v1.0.0", "step": "keep"}`)
		},
		"a lost copy": func(s *server) { s.must(os.Remove(s.p.Updater + "/acasa.db")) },
		"an unknown step": func(s *server) {
			s.write(s.p.Updater+"/journal.json", `{"id": "one", "from": "v1.0.0", "to": "v1.1.0", "step": "later"}`)
		},
		"half a journal": func(s *server) { s.write(s.p.Updater+"/journal.json", `{"id": "on`) },
	} {
		var s *server
		for n := 0; s == nil || s.read(s.p.Core+"/acasa.db") != newVersion; n++ { // until it has started
			s = newServer(t, false)
			cut(t, n, func() error { return s.run().Run(t.Context()) })
		}
		damage(s)
		before := s.read(s.p.Core + "/acasa.db")
		if err := s.run().Recover(t.Context()); err == nil {
			t.Errorf("%s: no error", name)
		}
		if s.read(s.p.Core+"/acasa.db") != before || s.version() != newVersion || s.read(s.p.Updater+"/journal.json") == "nothing" {
			t.Errorf("%s: something has changed", name)
		}
	}
}

// Whoever has taken over acasad can put anything into its folder.
func TestWhatNobodyCanDelete(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can delete it")
	}
	// Nobody can look into these folders, like into one that is far too deep.
	block := func(s *server, names ...string) {
		for _, name := range names {
			path := s.p.Core + "/" + name
			s.must(os.RemoveAll(path))
			s.write(path+"/closed/x", "x")
			s.must(os.Chmod(path+"/closed", 0o000)) //nolint:gosec // the damage
		}
		t.Cleanup(func() {
			closed, err := filepath.Glob(s.p.Core + "/*/closed")
			s.must(err)
			hidden, err := filepath.Glob(s.p.Core + "/.*/closed")
			s.must(err)
			for _, path := range append(closed, hidden...) {
				s.must(os.Chmod(path, 0o700)) //nolint:gosec // so that the test can clean up
			}
		})
	}
	s := newServer(t, false)
	block(s, fresh)
	s.write(s.p.Units+"/.acasa-new-1", "left over")
	s.must(s.run().Run(t.Context()))
	s.done(newVersion)

	// A left-over file that can't be deleted must not keep the update open.
	s = newServer(t, false)
	s.write(s.p.Home+"/.acasa-new-1/x", "in the way")
	s.must(s.run().Run(t.Context()))
	s.done(newVersion)

	s = newServer(t, false)
	for n := 0; s.read(s.p.Core+"/acasa.db") != newVersion; n++ { // until it has started
		s = newServer(t, false)
		cut(t, n, func() error { return s.run().Run(t.Context()) })
	}
	block(s, "acasa.db", "acasa.db-wal", "acasa.db-shm", "acasa.db-journal", fresh)
	s.must(s.run().Recover(t.Context()))
	s.done(oldVersion)
}

// Somebody else's file can come after the command has looked.
func TestForeignUnits(t *testing.T) {
	const foreign = "[Service]\nExecStart=/usr/bin/true\n"
	for _, path := range []string{"/etc/systemd/system/acasa-fresh.socket", "/usr/lib/systemd/system/acasad.service", "/usr/lib/systemd/system/acasa-job.timer"} {
		s := newServer(t, false)
		path = filepath.Join(s.p.Home, "../../..", path)
		s.write(path, foreign)
		s.must(s.run().Run(t.Context()))
		if r, err := release.LastUpdate(s.p.Updater); err != nil || r == nil || r.Worked || !strings.Contains(r.Reason, path) {
			t.Errorf("%s: the result is %+v, %v", path, r, err)
		}
		if s.read(path) != foreign {
			t.Errorf("%s has changed", path)
		}
		s.whole(oldVersion)
	}

	// It came in the middle, so the way back is the only one.
	for _, unit := range []string{"acasad.service", "acasa-fresh.socket"} { // in both versions, and only in the new one
		s := newServer(t, false)
		for n := 0; s.read(s.p.Core+"/acasa.db") != newVersion; n++ { // until it has started
			s = newServer(t, false)
			cut(t, n, func() error { return s.run().Run(t.Context()) })
		}
		s.write(s.p.Units+"/"+unit, foreign)
		s.must(s.run().Recover(t.Context()))
		s.whole(oldVersion)
		if s.read(s.p.Units+"/"+unit) != foreign {
			t.Errorf("%s has changed", unit)
		}
		if got := s.read(s.p.Units + "/acasa-hostd.service"); got != s.unitText("acasa-hostd.service", oldVersion) {
			t.Errorf("acasa-hostd.service is %q", got)
		}
	}
}

func TestOneUpdateAtATime(t *testing.T) {
	s := newServer(t, false)
	unlock, free, err := release.Lock(s.run().Paths.Lock)
	if err != nil || !free {
		t.Fatal(free, err)
	}
	if err := s.run().Recover(t.Context()); err != nil || s.version() != oldVersion {
		t.Errorf("recover in the middle of an update: %v", err)
	}
	if err := s.run().Run(t.Context()); err == nil {
		t.Error("two updates at once")
	}
	unlock()
	s.must(s.run().Run(t.Context()))
	s.done(newVersion)
}

func TestWorks(t *testing.T) {
	for name, c := range map[string]struct {
		version string
		fails   string // this request, or this unit
		works   bool
	}{
		"good":              {newVersion, "", true},
		"the old one":       {oldVersion, "", false},
		"no answer":         {newVersion, "health", false},
		"no acasa-hostd":    {newVersion, "setup", false},
		"a unit is stopped": {newVersion, "acasad.service", false},
		"another one fails": {newVersion, "acasa-extra.service", false},
	} {
		starts := 0
		check := Check{
			Get: func(_ context.Context, url string, to any) error {
				if c.fails != "" && strings.HasSuffix(url, c.fails) {
					return errors.New("no")
				}
				if health, ok := to.(*struct{ Version string }); ok {
					health.Version = c.version
				}
				return nil
			},
			Start: func(_ context.Context, unit string) (string, error) {
				if starts++; unit == c.fails && starts > 1 {
					return "another", nil
				}
				if !release.Core(unit) {
					return "", errors.New("it has nothing to do")
				}
				return "first", nil
			},
			Fails: func(_ context.Context, unit string) error {
				if unit == c.fails {
					return errors.New("failed")
				}
				return nil
			},
		}
		if err := check.Works(t.Context(), newVersion, "", 80, []string{"acasad.service", "acasa-extra.service"}); (err == nil) != c.works {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The next start of the server depends on it, and then the old one is gone.
func TestTheNewUpdaterMustWork(t *testing.T) {
	for name, damage := range map[string]func(s *server){
		"it crashes":        func(s *server) { s.updater = "" },
		"another version":   func(s *server) { s.updater = "acasa-updater v9.9.9" },
		"recover can't run": func(s *server) { s.refused = trialName(release.RecoverUnit) },
		"update can't run":  func(s *server) { s.refused = trialName(release.UpdateUnit) },
		"it starts another": func(s *server) {
			s.write(s.p.Release(newVersion)+"/units/"+release.RecoverUnit, "# Managed by acasa.\n[Service]\nExecStart=/usr/bin/true\n")
		},
	} {
		s := newServer(t, false)
		damage(s)
		s.must(s.run().Run(t.Context()))
		s.done(oldVersion)
		s.allRun()
		if t.Failed() {
			t.Fatal(name)
		}
	}
}

// A version that has lost the admins still answers.
func TestTheAdminsMustStay(t *testing.T) {
	for _, c := range []struct {
		before, after string
		silent, works bool
	}{
		{"ready", "ready", false, true},
		{"ready", "damaged", false, false},
		{"ready", "waiting", false, false},
		{"ready", "", false, false},
		{"waiting", "waiting", false, true},
		{"waiting", "ready", false, false},
		{"damaged", "damaged", false, true},
		{"damaged", "ready", false, true},
		{"damaged", "waiting", false, false},
		{"", "ready", true, true}, // the file of the admins is there
		{"", "waiting", true, false},
		{"", "damaged", true, false},
	} {
		s := newServer(t, false)
		s.state, s.after, s.silent = c.before, c.after, c.silent
		s.must(s.run().Run(t.Context()))
		s.done(map[bool]string{true: newVersion, false: oldVersion}[c.works])
		if t.Failed() {
			t.Fatalf("%+v", c)
		}
	}
}

// Without any space, a version whose files are untouched, or back, still starts.
func TestFullDisk(t *testing.T) {
	defer func() { release.Space = func() error { return nil } }()
	for _, step := range []release.Step{release.Asked, release.Copy, release.Undone, release.Keep} {
		for _, again := range []bool{false, true} { // systemd starts it again, or the server starts
			s := newServer(t, step == release.Undone)
			for n := 0; ; n++ {
				if !cut(t, n, func() error { return s.run().Run(t.Context()) }) {
					t.Fatalf("no cut in %s", step)
				}
				if j, err := release.OpenUpdate(s.p.Updater); err == nil && j != nil && j.Step == step && (step != release.Copy || s.read(s.p.Updater+"/"+reserve) != "nothing") {
					break
				}
				s = newServer(t, step == release.Undone)
			}
			s.running = nil
			version := s.version()
			release.Space = func() error { return errors.New("no space left on device") }
			var err error
			if again {
				err = s.run().Run(t.Context())
			} else {
				err = s.run().Recover(t.Context())
			}
			release.Space = func() error { return nil }
			// Only the new updater doesn't fit, and Run may say so.
			if err != nil && (step != release.Keep || !again) {
				t.Errorf("%s: %v", step, err)
			}
			s.whole(version)
			s.allRun()

			// The next start finds space, and ends what is left.
			s.must(s.run().Recover(t.Context()))
			if _, err := os.Lstat(s.p.Updater + "/journal.json"); err == nil {
				t.Errorf("%s: the update is still open", step)
			}
			if s.read(s.p.Updater+"/acasa-updater") != version {
				t.Errorf("%s: the updater is from another version", step)
			}
			if t.Failed() {
				t.Fatalf("%s, again: %v", step, again)
			}
		}
	}
}

// The command opens the update before the updater runs. After a power cut there,
// only an open update is cleaned up at the start of the server, so a whole new
// release may never be there without one. The next update deletes the rest.
func TestPowerCutsBeforeTheUpdater(t *testing.T) {
	for n := 0; ; n++ {
		s := newServer(t, false)
		j, err := release.OpenUpdate(s.p.Updater)
		s.must(err)
		target := s.p.Release(newVersion)
		s.must(errors.Join(j.Close(s.p.Updater), os.Rename(target, release.Staged(target)))) //nolint:forbidigo // as after unpacking
		wasCut := cut(t, n, func() error { return j.Begin(s.p) })

		open, err := release.OpenUpdate(s.p.Updater)
		s.must(err)
		if open == nil && s.read(target+"/bin/acasa") != "nothing" {
			t.Errorf("cut after %d changes: the new release is there, and nothing says so", n)
		}
		if !wasCut {
			if n < 3 {
				t.Errorf("only %d changes", n)
			}
			s.must(s.run().Run(t.Context()))
			s.done(newVersion)
			return
		}
		s.must(s.restart())
		s.whole(oldVersion)
		s.allRun()
		if open != nil {
			s.done(oldVersion) // nothing is left for the next update
			continue
		}
		s.must(s.p.RemoveLeftovers(oldVersion))
		if left, err := filepath.Glob(s.p.Updater + "/.*"); err != nil || len(left) > 0 {
			t.Errorf("cut after %d changes: %v stay, %v", n, left, err)
		}
		if left, err := filepath.Glob(s.p.Releases + "/*"); err != nil || len(left) != 2 {
			t.Errorf("cut after %d changes: %v stay, %v", n, left, err)
		}
	}
}

// It deletes releases, so it must know for sure which one runs.
func TestLeftoversOfAnotherVersion(t *testing.T) {
	s := newServer(t, false)
	if err := s.p.RemoveLeftovers(newVersion); err == nil {
		t.Error("the link leads to another version")
	}
	s.whole(oldVersion)
	if s.read(s.p.Release(newVersion)+"/bin/acasa") != newVersion {
		t.Error("something was deleted")
	}
	// Downloads wait for this update, or go on with the next one.
	downloads := []string{release.Archive(s.p.Hostd, newVersion), s.p.Updater + "/download-abc"}
	for _, path := range downloads {
		s.write(path, "archive")
	}
	s.must(s.p.RemoveLeftovers(oldVersion))
	s.whole(oldVersion)
	for _, path := range downloads {
		if s.read(path) != "archive" {
			t.Errorf("%s is gone", path)
		}
	}
	if s.read(s.p.Release(newVersion)+"/bin/acasa") != "nothing" {
		t.Error("the other release stays")
	}
}
