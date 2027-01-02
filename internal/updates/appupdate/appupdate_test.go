package appupdate_test

import (
	"context"
	"errors"
	"testing"

	"github.com/acasaorg/acasa/internal/updates/appupdate"
)

// folder is that of an app: which version it is set up for, which one wrote the data
// last, and the data.
type folder struct{ version, wroteLast, data string }

// world is a server with one app. Everything in it survives a power cut, but the
// containers only run again if nobody took them down.
type world struct {
	t       *testing.T
	disk    appupdate.Update
	live    *folder
	copied  *folder
	aside   *folder
	running string
	refuses map[string]bool // versions that don't pass their check
	fail    map[string]error

	fills, full  bool // the new version fills the disk
	calls, cutAt int
	cutAfter     bool
}

type powerCut struct{}

func newWorld(t *testing.T) *world {
	return &world{t: t, live: &folder{"1", "1", "photos"}, running: "1", refuses: map[string]bool{}, fail: map[string]error{}}
}

func (w *world) call(name string, change func() error) error {
	w.calls++
	last := w.calls == w.cutAt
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

func (w *world) Save(u appupdate.Update) error {
	return w.call("save", func() error {
		if w.full {
			return errors.New("the disk is full")
		}
		w.disk = u
		return nil
	})
}

func (w *world) TakeDown(context.Context, appupdate.Update) error {
	return w.call("down", func() error { w.running = ""; return nil })
}

func (w *world) Copy(context.Context, appupdate.Update) error {
	return w.call("copy", func() error {
		if w.running != "" {
			w.t.Error("the folder is copied while the app runs")
		}
		saved := *w.live
		w.copied = &saved
		return nil
	})
}

func (w *world) UseNew(_ context.Context, u appupdate.Update) error {
	return w.call("use new", func() error { w.live.version = u.To; return nil })
}

// BringBack can also stop right between its two renames.
func (w *world) BringBack(context.Context, appupdate.Update) error {
	if err := w.call("move aside", func() error {
		if w.live == nil {
			return nil
		}
		if w.aside == nil {
			w.aside, w.live = w.live, nil
		}
		return nil
	}); err != nil {
		return err
	}
	return w.call("bring back", func() error { fresh := *w.copied; w.live = &fresh; return nil })
}

func (w *world) MakeRoom(_ context.Context, u appupdate.Update, _ error) bool {
	if !w.full {
		return false
	}
	return w.call("make room", func() error {
		if u.Step != appupdate.Starting {
			w.t.Errorf("no room in the step %s", u.Step)
		}
		w.running, w.live, w.full = "", nil, false
		return nil
	}) == nil
}

func (w *world) Start(_ context.Context, _ appupdate.Update, version string) error {
	return w.call("start "+version, func() error {
		if w.live == nil || w.live.version != version {
			w.t.Fatalf("version %s starts on %+v", version, w.live)
		}
		if version == "1" && w.live.wroteLast != "1" {
			w.t.Error("an old version starts on newer data")
		}
		w.running, w.live.wroteLast = version, version
		if version == "2" {
			w.live.data, w.full = "changed by 2", w.fills
		}
		if w.refuses[version] {
			return errors.New("no answer")
		}
		return nil
	})
}

func (w *world) Reason(err error) string { return err.Error() }

// cut runs something and says whether the power went.
func (w *world) cut(run func()) (cut bool) {
	defer func() {
		switch r := recover().(type) {
		case nil:
		case powerCut:
			cut = true
		default:
			panic(r)
		}
	}()
	run()
	return false
}

func (w *world) want(result appupdate.Result) {
	w.t.Helper()
	want := folder{"1", "1", "photos"}
	if result == appupdate.Updated {
		want = folder{"2", "2", "changed by 2"}
	}
	if w.disk.Step != appupdate.Done || w.disk.Result != result || w.live == nil || *w.live != want || w.running != want.version {
		w.t.Errorf("version %q runs on %+v with the journal %+v, want %s", w.running, w.live, w.disk, result)
	}
}

func begin() *appupdate.Update { return &appupdate.Update{ID: "x", App: "kuma", From: "1", To: "2"} }

func TestUpdate(t *testing.T) {
	for name, c := range map[string]struct {
		fails   string
		refuses string
		want    appupdate.Result
		reason  string
	}{
		"good":                           {want: appupdate.Updated},
		"the containers stay":            {fails: "down", want: appupdate.Kept, reason: "no"},
		"no space for the copy":          {fails: "copy", want: appupdate.Kept, reason: "no"},
		"the new files don't work":       {fails: "use new", want: appupdate.Returned, reason: "no"},
		"the new version fills the disk": {refuses: "disk", want: appupdate.Returned, reason: "the disk is full"},
		"the new version doesn't work":   {refuses: "2", want: appupdate.Returned, reason: "no answer"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.refuses[c.refuses], w.fills = true, c.refuses == "disk"
			w.fail[c.fails] = errors.New("no")
			if err := appupdate.Run(t.Context(), w, begin()); err != nil {
				t.Fatal(err)
			}
			w.want(c.want)
			if w.disk.Reason != c.reason {
				t.Errorf("the reason is %q", w.disk.Reason)
			}
		})
	}
}

func TestNothingHappensWithoutAJournal(t *testing.T) {
	w := newWorld(t)
	w.fail["save"] = errors.New("the disk is full")
	u := begin()
	if err := appupdate.Run(t.Context(), w, u); err == nil || u.Step != "" || w.running != "1" {
		t.Errorf("got %v with %+v, and %q runs", err, u, w.running)
	}
}

// The old version doesn't start at first either. Nothing is lost, and it comes back
// as soon as it can.
func TestGoingBackGoesOn(t *testing.T) {
	for _, fails := range []string{"move aside", "bring back", "start 1"} {
		w := newWorld(t)
		w.refuses["2"] = true
		w.fail[fails] = errors.New("no")
		u := begin()
		for range 3 {
			err := appupdate.Finish(t.Context(), w, u)
			if u.Step == "" {
				err = appupdate.Run(t.Context(), w, u)
			}
			if err == nil || !u.Open() {
				t.Fatalf("%s: got %v with %+v", fails, err, u)
			}
		}
		clear(w.fail)
		if err := appupdate.Finish(t.Context(), w, u); err != nil {
			t.Fatal(err)
		}
		w.want(appupdate.Returned)
	}
}

// The power goes at every moment of a good and of a bad update, and a second time at
// every moment of what follows.
func TestPowerCuts(t *testing.T) {
	for _, c := range []struct{ bad, fills bool }{{}, {bad: true}, {bad: true, fills: true}, {fills: true}} {
		bad := c.bad || c.fills
		for _, after := range []bool{false, true} {
			first := 1
			for ; ; first++ {
				var cut bool
				for second := 1; ; second++ {
					w := newWorld(t)
					w.refuses["2"], w.fills = c.bad, c.fills
					w.cutAt, w.cutAfter = first, after
					if cut = w.cut(func() { _ = appupdate.Run(t.Context(), w, begin()) }); !cut {
						break
					}
					w.calls, w.cutAt = 0, second
					again := func() { u := w.disk; _ = appupdate.Finish(t.Context(), w, &u) }
					more := w.cut(again)
					if w.cutAt = 0; more {
						again()
					}
					if w.disk.Step != "" {
						w.want(w.disk.Result)
					} else if w.running != "1" || w.live.data != "photos" { // it never began
						t.Errorf("%q runs on %+v", w.running, w.live)
					}
					if bad && w.disk.Result == appupdate.Updated {
						t.Error("a bad version stays")
					}
					if !more {
						break
					}
				}
				if !cut {
					break
				}
			}
			if first < 7 {
				t.Errorf("only %d moments", first)
			}
		}
	}
}
