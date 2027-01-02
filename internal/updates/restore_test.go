package updates

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/release"
)

// restoring pretends systemd and the programs while other data comes in.
type restoring struct {
	*server

	old    map[string]string // the data from before, by path below the home of acasa
	new    map[string]string
	broken bool // acasa doesn't work with the new data
}

const (
	metrics          = "core/metrics.db" // a restore doesn't touch it
	oldData, newData = "old", "new"
	later            = "somebody has saved this later"
)

// newRestore is a server with a restore that has been asked for. had names what
// it has before.
func newRestore(t *testing.T, had string, newState, broken bool) *restoring {
	t.Helper()
	r := &restoring{server: newServer(t, false), old: map[string]string{}, new: map[string]string{}, broken: broken}
	s := r.server
	s.must(os.RemoveAll(s.p.Release(newVersion)))
	s.must(errors.Join(os.RemoveAll(s.p.Core), os.Mkdir(s.p.Core, 0o700), os.RemoveAll(s.p.Hostd), os.Mkdir(s.p.Hostd, 0o700)))
	s.write(s.p.BeforeRestore()+"/acasa.db", "from an earlier restore")
	for _, name := range strings.Fields(had) {
		r.old[name] = oldData
		s.write(filepath.Join(s.p.Home, name), oldData)
		if name == metrics {
			r.new[name] = oldData
		}
	}
	r.new["core/acasa.db"] = newData
	s.write(s.p.Incoming()+"/acasa.db", newData)
	j := release.Journal{ID: "one", From: oldVersion, To: oldVersion, Step: release.Asked, Restore: &release.Restore{NewState: newState}}
	if newState {
		for _, name := range []string{"state/users", "setup.json"} {
			r.new["hostd/"+name] = newData
			s.write(s.p.Incoming()+"/"+name, newData)
		}
		j.Restore.Admins = stateWaiting
	} else {
		for _, name := range []string{"hostd/state/admins", "hostd/setup.json"} {
			if r.old[name] != "" {
				r.new[name] = oldData
			}
		}
	}
	s.must(j.Save(s.p.Updater))
	return r
}

// data is everything that acasa would see now.
func (r *restoring) data() map[string]string {
	got := map[string]string{}
	for _, folder := range []string{r.p.Core, r.p.Hostd, r.p.Hostd + "/state"} {
		entries, err := os.ReadDir(folder)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			r.t.Fatal(err)
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name, err := filepath.Rel(r.p.Home, filepath.Join(folder, e.Name()))
			r.must(err)
			got[name] = r.read(filepath.Join(folder, e.Name()))
		}
	}
	return got
}

func (r *restoring) Start(_ context.Context, units ...string) error {
	j, err := release.OpenUpdate(r.p.Updater)
	r.must(err)
	trying := j != nil && j.Step == release.Switch
	if private := r.read(r.p.Private) != "nothing"; private != trying {
		r.t.Errorf("only this server reaches acasa: %v, while the journal is %+v", private, j)
	}
	r.running = append(r.running, units...)
	got := r.data()
	switch {
	case trying:
		if !maps.Equal(got, r.new) {
			r.t.Errorf("the new data is %v, want %v", got, r.new)
		}
		for _, name := range []string{"core/acasa.db", "core/acasa.db-wal", "core/acasa.db-shm", "core/acasa.db-journal", "hostd/state/more", "hostd/setup.json"} {
			if !strings.HasPrefix(name, "hostd/") || j.Restore.NewState { // otherwise only an admin changes it, and nobody can
				r.write(filepath.Join(r.p.Home, name), "changed by the trial")
			}
		}
	case j != nil && j.Step == release.Keep:
	case got["core/later"] == "": // for good, with the data from before
		if !maps.Equal(got, r.old) {
			r.t.Errorf("the data from before is %v, want %v", got, r.old)
		}
		r.write(r.p.Core+"/later", later)
	}
	release.Changed()
	if trying && r.broken {
		return errors.New("acasad.service\nfailed")
	}
	return nil
}

func (r *restoring) Works(_ context.Context, version, state string, _ int, _ []string) error {
	want := r.state
	if j, err := release.OpenUpdate(r.p.Updater); err != nil || j.Restore.NewState {
		want = stateWaiting
	}
	if version != oldVersion || state != want {
		r.t.Errorf("%s has to know the admins %q, want %q", version, state, want)
	}
	return nil
}

func (r *restoring) updater() Updater {
	return Updater{Paths: r.p, System: r, Now: time.Now, Reserve: 1}
}

// done checks a server after the restore has ended.
func (r *restoring) done() {
	r.t.Helper()
	if _, err := os.Lstat(r.p.Updater + "/journal.json"); err == nil {
		r.t.Fatal("the restore is still open")
	}
	result, err := release.LastUpdate(r.p.Updater)
	r.must(err)
	if result == nil || result.ID != "one" || !result.Restored || result.Worked != (result.Reason == "") || result.Worked && r.broken {
		r.t.Fatalf("the result is %+v", result)
	}
	got, kept := r.data(), map[string]string{}
	about, err := release.LoadBefore(r.p.BeforeRestore())
	r.must(err)
	if result.Worked {
		if got["core/acasa.db"] != "changed by the trial" || got["core/later"] != "" {
			r.t.Errorf("after a restore that worked: %v", got)
		}
		for name, text := range r.old {
			if name == metrics {
				continue
			}
			path := filepath.Join(r.p.BeforeRestore(), filepath.Base(name))
			if strings.HasPrefix(name, "hostd/") {
				path = filepath.Join(r.p.BeforeRestore(), strings.TrimPrefix(name, "hostd/"))
				if r.new["hostd/state/users"] == "" { // it has never left its place
					text = "nothing"
				}
			}
			if kept[name] = r.read(path); kept[name] != text {
				r.t.Errorf("%s is kept as %q", name, kept[name])
			}
		}
		if about == nil || about.Version != oldVersion || about.Database != (r.old["core/acasa.db"] != "") || about.Admins != r.state {
			r.t.Errorf("about the data from before: %+v", about)
		}
	} else {
		delete(got, "core/later")
		if !maps.Equal(got, r.old) {
			r.t.Errorf("after going back: %v, want %v", got, r.old)
		}
		if about != nil || r.read(r.p.BeforeRestore()+"/acasa.db") != "from an earlier restore" {
			r.t.Error("the earlier restore can't be undone any more")
		}
	}
	entries, err := os.ReadDir(r.p.Updater)
	r.must(err)
	for _, e := range entries {
		if !slices.Contains([]string{"acasa-updater", "result.json", "restore-result.json"}, e.Name()) {
			r.t.Errorf("%s is left over", e.Name())
		}
	}
	if left, err := filepath.Glob(filepath.Dir(r.p.BeforeRestore()) + "/.acasa-old-*"); err != nil || len(left) > 0 {
		r.t.Errorf("an old copy stays: %v %v", left, err)
	}
	if r.read(r.p.Private) != "nothing" || r.read(r.p.Release(oldVersion)+"/bin/acasad") != oldVersion || r.version() != oldVersion {
		r.t.Error("acasa itself has changed, or stays closed")
	}
}

func (r *restoring) again(restart bool) error {
	if !restart {
		return r.updater().Run(r.t.Context())
	}
	r.must(errors.Join(os.RemoveAll(r.p.Runtime), os.MkdirAll(r.p.Runtime, 0o700)))
	return r.updater().Recover(r.t.Context())
}

var servers = map[string]string{
	"everything":             "core/acasa.db core/acasa.db-wal core/metrics.db hostd/state/admins",
	"no other file":          "core/acasa.db hostd/state/admins",
	"after a rollback":       "core/acasa.db core/acasa.db-journal hostd/state/admins",
	"no database, no admins": "core/metrics.db",
	"no owner":               "core/acasa.db hostd/setup.json",
}

func TestRestore(t *testing.T) {
	for name, had := range servers {
		for _, newState := range []bool{false, true} {
			for _, broken := range []bool{false, true} {
				if !newState && !strings.Contains(had, "hostd") {
					continue
				}
				r := newRestore(t, had, newState, broken)
				r.must(r.updater().Run(t.Context()))
				r.done()
				if t.Failed() {
					t.Fatalf("%s, new state: %v, broken: %v", name, newState, broken)
				}
			}
		}
	}
}

// The power goes after every change, and once more after every change of the
// repair.
func TestPowerCutsInARestore(t *testing.T) {
	for _, name := range []string{"everything", "no database, no admins", "no owner"} { // the others differ only in the files
		had := servers[name]
		for _, newState := range []bool{false, true} {
			if !newState && !strings.Contains(had, "hostd") {
				continue
			}
			for _, broken := range []bool{false, true} {
				for _, restart := range []bool{false, true} {
					places := 0
					for more := true; more; places++ {
						for second, again := 0, true; again && more; second++ {
							r := newRestore(t, had, newState, broken)
							if more = cut(t, places, func() error { return r.updater().Run(t.Context()) }); !more {
								break
							}
							if again = cut(t, second, func() error { return r.again(restart) }); again {
								r.must(r.again(restart))
							}
							r.done()
							if t.Failed() {
								t.Fatalf("%s, new state: %v, broken: %v, restart: %v, cut after %d and %d changes", name, newState, broken, restart, places, second)
							}
						}
					}
					if places < 15 {
						t.Errorf("only %d changes", places)
					}
				}
			}
		}
	}
}

// When something is missing or unknown, the safest is to touch nothing.
func TestWhatARestoreCantKnow(t *testing.T) {
	for name, damage := range map[string]func(r *restoring){
		"the old data is lost": func(r *restoring) { r.must(os.Remove(r.p.Aside() + "/acasa.db")) },
		"the old admins are lost": func(r *restoring) {
			r.must(os.RemoveAll(r.p.Aside() + "/state"))
		},
		"another version": func(r *restoring) {
			r.write(r.p.Updater+"/journal.json", `{"id": "one", "from": "v1.0.0", "to": "v1.1.0", "step": "switch", "restore": {}}`)
		},
		"an older updater": func(r *restoring) { // it doesn't know the field restore
			r.write(r.p.Updater+"/journal.json", `{"id": "one", "from": "v1.0.0", "to": "v1.0.0", "step": "switch"}`)
		},
		"an unknown step": func(r *restoring) {
			r.write(r.p.Updater+"/journal.json", `{"id": "one", "from": "v1.0.0", "to": "v1.0.0", "step": "later", "restore": {}}`)
		},
	} {
		var r *restoring
		for n := 0; r == nil || r.data()["core/acasa.db"] != "changed by the trial"; n++ {
			r = newRestore(t, servers["everything"], true, false)
			cut(t, n, func() error { return r.updater().Run(t.Context()) })
		}
		damage(r)
		before := r.data()
		if err := r.updater().Recover(t.Context()); err == nil {
			t.Errorf("%s: no error", name)
		}
		if got := r.data(); !maps.Equal(got, before) || r.read(r.p.Release(oldVersion)+"/bin/acasad") != oldVersion {
			t.Errorf("%s: something has changed: %v", name, got)
		}
	}
}

// A restore that nobody started must not delete the version that runs.
func TestForgetARestore(t *testing.T) {
	r := newRestore(t, servers["everything"], true, false)
	j, err := release.OpenUpdate(r.p.Updater)
	r.must(err)
	r.must(j.Forget(r.p))
	if got := r.data(); !maps.Equal(got, r.old) || r.read(r.p.Release(oldVersion)+"/bin/acasad") != oldVersion || r.read(r.p.Incoming()+"/acasa.db") != "nothing" {
		t.Errorf("afterwards: %v", got)
	}
}

func TestOnlyANormalDatabaseComesIn(t *testing.T) {
	for _, damage := range []func(path string) error{
		func(path string) error { return os.WriteFile(path, nil, 0o600) },
		func(path string) error { return errors.Join(os.Remove(path), os.Symlink("/etc/passwd", path)) },
		os.Remove,
	} {
		r := newRestore(t, servers["everything"], false, true)
		r.must(damage(r.p.Incoming() + "/acasa.db"))
		r.must(r.updater().Run(t.Context()))
		r.done()
	}
}

// The step is on the disk already, but flushing it failed. Afterwards the power
// can go at any time.
func TestAFailedFlushInARestore(t *testing.T) {
	for n, more := 0, true; more; n++ {
		r := newRestore(t, servers["everything"], true, false)
		failed := false
		more = cut(t, n, func() error {
			changed := release.Changed
			release.Changed = func() {
				if failed { // from the next change on, the disk works again
					r.must(os.Chmod(r.p.Updater, 0o700)) //nolint:gosec // a folder
				} else if j, err := release.OpenUpdate(r.p.Updater); err == nil && j != nil && j.Step == release.Switch {
					failed = true
					r.must(os.Chmod(r.p.Updater, 0o300)) //nolint:gosec // a folder
				}
				changed()
			}
			return r.updater().Run(t.Context())
		})
		r.must(os.Chmod(r.p.Updater, 0o700)) //nolint:gosec // a folder
		if more {
			r.must(r.again(true))
		} else if !failed {
			t.Fatal("nothing failed")
		}
		r.done()
		if result, err := release.LastUpdate(r.p.Updater); err != nil || result.Worked {
			t.Fatalf("cut after %d changes: %+v %v", n, result, err)
		}
	}
}
