package hostd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/lists"
	"github.com/acasaorg/acasa/internal/release"
)

const restoring = hostdv1.AppState_APP_STATE_RESTORING

// newRestoreBench is a server without an app, on which the command has unpacked Uptime
// Kuma from a backup.
func newRestoreBench(t *testing.T) *updateBench {
	t.Helper()
	b := newUpdateBench(t)
	b.srv.installLock = filepath.Join(t.TempDir(), "lock")
	b.must(os.MkdirAll(b.srv.updater, 0o700))
	b.must(release.Replace(filepath.Join(b.apps, kuma), RestoredApp(b.apps, kuma)))
	b.must(errors.Join(os.Remove(b.srv.appsStatePath()), os.Remove(filepath.Join(b.srv.dir, appChecksumsFile))))
	b.rt.mu.Lock()
	clear(b.rt.running)
	clear(b.rt.exists)
	b.rt.calls = nil
	b.rt.mu.Unlock()
	return b
}

func (b *updateBench) must(err error) {
	b.t.Helper()
	if err != nil {
		b.t.Fatal(err)
	}
}

func (b *updateBench) expect(state hostdv1.AppState) error {
	_, err := b.srv.expectApp(b.t.Context(), &hostdv1.ExpectAppRequest{AppId: kuma, Version: "2.5.13", HostPort: 20123, State: state, RestoreId: "this"})
	return err
}

func (b *updateBench) restored(id string, worked bool) {
	b.t.Helper()
	b.must(release.Result{ID: id, From: "1.2.3", To: "1.2.3", Worked: worked, Restored: true}.Save(b.srv.updater))
}

func (b *updateBench) state() *hostdv1.GetAppResponse {
	b.t.Helper()
	all, err := b.srv.ListApps(b.t.Context(), nil)
	b.must(err)
	if len(all.GetApps()) == 0 {
		return &hostdv1.GetAppResponse{State: hostdv1.AppState_APP_STATE_NOT_INSTALLED}
	}
	return all.GetApps()[0]
}

func (b *updateBench) wantState(want hostdv1.AppState) {
	b.t.Helper()
	if got := b.state(); got.GetState() != want {
		b.t.Errorf("the app is %v, want %v", got, want)
	}
}

func TestRestoreApp(t *testing.T) {
	for state, calls := range map[hostdv1.AppState][]string{
		running:                            {"pull:acasa-" + kuma, "up:acasa-" + kuma},
		hostdv1.AppState_APP_STATE_STOPPED: {"pull:acasa-" + kuma},
		hostdv1.AppState_APP_STATE_REMOVED: nil,
	} {
		t.Run(state.String(), func(t *testing.T) {
			b := newRestoreBench(t)
			if _, err := b.srv.ExpectApp(t.Context(), &hostdv1.ExpectAppRequest{}); err == nil {
				t.Fatal("somebody who isn't root may bring an app")
			}
			unlock, _, err := release.Lock(b.srv.installLock)
			b.must(err)
			b.must(b.expect(state))

			// The command still works on acasa itself.
			b.must(b.srv.finishRestore(t.Context(), kuma))
			b.wantState(restoring)
			_, err = b.srv.StartApp(t.Context(), &hostdv1.StartAppRequest{AppId: kuma})
			b.refused(err, "APP_RESTORING")
			_, err = b.pack()
			b.refused(err, "APP_RESTORING")
			b.refused(b.expect(state), "APP_RESTORING")
			unlock()
			j := release.Journal{ID: "this", From: "1.2.3", To: "1.2.3", Step: release.Asked, Restore: &release.Restore{}}
			b.must(j.Save(b.srv.updater))
			b.must(b.srv.finishRestore(t.Context(), kuma))
			b.wantState(restoring)
			b.must(j.Forget(release.Paths{Updater: b.srv.updater}))

			b.restored("this", true)
			b.must(release.Result{ID: "an update", From: "1.2.3", To: "1.2.4"}.Save(b.srv.updater)) // right after it
			b.must(b.srv.finishRestore(t.Context(), kuma))
			b.wantState(state)
			if got := b.state(); got.GetHostPort() != 20123 || got.GetVersion() != "2.5.13" {
				t.Errorf("got %v", got)
			}
			if got := b.calls(0); !slices.Equal(got, calls) {
				t.Errorf("Docker got %q, want %q", got, calls)
			}
			if raw, err := os.ReadFile(b.marker()); err != nil || string(raw) != "precious" {
				t.Errorf("the data is %q, %v", raw, err)
			}
			b.wantFiles(appRestoresDir)
		})
	}
}

func TestRestoreThatDidNotHappen(t *testing.T) {
	for what, end := range map[string]func(b *updateBench){
		"it went back":           func(b *updateBench) { b.restored("this", false) },
		"the command was killed": func(b *updateBench) { b.restored("an older one", true) },
		"there never was one":    func(*updateBench) {},
	} {
		t.Run(what, func(t *testing.T) {
			b := newRestoreBench(t)
			b.must(b.expect(running))
			end(b)
			b.must(b.srv.finishRestore(t.Context(), kuma))
			b.wantState(hostdv1.AppState_APP_STATE_NOT_INSTALLED)
			if got := b.folders(); len(got) != 0 {
				t.Errorf("left: %q", got)
			}
			b.wantFiles(appRestoresDir)
		})
	}
}

func TestRestoredAppWaits(t *testing.T) {
	b := newRestoreBench(t)
	b.must(b.expect(running))
	b.restored("this", true)
	b.rt.pingErr = errors.New("no Docker")
	if err := b.srv.finishRestore(t.Context(), kuma); err == nil {
		t.Fatal("it works without Docker")
	}
	b.wantState(restoring)
	b.restored("a later update", false) // the restore can't be taken back by what comes after it
	b.rt.pingErr, b.rt.pullErr = nil, errors.New("no internet")
	if err := b.srv.finishRestore(t.Context(), kuma); err == nil {
		t.Fatal("it works without the internet")
	}
	b.wantState(restoring)
	b.rt.pullErr = nil

	// Its port is taken by now only if it had none yet.
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go b.srv.FinishRestores(ctx)
	for end := time.Now().Add(10 * time.Second); b.state().GetState() != running; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("it never comes back: %v", b.state())
		}
	}
}

func TestRestoredAppGetsAnotherPort(t *testing.T) {
	b := newRestoreBench(t)
	b.must(b.expect(hostdv1.AppState_APP_STATE_STOPPED))
	b.restored("this", true)
	b.srv.appCfg.Listening = func() []uint16 { return []uint16{20123} }
	b.must(b.srv.finishRestore(t.Context(), kuma))
	if got := b.state().GetHostPort(); got == 20123 || got == 0 {
		t.Errorf("it has the port %d", got)
	}
}

func TestBlockedBeforeTheBackup(t *testing.T) {
	b := newRestoreBench(t)
	_, err := b.srv.expectApp(t.Context(), &hostdv1.ExpectAppRequest{AppId: kuma, Version: "2.5.13", HostPort: 20123, State: running, RestoreId: "this", BlockedVersions: []string{"2.5.13"}})
	b.must(err)
	b.restored("this", true)
	b.must(b.srv.finishRestore(t.Context(), kuma))
	b.wantState(hostdv1.AppState_APP_STATE_STOPPED)
	if got := b.calls(0); len(got) != 0 {
		t.Errorf("Docker got %q", got)
	}
}

func TestDeleteAnAppThatWaits(t *testing.T) {
	b := newRestoreBench(t)
	b.must(b.expect(running))
	b.restored("this", true)
	b.rt.pingErr = errors.New("no Docker")
	_ = b.srv.finishRestore(t.Context(), kuma)
	_, err := b.srv.RemoveApp(t.Context(), &hostdv1.RemoveAppRequest{AppId: kuma, DeleteData: true})
	b.refused(err, "NOT_APPROVED")
	b.srv.deletions[kuma] = deletion{expires: b.now.Add(time.Hour)}
	_, err = b.srv.RemoveApp(t.Context(), &hostdv1.RemoveAppRequest{AppId: kuma, DeleteData: true})
	b.must(err)
	b.wantState(hostdv1.AppState_APP_STATE_NOT_INSTALLED)
	b.wantFiles(appRestoresDir)
}

// What somebody with the recovery key could put into a backup.
func TestPreparedAppFolder(t *testing.T) {
	signed := filepath.Join(appMetaDirName, "catalogue", "2.5.13")
	change := func(path string, do func(path string) error) func(b *updateBench) error {
		return func(b *updateBench) error { return do(filepath.Join(RestoredApp(b.apps, kuma), path)) }
	}
	write := func(text string) func(string) error {
		return func(path string) error { return os.WriteFile(path, []byte(text), 0o600) }
	}
	link := func(path string) error {
		return errors.Join(release.Replace(path, path+"-real"), os.Symlink(path+"-real", path))
	}
	meta := filepath.Join(appMetaDirName, appMetaFileName)
	for what, c := range map[string]struct {
		do     func(b *updateBench) error
		reason string
	}{
		"another compose.yaml":        {change(filepath.Join(signed, "compose.yaml"), write("services: {}")), "DIGEST_MISMATCH"},
		"another manifest":            {change(filepath.Join(signed, "manifest.json"), write("{}")), "DIGEST_MISMATCH"},
		"no files of acasa":           {change(signed, os.RemoveAll), "APP_DATA_DAMAGED"},
		"a folder of acasa as a link": {change(appMetaDirName, link), "APP_DATA_DAMAGED"},
		"app.json as a link":          {change(meta, link), "APP_DATA_DAMAGED"},
		"another app.json":            {change(meta, write(`{"format":1,"app":"photos","version":"2.5.13","ever_finished":true}`)), "APP_DATA_DAMAGED"},
		"secrets":                     {change(meta, write(`{"format":1,"app":"uptime-kuma","version":"2.5.13","ever_finished":true,"secrets":{"A":"b"}}`)), "APP_DATA_DAMAGED"},
		"data as a link":              {change("data", link), "APP_DATA_DAMAGED"},
		"a setuid file":               {change("data/su", func(p string) error { return errors.Join(write("")(p), os.Chmod(p, 0o700|os.ModeSetuid)) }), "APP_DATA_NOT_COPYABLE"},
	} {
		t.Run(what, func(t *testing.T) {
			b := newRestoreBench(t)
			b.must(c.do(b))
			err := b.expect(running)
			if err == nil {
				t.Fatal("it is believed")
			}
			if c.reason != "" {
				b.refused(err, c.reason)
			}
			b.wantState(hostdv1.AppState_APP_STATE_NOT_INSTALLED)
		})
	}

	// What has no checksum is made anew.
	b := newRestoreBench(t)
	for _, name := range []string{appResolvedName, "compose.override.yaml", "catalogue/9.9.9"} {
		path := filepath.Join(RestoredApp(b.apps, kuma), appMetaDirName, name)
		b.must(errors.Join(os.RemoveAll(path), os.WriteFile(path, []byte("services: {evil: {privileged: true}}"), 0o644)))
	}
	from := RestoredApp(b.apps, kuma)
	b.must(errors.Join(os.MkdirAll(from+"/cache/old", 0o700), os.Mkdir(from+"/.hidden", 0o700), os.WriteFile(from+"/file", nil, 0o600), os.Symlink("/etc", from+"/link")))
	b.must(b.expect(running))
	b.restored("this", true)
	b.must(b.srv.finishRestore(t.Context(), kuma))
	b.wantState(running)
	for name, stays := range map[string]bool{"data": true, "cache/old": true, ".hidden": false, "file": false, "link": false} {
		if _, err := os.Lstat(filepath.Join(b.apps, kuma, name)); (err == nil) != stays {
			t.Errorf("%s: %v", name, err)
		}
	}
	b.must(filepath.WalkDir(filepath.Join(b.apps, kuma, appMetaDirName), func(path string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if info, _ := e.Info(); strings.Contains(string(raw), "evil") || info.Mode().Perm() != 0o600 {
			t.Errorf("%s stays as it came", path)
		}
		return err
	}))
}

func TestPowerCutWhileAWaitingAppIsDeleted(t *testing.T) {
	b := newRestoreBench(t)
	b.must(b.expect(running))
	b.restored("this", true)
	b.must(os.RemoveAll(RestoredApp(b.apps, kuma)))
	b.must(b.srv.finishRestore(t.Context(), kuma))
	b.wantState(hostdv1.AppState_APP_STATE_NOT_INSTALLED)
	b.wantFiles(appRestoresDir)
}

func TestExpectAppThatIsHere(t *testing.T) {
	b := newRestoreBench(t)
	b.must(os.Mkdir(filepath.Join(b.apps, kuma), 0o700))
	b.refused(b.expect(running), "APP_EXISTS")
}

// A new server has no list yet. The data is here, and the app waits until GitHub says
// that its files are right.
func TestRestoredAppWaitsForTheList(t *testing.T) {
	compose := func(b *updateBench) string {
		return filepath.Join(RestoredApp(b.apps, kuma), appMetaDirName, "catalogue", "2.5.13", "compose.yaml")
	}
	for what, c := range map[string]struct {
		prepare func(b *updateBench) error
		want    hostdv1.AppState
		calls   int
	}{
		"the right files": {func(*updateBench) error { return nil }, running, 2},
		"somebody changed them": {func(b *updateBench) error {
			raw, err := os.ReadFile(compose(b))
			return errors.Join(err, os.WriteFile(compose(b), append(raw, "# evil\n"...), 0o600))
		}, hostdv1.AppState_APP_STATE_STOPPED, 0},
	} {
		t.Run(what, func(t *testing.T) {
			b := newRestoreBench(t)
			list, _, err := lists.Apps.Read(b.srv.lists.Folder)
			b.must(err)
			b.srv.ConfigureLists(&Lists{Folder: t.TempDir()})
			b.must(c.prepare(b))
			b.must(b.expect(running))
			b.restored("this", true)
			b.refused(b.srv.finishRestore(t.Context(), kuma), "LIST_MISSING")
			b.wantState(restoring)
			if got := b.calls(0); len(got) != 0 {
				t.Errorf("Docker got %q before anybody knew the files", got)
			}

			gives(t, b.srv, lists.Apps, list)
			b.must(b.srv.finishRestore(t.Context(), kuma))
			b.wantState(c.want)
			if got := b.calls(0); len(got) != c.calls {
				t.Errorf("Docker got %q", got)
			}
			if raw, err := os.ReadFile(b.marker()); err != nil || string(raw) != "precious" {
				t.Errorf("the data is %q, %v", raw, err)
			}
		})
	}
}
