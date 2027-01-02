package hostd

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

func (b *updateBench) pack() (*hostdv1.PackAppResponse, error) {
	return b.srv.packApp(b.t.Context(), kuma)
}

// packed is the marker in the file for the backup.
func (b *updateBench) packed() string {
	b.t.Helper()
	f, err := os.Open(PackedApp(b.srv.dir, kuma))
	if err != nil {
		b.t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	for r := tar.NewReader(f); ; {
		h, err := r.Next()
		if err != nil {
			b.t.Fatal(err)
		}
		if h.Name == "./data/marker" {
			raw, err := io.ReadAll(r)
			if err != nil {
				b.t.Fatal(err)
			}
			return string(raw)
		}
	}
}

func (b *updateBench) calls(from int) []string {
	b.rt.mu.Lock()
	defer b.rt.mu.Unlock()
	return slices.Clone(b.rt.calls[from:])
}

func (b *updateBench) wantFiles(folder string, want ...string) {
	b.t.Helper()
	entries, err := os.ReadDir(filepath.Join(b.srv.dir, folder))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		b.t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, want) {
		b.t.Errorf("%s has %q, want %q", folder, names, want)
	}
}

func TestPackApp(t *testing.T) {
	b := newUpdateBench(t)
	if _, err := b.srv.PackApp(t.Context(), &hostdv1.PackAppRequest{AppId: kuma}); err == nil {
		t.Fatal("somebody who isn't root may stop an app")
	}
	before := len(b.calls(0))
	app, err := b.pack()
	if err != nil {
		t.Fatal(err)
	}
	if app.GetVersion() != "2.5.13" || app.GetHostPort() == 0 || app.GetState() != running {
		t.Errorf("got %v", app)
	}
	if got := b.calls(before); !slices.Equal(got, []string{"stop:acasa-" + kuma, "start:acasa-" + kuma}) {
		t.Errorf("the app got %q", got)
	}
	if got := b.packed(); got != "precious" {
		t.Errorf("packed %q", got)
	}
	b.wantFiles(appHoldsDir)
	b.wantFiles(packedDir, kuma+".tar")

	// A stopped app stays stopped, and the next file replaces the last one.
	if _, err := b.srv.StopApp(t.Context(), &hostdv1.StopAppRequest{AppId: kuma}); err != nil {
		t.Fatal(err)
	}
	b.write("newer")
	before = len(b.calls(0))
	if app, err = b.pack(); err != nil || app.GetState() != hostdv1.AppState_APP_STATE_STOPPED {
		t.Fatalf("got %v, %v", app, err)
	}
	if got := b.calls(before); len(got) != 0 {
		t.Errorf("a stopped app got %q", got)
	}
	if got := b.packed(); got != "newer" {
		t.Errorf("packed %q", got)
	}

	// An app of which only the data is left is packed, too.
	if _, err := b.srv.RemoveApp(t.Context(), &hostdv1.RemoveAppRequest{AppId: kuma}); err != nil {
		t.Fatal(err)
	}
	if app, err = b.pack(); err != nil || app.GetState() != hostdv1.AppState_APP_STATE_REMOVED {
		t.Errorf("got %v, %v", app, err)
	}
}

func TestPackAppRefuses(t *testing.T) {
	for reason, prepare := range map[string]func(b *updateBench){
		"BUSY":               func(b *updateBench) { b.srv.appBusy[kuma] = true },
		"DOCKER_UNAVAILABLE": func(b *updateBench) { b.rt.pingErr = errors.New("no Docker") },
		"NO_SPACE": func(b *updateBench) {
			b.srv.appCfg.FreeSpace = func(string) (uint64, error) { return packReserve, nil }
		},
		"APP_DATA_NOT_COPYABLE": func(b *updateBench) {
			if err := os.Chmod(b.marker(), 0o700|os.ModeSetuid); err != nil {
				b.t.Fatal(err)
			}
		},
		"APP_UNFINISHED": func(b *updateBench) {
			dir := filepath.Join(b.apps, kuma)
			meta, _, err := readAppMeta(dir)
			meta.EverFinished = false
			if err = errors.Join(err, writeAppMeta(dir, meta, true)); err != nil {
				b.t.Fatal(err)
			}
		},
	} {
		t.Run(reason, func(t *testing.T) {
			b := newUpdateBench(t)
			prepare(b)
			before := len(b.calls(0))
			_, err := b.pack()
			b.refused(err, reason)
			if got := b.calls(before); len(got) != 0 {
				t.Errorf("the app got %q", got)
			}
			b.wantFiles(packedDir)
		})
	}
}

func TestPackAppFails(t *testing.T) {
	// It runs again also when it could not be packed or not even stopped.
	b := newUpdateBench(t)
	b.rt.stopErr = errors.New("no")
	_, err := b.pack()
	b.refused(err, "CONTAINER_STOP_FAILED")
	if got := b.calls(len(b.calls(0)) - 1); got[0] != "start:acasa-"+kuma {
		t.Errorf("at last, it got %q", got)
	}
	b.wantFiles(appHoldsDir)
	b.wantFiles(packedDir)

	// What doesn't start is no good backup, and its hold waits for the next start.
	b.rt.stopErr, b.rt.startErr, b.rt.upErr = nil, errors.New("no"), errors.New("no")
	_, err = b.pack()
	b.refused(err, "CONTAINER_START_FAILED")
	b.wantFiles(appHoldsDir, kuma)
	b.wantFiles(packedDir)

	// An admin who stops the app counts more than the hold.
	if _, err := b.srv.StopApp(t.Context(), &hostdv1.StopAppRequest{AppId: kuma}); err != nil {
		t.Fatal(err)
	}
	b.wantFiles(appHoldsDir)
}

// The caller goes away while the app is stopped.
func TestPackAppWithoutCaller(t *testing.T) {
	b := newUpdateBench(t)
	ctx, cancel := context.WithCancel(t.Context())
	b.rt.onStop = cancel
	if _, err := b.srv.packApp(ctx, kuma); err == nil {
		t.Log("it was faster than the end of the request")
	}
	for end := time.Now().Add(10 * time.Second); b.srv.isBusy(kuma); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the app stays busy")
		}
	}
	b.wantFiles(appHoldsDir)
	if got := b.calls(len(b.calls(0)) - 1); got[0] != "start:acasa-"+kuma {
		t.Errorf("at last, it got %q", got)
	}
}

// The power goes while the app is stopped for its backup.
func TestPackAppAfterPowerCut(t *testing.T) {
	b := newUpdateBench(t)
	b.rt.running["acasa-"+kuma] = false
	for _, path := range []string{b.srv.holdFile(kuma), PackedApp(b.srv.dir, kuma) + partSuffix} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	b.srv.ConfigureApps(b.srv.appCfg)
	b.wantFiles(packedDir)
	_, err := b.srv.StopApp(t.Context(), &hostdv1.StopAppRequest{AppId: kuma})
	b.refused(err, "BUSY")
	b.srv.finishHolds()
	for end := time.Now().Add(10 * time.Second); b.srv.isBusy(kuma); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the app stays busy")
		}
	}
	b.wantFiles(appHoldsDir)
	if app, err := b.srv.GetApp(t.Context(), &hostdv1.GetAppRequest{AppId: kuma}); err != nil || app.GetState() != running {
		t.Errorf("got %v, %v", app, err)
	}
}

func TestDockerHoldsThePortAfterAPowerCut(t *testing.T) {
	b := newUpdateBench(t)
	if _, err := b.srv.StopApp(t.Context(), &hostdv1.StopAppRequest{AppId: kuma}); err != nil {
		t.Fatal(err)
	}
	b.rt.portHeld = true
	before := len(b.calls(0))
	if _, err := b.srv.StartApp(t.Context(), &hostdv1.StartAppRequest{AppId: kuma}); err != nil {
		t.Fatal(err)
	}
	if got := b.calls(before); !slices.Equal(got, []string{"up:acasa-" + kuma, "down:acasa-" + kuma, "up:acasa-" + kuma}) {
		t.Errorf("the app got %q", got)
	}

	b.rt.onStop = func() { b.rt.portHeld = true }
	if _, err := b.pack(); err != nil {
		t.Fatal(err)
	}
	b.wantFiles(appHoldsDir)
	if !b.rt.running["acasa-"+kuma] {
		t.Error("it doesn't run after the backup")
	}
}
