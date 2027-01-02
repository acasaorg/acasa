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

	"golang.org/x/sys/unix"
	"google.golang.org/grpc/codes"

	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/updates/appupdate"
)

const newerCompose = `services:
  uptime-kuma:
    image: ` + newerImage + `
    restart: unless-stopped
    volumes:
      - ${APP_DATA}/data:/app/data
`

const newerImage = "docker.io/louislam/uptime-kuma:2.6.0@sha256:aaaa60d8f4f2b103425ae4206ddbb2f2cc8f01b3280c7b9f9b4f1a5dc9eb279e"

// updateBench is a server on which Uptime Kuma 2.5.13 runs, with one file of its user.
type updateBench struct {
	t    *testing.T
	srv  *Server
	rt   *stubRuntime
	apps string
	now  *time.Time
}

func newUpdateBench(t *testing.T) *updateBench {
	t.Helper()
	srv, rt, appsDir, now := setupAppServer(t)
	srv.giveUp = 20 * time.Millisecond
	if _, err := srv.InstallApp(t.Context(), uptimeKumaReq(t, 1, "2.5.13", "", *now)); err != nil {
		t.Fatal(err)
	}
	b := &updateBench{t, srv, rt, appsDir, now}
	b.write("precious")
	return b
}

func (b *updateBench) marker() string { return filepath.Join(b.apps, kuma, "data", "marker") }

func (b *updateBench) write(text string) {
	b.t.Helper()
	if err := os.WriteFile(b.marker(), []byte(text), 0o600); err != nil {
		b.t.Fatal(err)
	}
}

func (b *updateBench) prepare(version string) error {
	b.t.Helper()
	req := uptimeKumaReq(b.t, 2, version, newerCompose, *b.now)
	_, err := b.srv.PrepareAppUpdate(b.t.Context(), &hostdv1.PrepareAppUpdateRequest{
		AppId: kuma, Version: version, CatalogueEnvelope: req.GetCatalogueEnvelope(), ManifestJson: req.GetManifestJson(), ComposeYaml: req.GetComposeYaml(),
	})
	return err
}

func (b *updateBench) update() error {
	_, err := b.srv.UpdateApp(b.t.Context(), &hostdv1.UpdateAppRequest{AppId: kuma, Version: "2.6.0"})
	return err
}

// at runs something when the containers start for this version.
func (b *updateBench) at(do func(version string) error) {
	b.rt.onHealth = func() error {
		meta, _, err := readAppMeta(filepath.Join(b.apps, kuma))
		if err != nil {
			return err
		}
		return do(meta.Version)
	}
}

func (b *updateBench) refuseNew() {
	b.at(func(version string) error {
		if version == "2.6.0" {
			return errors.Join(os.WriteFile(b.marker(), []byte("migrated"), 0o600), errors.New("no answer"))
		}
		return nil
	})
}

func (b *updateBench) want(version, marker string, state hostdv1.AppState, result hostdv1.AppUpdateResult, reason string) {
	b.t.Helper()
	app, err := b.srv.GetApp(b.t.Context(), &hostdv1.GetAppRequest{AppId: kuma})
	if err != nil {
		b.t.Fatal(err)
	}
	last := app.GetLastUpdate()
	if app.GetVersion() != version || app.GetState() != state || last.GetResult() != result || last.GetReason() != reason {
		b.t.Errorf("got %v", app)
	}
	if raw, err := os.ReadFile(b.marker()); marker != "" && (err != nil || string(raw) != marker) {
		b.t.Errorf("the data is %q, %v, want %q", raw, err, marker)
	}
}

func (b *updateBench) folders() []string {
	b.t.Helper()
	entries, err := os.ReadDir(b.apps)
	if err != nil {
		b.t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		name, _, _ := strings.Cut(e.Name(), "-"+kuma+"-")
		names = append(names, name)
	}
	return names
}

func (b *updateBench) refused(err error, reason string) {
	b.t.Helper()
	if _, r := errorReason(err); r != reason {
		b.t.Errorf("got %v, want %s", err, reason)
	}
}

const (
	running  = hostdv1.AppState_APP_STATE_RUNNING
	updated  = hostdv1.AppUpdateResult_APP_UPDATE_RESULT_UPDATED
	kept     = hostdv1.AppUpdateResult_APP_UPDATE_RESULT_KEPT
	returned = hostdv1.AppUpdateResult_APP_UPDATE_RESULT_RETURNED
)

func TestUpdateApp(t *testing.T) {
	b := newUpdateBench(t)
	b.refused(b.update(), "NOT_PREPARED")
	if err := b.prepare("2.6.0"); err != nil {
		t.Fatal(err)
	}
	b.at(func(string) error {
		app, err := b.srv.GetApp(t.Context(), &hostdv1.GetAppRequest{AppId: kuma})
		if err != nil || app.GetState() != hostdv1.AppState_APP_STATE_UPDATING || app.GetLastUpdate().GetResult() != 0 {
			t.Errorf("during the update: %v, %v", app, err)
		}
		_, err = b.srv.StopApp(t.Context(), &hostdv1.StopAppRequest{AppId: kuma})
		b.refused(err, "BUSY")
		return os.WriteFile(b.marker(), []byte("migrated"), 0o600)
	})
	if err := b.update(); err != nil {
		t.Fatal(err)
	}
	b.want("2.6.0", "migrated", running, updated, "")
	if got := b.folders(); !slices.Equal(got, []string{".acasa-back", kuma}) {
		t.Errorf("the folders are %v", got)
	}
	b.refused(b.update(), "NOT_NEWER")
	b.refused(b.prepare("2.5.13"), "NOT_NEWER")

	*b.now = b.now.Add(keepCopies - time.Minute)
	b.srv.sweepApps(t.Context())
	if len(b.folders()) != 2 || len(b.rt.images) > 0 {
		t.Errorf("gone too early: %v, %v", b.folders(), b.rt.images)
	}
	*b.now = b.now.Add(time.Minute)
	b.srv.sweepApps(t.Context())
	if got := b.folders(); !slices.Equal(got, []string{kuma}) || !slices.Equal(b.rt.images, []string{kumaImage}) {
		t.Errorf("after a week: %v, deleted the images %v", got, b.rt.images)
	}
}

func TestABadVersionGoesBack(t *testing.T) {
	b := newUpdateBench(t)
	if err := b.prepare("2.6.0"); err != nil {
		t.Fatal(err)
	}
	// A blocked version may still come back.
	b.srv.mu.Lock()
	seen, err := b.srv.loadCatalogueSeenLocked()
	if err == nil {
		seen.Blocked = map[string]map[string]string{kuma: {"2.5.13": "bad"}}
		err = b.srv.saveCatalogueSeenLocked(seen)
	}
	b.srv.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	b.refuseNew()
	if err := b.update(); err != nil {
		t.Fatal(err)
	}
	b.want("2.5.13", "precious", running, returned, "HEALTH_CHECK_FAILED")
	if got := b.folders(); !slices.Equal(got, []string{".acasa-back", ".acasa-failed", kuma}) {
		t.Errorf("the folders are %v", got)
	}
	*b.now = b.now.Add(keepCopies)
	b.srv.sweepApps(t.Context())
	if got := b.folders(); !slices.Equal(got, []string{kuma}) || !slices.Equal(b.rt.images, []string{newerImage}) {
		t.Errorf("after a week: %v, deleted the images %v", got, b.rt.images)
	}
}

// Every step has just begun when the power goes.
func TestThePowerGoesDuringAnUpdate(t *testing.T) {
	for _, step := range []appupdate.Step{appupdate.Stopping, appupdate.Starting, appupdate.Returning, appupdate.StartingOld} {
		t.Run(string(step), func(t *testing.T) {
			b := newUpdateBench(t)
			if err := b.prepare("2.6.0"); err != nil {
				t.Fatal(err)
			}
			w := &updating{b.srv, b.srv.appCfg}
			u := appupdate.Update{ID: "abc", App: kuma, From: "2.5.13", To: "2.6.0", Step: step}
			if step == appupdate.Returning || step == appupdate.StartingOld {
				u.Result = appupdate.Returned
			}
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(os.MkdirAll(filepath.Join(b.srv.dir, appUpdatesDir), 0o700))
			must(w.Save(u))
			if step != appupdate.Stopping {
				must(w.TakeDown(t.Context(), u))
				must(w.Copy(t.Context(), u))
				must(w.UseNew(t.Context(), u))
				b.write("migrated")
			} else {
				must(os.Mkdir(w.path(appBackPrefix, u)+partSuffix, 0o700))
			}
			if step == appupdate.Returning { // right between the two renames
				must(w.moveAside(w.app(u), w.path(appFailedPrefix, u)))
			}
			if step == appupdate.StartingOld {
				must(w.BringBack(t.Context(), u))
			}

			next := New(b.srv.dir, "v1.0.0", nil, nil)
			next.now, next.giveUp = b.srv.now, time.Second
			next.ConfigureApps(b.srv.appCfg)
			b.srv = next
			list, err := next.ListApps(t.Context(), &hostdv1.ListAppsRequest{})
			if err != nil || len(list.GetApps()) != 1 || list.GetApps()[0].GetState() != hostdv1.AppState_APP_STATE_UPDATING {
				t.Errorf("before it goes on: %v, %v", list, err)
			}
			next.finishUpdates()
			for next.isBusy(kuma) {
				time.Sleep(time.Millisecond)
			}
			result := returned
			if step == appupdate.Stopping {
				result = kept
			}
			b.want("2.5.13", "precious", running, result, appupdate.Interrupted)
		})
	}
}

func TestAStuckUpdate(t *testing.T) {
	b := newUpdateBench(t)
	if err := b.prepare("2.6.0"); err != nil {
		t.Fatal(err)
	}
	const stuck = hostdv1.AppState_APP_STATE_UPDATE_STUCK
	b.at(func(string) error { return errors.New("no answer") })
	b.refused(b.update(), "HEALTH_CHECK_FAILED")
	b.want("2.5.13", "precious", stuck, 0, "")
	_, err := b.srv.StopApp(t.Context(), &hostdv1.StopAppRequest{AppId: kuma})
	b.refused(err, "UPDATE_STUCK")
	b.srv.sweepApps(t.Context())
	if got := b.folders(); !slices.Equal(got, []string{".acasa-back", ".acasa-failed", kuma}) {
		t.Errorf("the folders are %v", got)
	}
	start := func() error {
		_, err := b.srv.StartApp(t.Context(), &hostdv1.StartAppRequest{AppId: kuma})
		return err
	}
	b.refused(start(), "HEALTH_CHECK_FAILED")
	b.want("2.5.13", "precious", stuck, 0, "")

	b.rt.onHealth = nil
	if err := start(); err != nil {
		t.Fatal(err)
	}
	b.want("2.5.13", "precious", running, returned, "HEALTH_CHECK_FAILED")
}

func TestDeleteAStuckApp(t *testing.T) {
	b := newUpdateBench(t)
	if err := b.prepare("2.6.0"); err != nil {
		t.Fatal(err)
	}
	b.at(func(string) error { return errors.New("no answer") })
	b.refused(b.update(), "HEALTH_CHECK_FAILED")
	approveDeletion(t, b.srv)
	if _, err := b.srv.RemoveApp(t.Context(), &hostdv1.RemoveAppRequest{AppId: kuma, DeleteData: true}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(b.rt.images)
	if got := b.folders(); len(got) > 0 || !slices.Equal(slices.Compact(b.rt.images), []string{kumaImage, newerImage}) {
		t.Errorf("left: %v, deleted the images %v", got, b.rt.images)
	}
	if list, err := b.srv.ListApps(t.Context(), &hostdv1.ListAppsRequest{}); err != nil || len(list.GetApps()) > 0 {
		t.Errorf("still here: %v, %v", list, err)
	}
}

// Nothing stops the app when it is clear before that the update can't work.
func TestAnUpdateIsRefusedInTime(t *testing.T) {
	b := newUpdateBench(t)
	free := b.srv.appCfg.FreeSpace
	secret := filepath.Join(b.apps, kuma, "data", "program")
	for reason, c := range map[string]struct{ before, after func() }{
		"NO_SPACE": {
			func() {
				b.srv.appCfg.FreeSpace = func(string) (uint64, error) { return minDockerFreeBytes, nil }
				b.big(600 << 20)
			},
			func() { b.srv.appCfg.FreeSpace = free; b.write("precious") },
		},
		"APP_DATA_NOT_COPYABLE": {
			func() {
				if err := errors.Join(os.WriteFile(secret, nil, 0o600), os.Chmod(secret, 0o755|os.ModeSetuid)); err != nil {
					t.Fatal(err)
				}
			},
			func() { _ = os.Remove(secret) },
		},
		"IMAGE_PULL_FAILED": {
			func() { b.rt.pullErr = errors.New("no internet") }, func() { b.rt.pullErr = nil },
		},
		"APP_NOT_RUNNING": {
			func() { b.rt.running["acasa-"+kuma] = false }, func() { b.rt.running["acasa-"+kuma] = true },
		},
	} {
		b.rt.calls = nil
		c.before()
		b.refused(b.prepare("2.6.0"), reason)
		c.after()
		if slices.ContainsFunc(b.rt.calls, func(call string) bool { return !strings.HasPrefix(call, "pull:") }) {
			t.Errorf("%s: %v", reason, b.rt.calls)
		}
	}
	b.want("2.5.13", "precious", running, 0, "")
}

func (b *updateBench) big(size int64) {
	b.t.Helper()
	f, err := os.Create(b.marker())
	if err == nil {
		err = errors.Join(unix.Fallocate(int(f.Fd()), 0, 0, size), f.Close())
	}
	if err != nil {
		b.t.Fatal(err)
	}
}

// The update goes on when acasad goes away.
func TestAnUpdateNeedsNobody(t *testing.T) {
	b := newUpdateBench(t)
	if err := b.prepare("2.6.0"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	goOn := make(chan struct{})
	b.at(func(string) error { cancel(); <-goOn; return nil })
	_, err := b.srv.UpdateApp(ctx, &hostdv1.UpdateAppRequest{AppId: kuma, Version: "2.6.0"})
	if c, _ := errorReason(err); c != codes.Canceled {
		t.Errorf("got %v", err)
	}
	close(goOn)
	for b.srv.isBusy(kuma) {
		time.Sleep(time.Millisecond)
	}
	b.want("2.6.0", "precious", running, updated, "")
}
