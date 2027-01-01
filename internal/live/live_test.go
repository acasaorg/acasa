package live

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func next(t *testing.T, r *Reader) string {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer stop()
	events, missed, err := r.Next(ctx)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "nothing"
	case err != nil:
		return err.Error()
	case missed:
		return "missed"
	}
	s := ""
	for _, e := range events {
		s += fmt.Sprintf("%s=%v ", e.Key, e.Data)
	}
	return s
}

func want(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestOnlyTheNewestStateWaits(t *testing.T) {
	var h Hub
	r := h.Read("ana", true)
	defer r.Close()
	want(t, next(t, r), "nothing")
	for i := range 100 {
		h.Publish(Event{Key: "a", Data: i})
	}
	h.Publish(Event{Key: "b", Data: 1})
	want(t, next(t, r), "a=99 b=1 ")
	want(t, next(t, r), "nothing")
}

func TestWhoSeesWhat(t *testing.T) {
	var h Hub
	ana, ion, dan := h.Read("ana", true), h.Read("ion", false), h.Read("dan", false)
	h.Publish(Event{Key: "of ion", Data: 1, Account: "ion"})
	h.Publish(Event{Key: "private ion", Data: 1, Account: "ion", Private: true})
	h.Publish(Event{Key: "private ana", Data: 1, Account: "ana", Private: true})
	h.Publish(Event{Key: "of the server", Data: 1})
	want(t, next(t, ana), "of ion=1 private ana=1 of the server=1 ")
	want(t, next(t, ion), "of ion=1 private ion=1 ")
	want(t, next(t, dan), "nothing")
}

// Somebody who doesn't read must not slow down the others or fill the memory.
func TestAReaderThatDoesNotRead(t *testing.T) {
	var h Hub
	lazy, busy := h.Read("ana", true), h.Read("ana", true)
	for i := range 10 * maxWaiting {
		h.Publish(Event{Key: fmt.Sprint(i), Data: i})
		if got := next(t, busy); got != fmt.Sprintf("%d=%d ", i, i) {
			t.Fatal(got)
		}
	}
	if len(lazy.waiting) > maxWaiting || len(lazy.order) > maxWaiting {
		t.Errorf("%d events wait", len(lazy.waiting))
	}
	want(t, next(t, lazy), "missed")
	h.Publish(Event{Key: "after", Data: 1})
	want(t, next(t, lazy), "after=1 ")
}

func TestStopping(t *testing.T) {
	var h Hub
	var wg sync.WaitGroup
	for range 5 {
		r := h.Read("ana", true)
		wg.Go(func() {
			if _, _, err := r.Next(t.Context()); !errors.Is(err, ErrClosed) {
				t.Errorf("got %v", err)
			}
		})
	}
	h.Close()
	wg.Wait()
	want(t, next(t, h.Read("ana", true)), ErrClosed.Error())
}

func TestWhoComesLaterGetsTheNewest(t *testing.T) {
	var h Hub
	h.Publish(Event{Key: "numbers", Data: 1, Keep: true})
	h.Publish(Event{Key: "numbers", Data: 2, Keep: true})
	h.Publish(Event{Key: "gone", Data: 1})
	ana, ion := h.Read("ana", true), h.Read("ion", false)
	want(t, next(t, ana), "numbers=2 ")
	want(t, next(t, ana), "nothing")
	want(t, next(t, ion), "nothing") // only admins may see it
}
