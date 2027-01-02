package hostd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/lists"
)

func TestTheListsComeOnlyFromTheirFolder(t *testing.T) {
	h := claimed(t)
	good, looks, answer := h.list(7, nil), 0, error(nil)
	h.server.lists.Load = func(context.Context) error {
		looks++
		if answer == nil {
			gives(t, h.server, lists.Versions, good)
		}
		return answer
	}
	h.server.lists.Pause = time.Hour
	tries := func(wantLooks int, want string) {
		t.Helper()
		looks = 0
		_, err := h.makePlan(updateTo("v1.1.0"))
		h.want(want, err)
		if looks != wantLooks {
			t.Errorf("it looked %d times, want %d", looks, wantLooks)
		}
	}
	tries(1, "") // there was none yet
	tries(0, "") // a new one is enough

	h.clock = h.clock.Add(listIsNew)
	tries(0, "") // GitHub must not be asked too often
	h.server.lists.Pause = 0
	tries(1, "")

	answer = errors.New("no internet")
	h.clock = h.clock.Add(lists.Oldest - time.Minute)
	tries(1, "")
	h.clock = h.clock.Add(time.Minute)
	tries(1, "LIST_ENDED")
	answer = nil
	tries(1, "")

	h.server.lists = nil
	tries(0, "NO_CHANNEL")
	if res, err := h.client.GetLists(t.Context(), &hostdv1.GetListsRequest{Look: true}); err != nil || res.GetVersions() != nil || res.GetApps() != nil {
		t.Errorf("a version that looks for nothing has %v, %v", res, err)
	}
}

func TestGetListsSaysWhatTheLastLookBrought(t *testing.T) {
	h := claimed(t)
	get := func(look, newest bool) {
		t.Helper()
		res, err := h.client.GetLists(t.Context(), &hostdv1.GetListsRequest{Look: look})
		if err != nil || string(res.GetVersions().GetText()) != "a list" || res.GetVersions().GetNewest() != newest || res.GetApps() != nil {
			t.Errorf("got %v, %v", res, err)
		}
	}
	gives(t, h.server, lists.Versions, []byte("a list"))
	get(false, true)
	h.server.lists.Load = func(ctx context.Context) error {
		time.Sleep(20 * time.Millisecond) // the clock of the file system is coarse
		return lists.Fetch(ctx, channel.At("http://127.0.0.1:1"), "stable", h.server.lists.Folder)
	}
	get(false, true)
	get(true, false)
}

func TestWaitingLongerWhenGitHubRefuses(t *testing.T) {
	h, looks, refuses := claimed(t), 0, true
	l := h.server.lists
	l.Pause = time.Minute
	l.Load = func(context.Context) error {
		looks++
		file := filepath.Join(l.Folder, "refused")
		if refuses {
			return os.WriteFile(file, nil, 0o600)
		}
		return os.Remove(file)
	}
	after := func(pause time.Duration, want int) {
		t.Helper()
		looks = 0
		if !l.looked.IsZero() {
			l.looked = time.Now().Add(-pause)
		}
		h.server.look(t.Context())
		if looks != want {
			t.Errorf("after %s: %d looks, want %d", pause, looks, want)
		}
	}
	after(0, 1)
	after(119*time.Second, 0)
	after(2*time.Minute, 1)
	after(239*time.Second, 0)
	for range 10 {
		after(longestPause, 1)
	}
	refuses = false
	after(59*time.Minute, 0)
	after(longestPause, 1)
	after(time.Minute, 1)
}

func TestAListIsntNewWhenNothingHasLooked(t *testing.T) {
	h := claimed(t)
	l := h.server.lists
	l.Pause = 0
	newest := func(load func(context.Context) error) bool {
		t.Helper()
		l.Load = load
		got, err := h.client.GetLists(t.Context(), &hostdv1.GetListsRequest{Look: true})
		if err != nil {
			t.Fatal(err)
		}
		return got.GetVersions().GetNewest()
	}
	if err := lists.Versions.Put(l.Folder, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if newest(func(context.Context) error { return errors.New("the service doesn't start") }) {
		t.Error("the old list counts as new")
	}
	looks := func(context.Context) error {
		return os.WriteFile(filepath.Join(l.Folder, "looked"), nil, 0o600)
	}
	if !newest(looks) {
		t.Error("the list doesn't count after a look")
	}
}
