package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"testing/synctest"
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
	s.Resume(t.Context())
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

// disk makes saving the end of a job impossible, or possible again.
func (s *server) disk(full bool) {
	s.t.Helper()
	change := "DROP TRIGGER full"
	if full {
		change = "CREATE TRIGGER full BEFORE UPDATE ON jobs BEGIN SELECT RAISE(ABORT, 'disk is full'); END"
	}
	s.ok(s.db.Write(s.t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(s.t.Context(), change)
		return err
	}))
}

func TestAFullDisk(t *testing.T) {
	quick := Kind{Name: "quick", Run: func(context.Context, *Work) error { return nil }}
	t.Run("at the end of a job", func(t *testing.T) {
		path := newPath(t)
		s := start(t, path, quick)
		s.disk(true)
		first, err := s.Start(t.Context(), "quick", "x", "", nil)
		s.ok(err)
		s.wait(Done) // and not "running", which would be on the screen forever
		s.disk(false)
		_, err = s.Start(t.Context(), "quick", "x", "", nil) // the old end doesn't block it
		s.ok(err)
		s.end()
		list, err := start(t, path, quick).List(t.Context(), "")
		s.ok(err)
		for _, job := range list {
			if job.State != Done {
				t.Errorf("got %+v (the first one was %s)", job, first.ID)
			}
		}
	})
	t.Run("until acasad stops", func(t *testing.T) {
		path := newPath(t)
		s := start(t, path, quick)
		s.disk(true)
		_, err := s.Start(t.Context(), "quick", "x", "", nil)
		s.ok(err)
		s.wait(Done)
		s.disk(false)
		s.end()
		if job := start(t, path).only(); job.State != Done {
			t.Errorf("got %+v", job)
		}
	})
	for _, again := range []bool{false, true} {
		t.Run(fmt.Sprintf("while acasad starts, again=%v", again), func(t *testing.T) {
			path := newPath(t)
			s := start(t, path, waits(again))
			_, err := s.Start(t.Context(), "wait", "x", "", nil)
			s.ok(err)
			s.disk(true)
			s.end()
			next := start(t, path, waits(again)) // it starts
			if job := next.only(); job.State != Interrupted {
				t.Errorf("got %+v", job)
			}
		})
	}
}

func TestAJobThatEndsAcasadEachTime(t *testing.T) {
	s := start(t, newPath(t), waits(true))
	_, err := s.Start(t.Context(), "wait", "x", "", nil)
	s.ok(err)
	// A copy of the running file is what a crash leaves behind.
	crash := func(s *server) *server {
		path := filepath.Join(t.TempDir(), "copy.db")
		s.ok(s.db.Copy(t.Context(), path))
		return start(t, path, waits(true))
	}
	for range maxRestarts + 1 { // clean stops don't count
		s.end()
		s = start(t, s.path, waits(true))
	}
	s.end()
	s = start(t, s.path, waits(true))
	for range maxRestarts - 1 {
		s = crash(s)
		if job := s.only(); job.State != Running {
			t.Fatalf("got %+v", job)
		}
	}
	if job := crash(s).only(); job.State != Interrupted {
		t.Errorf("got %+v", job)
	}
}

func TestAStopDuringTheStart(t *testing.T) {
	path := newPath(t)
	s := start(t, path, waits(true))
	_, err := s.Start(t.Context(), "wait", "x", "", nil)
	s.ok(err)
	s.end()
	d, err := database.Open(t.Context(), path, db.Migrations())
	s.ok(err)
	next := New(d, s.hub, waits(true))
	ctx, stop := context.WithCancel(t.Context())
	stop()
	next.Resume(ctx)
	next.Close()
	s.ok(d.Close())
	if job := start(t, path, waits(true)).only(); job.State != Running {
		t.Errorf("got %+v", job)
	}
}

func TestSavingWithoutAnotherJob(t *testing.T) {
	s := start(t, newPath(t), Kind{Name: "quick", Run: func(context.Context, *Work) error { return nil }})
	s.disk(true)
	_, err := s.Start(t.Context(), "quick", "x", "", nil)
	s.ok(err)
	s.wait(Done)
	s.disk(false)
	go s.keepSaving(time.Millisecond)
	for range 500 {
		if rows, err := s.read.ListRunningJobs(t.Context()); err == nil && len(rows) == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Error("the end is still not saved")
}

func TestSavingEveryFewMinutes(t *testing.T) {
	path := newPath(t)
	synctest.Test(t, func(t *testing.T) {
		s := start(t, path, Kind{Name: "quick", Run: func(context.Context, *Work) error { return nil }})
		s.disk(true)
		_, err := s.Start(t.Context(), "quick", "x", "", nil)
		s.ok(err)
		s.wait(Done)
		s.disk(false)
		time.Sleep(saveEvery + time.Second)
		synctest.Wait()
		if rows, err := s.read.ListRunningJobs(t.Context()); err != nil || len(rows) != 0 {
			t.Errorf("%d ends are not saved, %v", len(rows), err)
		}
	})
}

func TestStopping(t *testing.T) {
	begun, finish := make(chan struct{}), make(chan struct{})
	s := start(t, newPath(t), Kind{Name: "slow", Run: func(context.Context, *Work) error {
		close(begun)
		<-finish
		return nil
	}})
	_, err := s.Start(t.Context(), "slow", "x", "", nil)
	s.ok(err)
	<-begun
	closed := make(chan struct{})
	go func() { s.Close(); close(closed) }()
	<-s.ctx.Done()
	if _, err := s.Start(t.Context(), "slow", "y", "", nil); !errors.Is(err, live.ErrClosed) {
		t.Errorf("got %v", err)
	}
	close(finish)
	<-closed
	if job := s.only(); job.State != Done { // it was quick enough, and the other one wasn't saved
		t.Errorf("got %+v", job)
	}
}

func TestProgressAfterTheEnd(t *testing.T) {
	var left *Work
	s := start(t, newPath(t), Kind{Name: "leaves", Run: func(_ context.Context, w *Work) error { left = w; return nil }})
	_, err := s.Start(t.Context(), "leaves", "x", "", nil)
	s.ok(err)
	s.wait(Done)
	tab := s.hub.Read("ana", true)
	left.Progress("late", 1, 2)
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer stop()
	if events, _, err := tab.Next(ctx); err == nil {
		t.Errorf("a tab sees %+v", events)
	}
}
