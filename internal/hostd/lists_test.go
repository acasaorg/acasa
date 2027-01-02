package hostd

import (
	"context"
	"errors"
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
		return lists.Fetch(ctx, channel.Source{Site: "http://127.0.0.1:1"}, "stable", h.server.lists.Folder)
	}
	get(false, true)
	get(true, false)
}
