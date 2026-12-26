package appupdate_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/updates/appupdate"
)

// data is what lies in the folder of an app: which version wrote it last, and how
// often people saved something.
type data struct {
	version string
	saved   int
}

// world is a server with one app. Everything in it survives a power cut, except the
// running app.
type world struct {
	now     time.Time
	live    *data // nil when there is no folder
	running string
	open    bool
	points  map[string]data
	aside   map[string]data

	calls    []string
	cutAt    int // the power goes at this call, counted from 1
	cutAfter bool
	fail     map[string]error // by the name of the call
	before   func(call string)
}

type powerCut struct{}

func newWorld() *world {
	return &world{
		now:  time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC),
		live: &data{"old", 10}, running: "old", open: true,
		points: map[string]data{}, aside: map[string]data{}, fail: map[string]error{},
	}
}

func (w *world) call(name string, change func() error) error {
	w.calls = append(w.calls, name)
	if w.before != nil {
		w.before(name)
	}
	last := len(w.calls) == w.cutAt
	if last && !w.cutAfter {
		panic(powerCut{})
	}
	if err := w.fail[name]; err != nil {
		return err
	}
	err := change()
	if last {
		panic(powerCut{})
	}
	return err
}

// cut runs something and says whether the power went.
func (w *world) cut(run func()) (cut bool) {
	defer func() {
		switch r := recover().(type) {
		case nil:
		case powerCut:
			cut = true
			w.cutAt, w.calls = 0, nil
		default:
			panic(r)
		}
	}()
	run()
	return false
}

// save is a person who uses the app.
func (w *world) save(n int) bool {
	if !w.open || w.running == "" || w.live == nil {
		return false
	}
	w.live.saved += n
	return true
}

func (w *world) FreeBytes(context.Context, string) (uint64, error) { return 100 << 30, nil }

func (w *world) Pull(context.Context, string, map[string]string) error {
	return w.call("pull", func() error { return nil })
}

func (w *world) PreStopHook(context.Context, string) error {
	return w.call("hook", func() error { return nil })
}

func (w *world) Stop(context.Context, string) error {
	return w.call("stop", func() error { w.running = ""; return nil })
}

func (w *world) Start(_ context.Context, _ string, images map[string]string) error {
	version := map[string]string{oldDigest: "old", newDigest: "new", v3Digest: "newer"}[images["app"]]
	return w.call("start "+version, func() error {
		switch {
		case w.live == nil:
			return errors.New("the app has no folder")
		case version == "old" && w.live.version != "old":
			return errors.New("an old version can't read newer data") // as in spike 2
		}
		w.running, w.live.version = version, version
		return nil
	})
}

func (w *world) HealthCheck(context.Context, string) error {
	return w.call("check", func() error { return nil })
}

func (w *world) Close(context.Context, string, string) error {
	return w.call("close", func() error { w.open = false; return nil })
}

func (w *world) Open(context.Context, string) error {
	return w.call("open", func() error { w.open = true; return nil })
}

func (w *world) WarmCopy(context.Context, string, string, string) error {
	return w.call("first copy", func() error { return nil })
}

func (w *world) CreateImmutable(_ context.Context, _, _, update string) (appupdate.Snapshot, error) {
	err := w.call("save point", func() error { w.points["point-"+update] = *w.live; return nil })
	return appupdate.Snapshot{ID: "point-" + update, ReadOnly: true}, err
}

func (w *world) MoveFailedDataAside(_ context.Context, _, _, update string) (string, error) {
	path := "/data/aside-" + update
	return path, w.call("move aside", func() error {
		if _, done := w.aside[path]; !done {
			w.aside[path], w.live = *w.live, nil
		}
		return nil
	})
}

func (w *world) RestoreFromImmutable(_ context.Context, _, _, point string) error {
	return w.call("restore", func() error {
		saved, ok := w.points[point]
		if !ok {
			return errors.New("the rollback point is gone")
		}
		w.live = &saved
		return nil
	})
}

func (w *world) DeleteSnapshot(_ context.Context, _, point string) error {
	delete(w.points, point)
	return nil
}

func (w *world) DeleteFailedData(_ context.Context, path string) error {
	delete(w.aside, path)
	return nil
}

// start is what acasa-hostd has after a start.
func (w *world) start(t *testing.T, folder string) *appupdate.Orchestrator {
	t.Helper()
	o, err := appupdate.New(appupdate.Config{
		JournalDir: folder, Runtime: w, Snapshotter: w, Gateway: w, Space: w,
		Now: func() time.Time { return w.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = o.Close() })
	return o
}

func (w *world) want(t *testing.T, version string, saved int) {
	t.Helper()
	if w.running != version || !w.open || w.live == nil || w.live.saved != saved {
		t.Errorf("version %q runs, door open: %v, data: %+v; want %q with %d", w.running, w.open, w.live, version, saved)
	}
}
