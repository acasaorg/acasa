package jobs

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/live"
)

type server struct {
	*Service
	t    *testing.T
	path string
	db   *database.DB
	hub  *live.Hub
}

func start(t *testing.T, path string, kinds ...Kind) *server {
	t.Helper()
	s := &server{t: t, path: path, hub: &live.Hub{}}
	var err error
	s.db, err = database.Open(t.Context(), path, db.Migrations())
	s.ok(err)
	s.Service = New(s.db, s.hub, kinds...)
	s.ok(s.Resume(t.Context()))
	t.Cleanup(s.end)
	return s
}

func (s *server) end() { s.Close(); _ = s.db.Close() }

func newPath(t *testing.T) string { return filepath.Join(t.TempDir(), "acasa.db") }

func (s *server) ok(err error) {
	s.t.Helper()
	if err != nil {
		s.t.Fatal(err)
	}
}

func (s *server) only() Job {
	s.t.Helper()
	list, err := s.List(s.t.Context(), "")
	s.ok(err)
	if len(list) != 1 {
		s.t.Fatalf("%d jobs, want 1", len(list))
	}
	return list[0]
}

func (s *server) wait(state State) Job {
	s.t.Helper()
	for range 500 {
		if job := s.only(); job.State == state {
			return job
		}
		time.Sleep(5 * time.Millisecond)
	}
	s.t.Fatalf("the job is %+v, want %s", s.only(), state)
	return Job{}
}

// waits tells its progress and then waits for the end of the test or of acasad.
func waits(again bool) Kind {
	return Kind{Name: "wait", Again: again, Run: func(ctx context.Context, w *Work) error {
		w.Progress("waiting", 40, 100)
		<-ctx.Done()
		return ctx.Err()
	}}
}

func TestProgressAndEnd(t *testing.T) {
	steps, seen := make(chan int64), make(chan string, 1)
	s := start(t, newPath(t), Kind{Name: "count", Run: func(_ context.Context, w *Work) error {
		var in struct{ App string }
		if err := w.Input(&in); err != nil {
			return err
		}
		seen <- in.App
		for n := range steps {
			w.Progress("counting", n, 3)
		}
		return nil
	}})
	first, second := s.hub.Read("ana", true), s.hub.Read("ana", true) // two tabs
	_, err := s.Start(t.Context(), "count", "app/immich", "", struct{ App string }{"immich"})
	s.ok(err)
	if got := <-seen; got != "immich" {
		t.Errorf("the job got %q", got)
	}
	steps <- 1
	steps <- 2 // the 1 has arrived now
	if job := s.only(); job.State != Running || job.Done < 1 || job.Total != 3 || job.Step != "counting" {
		t.Errorf("got %+v", job)
	}
	close(steps)
	saved := s.wait(Done)
	if saved.Done != 2 || saved.FinishedAt.IsZero() {
		t.Errorf("got %+v", saved)
	}
	for _, tab := range []*live.Reader{first, second} {
		events, _, err := tab.Next(t.Context())
		s.ok(err)
		if len(events) != 1 || events[0].Data != saved {
			t.Errorf("a tab sees %+v, want %+v", events, saved)
		}
	}
}

func TestFailures(t *testing.T) {
	for name, c := range map[string]struct {
		run  func() error
		code string
	}{
		"known":   {func() error { return &Error{Code: "no_space"} }, "no_space"},
		"unknown": {func() error { return errors.New("secret path") }, "internal_error"},
		"panic":   {func() error { panic("secret path") }, "internal_error"},
	} {
		t.Run(name, func(t *testing.T) {
			s := start(t, newPath(t), Kind{Name: "fail", Run: func(context.Context, *Work) error { return c.run() }})
			_, err := s.Start(t.Context(), "fail", "x", "", nil)
			s.ok(err)
			if job := s.wait(Failed); job.ErrorCode != c.code {
				t.Errorf("got %+v", job)
			}
		})
	}
}

func TestOneJobForEachSubject(t *testing.T) {
	s := start(t, newPath(t), waits(false))
	_, err := s.Start(t.Context(), "wait", "app/immich", "", nil)
	s.ok(err)
	if _, err := s.Start(t.Context(), "wait", "app/immich", "", nil); !errors.Is(err, ErrBusy) {
		t.Errorf("got %v", err)
	}
	_, err = s.Start(t.Context(), "wait", "app/jellyfin", "", nil)
	s.ok(err)
	if _, err := s.Start(t.Context(), "unknown", "x", "", nil); err == nil {
		t.Error("started an unknown kind")
	}
}

func TestStoppingInTheMiddle(t *testing.T) {
	t.Run("and it can't go on", func(t *testing.T) {
		path := newPath(t)
		s := start(t, path, waits(false))
		_, err := s.Start(t.Context(), "wait", "x", "", nil)
		s.ok(err)
		for s.only().Done != 40 {
			time.Sleep(time.Millisecond)
		}
		s.end()
		job := start(t, path, waits(false)).only()
		if job.State != Interrupted || job.Done != 40 || job.FinishedAt.IsZero() {
			t.Errorf("got %+v", job)
		}
	})
	t.Run("and it goes on", func(t *testing.T) {
		path := newPath(t)
		s := start(t, path, waits(true))
		before, err := s.Start(t.Context(), "wait", "x", "", nil)
		s.ok(err)
		s.end()
		after := start(t, path, Kind{Name: "wait", Again: true, Run: func(context.Context, *Work) error { return nil }}).wait(Done)
		if after.ID != before.ID {
			t.Error("it is another job")
		}
	})
	t.Run("without a word, like in a power cut", func(t *testing.T) {
		path := newPath(t)
		s := start(t, path, waits(false))
		_, err := s.Start(t.Context(), "wait", "x", "", nil)
		s.ok(err)
		copied := filepath.Join(t.TempDir(), "copy.db") // the file as it is right now
		s.ok(s.db.Copy(t.Context(), copied))
		after := start(t, copied, waits(false))
		if job := after.only(); job.State != Interrupted {
			t.Errorf("got %+v", job)
		}
		_, err = after.Start(t.Context(), "wait", "x", "", nil) // nothing blocks the subject
		s.ok(err)
	})
	t.Run("and a new version doesn't know the kind", func(t *testing.T) {
		path := newPath(t)
		s := start(t, path, waits(true))
		_, err := s.Start(t.Context(), "wait", "x", "", nil)
		s.ok(err)
		s.end()
		if job := start(t, path).only(); job.State != Interrupted {
			t.Errorf("got %+v", job)
		}
	})
}

func TestOldJobsAreDeleted(t *testing.T) {
	path := newPath(t)
	quick := Kind{Name: "quick", Run: func(context.Context, *Work) error { return nil }}
	s := start(t, path, quick)
	s.now = func() time.Time { return time.Now().Add(-kept - time.Hour) }
	_, err := s.Start(t.Context(), "quick", "x", "", nil)
	s.ok(err)
	s.wait(Done)
	s.end()
	again := start(t, path, quick)
	if list, err := again.List(t.Context(), ""); err != nil || len(list) != 0 {
		t.Errorf("got %v, %v", list, err)
	}
}
