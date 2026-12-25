package activity

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/jobs"
	"github.com/acasaorg/acasa/internal/live"
)

var noon = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

// fakeHost is an acasa-hostd whose log the test writes.
type fakeHost struct {
	hostdv1.HostServiceClient
	log     []*hostdv1.AuditEntry
	down    bool
	streams chan *fakeStream // one for each connection. Closed means refused
}

func (h *fakeHost) add(minute int, action, result string, startedAs int64) {
	number := int64(len(h.log) + 1)
	if result == "started" {
		startedAs = number
	}
	h.log = append(h.log, &hostdv1.AuditEntry{
		Number: number, Time: timestamppb.New(noon.Add(time.Duration(minute) * time.Minute)),
		Action: action, Result: result, StartedAs: startedAs, Version: "9.0.0", ProvenBy: "ion",
	})
}

func (h *fakeHost) ListAuditEntries(_ context.Context, req *hostdv1.ListAuditEntriesRequest, _ ...grpc.CallOption) (*hostdv1.ListAuditEntriesResponse, error) {
	if h.down {
		return nil, errors.New("nobody answers")
	}
	var list []*hostdv1.AuditEntry
	for _, e := range h.log {
		if e.GetNumber() < req.GetBefore() {
			list = append(list, e)
		}
	}
	return &hostdv1.ListAuditEntriesResponse{Entries: slices.Clone(list[max(0, len(list)-int(req.GetLimit())):]), DamagedLines: 3}, nil
}

type fakeStream struct {
	grpc.ServerStreamingClient[hostdv1.WatchAuditEntriesResponse]
	messages chan *hostdv1.WatchAuditEntriesResponse
}

func (s *fakeStream) Recv() (*hostdv1.WatchAuditEntriesResponse, error) {
	if m, ok := <-s.messages; ok {
		return m, nil
	}
	return nil, errors.New("the connection broke")
}

func (h *fakeHost) WatchAuditEntries(ctx context.Context, _ *hostdv1.WatchAuditEntriesRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[hostdv1.WatchAuditEntriesResponse], error) {
	select {
	case s := <-h.streams:
		return s, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func newTimeline(t *testing.T, minutes ...int) (*Service, *fakeHost, *live.Hub) {
	t.Helper()
	d, err := database.Open(t.Context(), filepath.Join(t.TempDir(), "acasa.db"), db.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	err = d.Write(t.Context(), func(tx *sql.Tx) error {
		for i, minute := range minutes {
			at := noon.Add(time.Duration(minute) * time.Minute).UnixMilli()
			if _, err := tx.ExecContext(t.Context(), `INSERT INTO jobs (id, kind, subject, input, state, created_at, finished_at) VALUES (?, 'test', ?, '', 'done', ?, ?)`,
				fmt.Sprintf("J%03d", i), fmt.Sprint("app/", i), at, at); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	hub, host := &live.Hub{}, &fakeHost{streams: make(chan *fakeStream)}
	work := jobs.New(d, hub)
	t.Cleanup(work.Close)
	return New(work, host, hub), host, hub
}

// all reads every page as an app does: an ID that it knows is an older state.
func all(t *testing.T, s *Service, limit int) (ids []string, pages int) {
	t.Helper()
	for from := ""; ; pages++ {
		page, err := s.List(t.Context(), from, limit)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Entries) > limit || pages > 1000 {
			t.Fatalf("%d entries on page %d", len(page.Entries), pages)
		}
		for _, e := range page.Entries {
			if !slices.Contains(ids, e.ID) {
				ids = append(ids, e.ID)
			}
		}
		if from = page.Older; from == "" {
			return ids, pages + 1
		}
	}
}

func TestBothSourcesInOrder(t *testing.T) {
	s, host, _ := newTimeline(t, 1, 4, 4, 9)
	host.add(0, "claim-server", "started", 0)
	host.add(2, "claim-server", "done", 1)
	host.add(5, "from-the-future", "new-result", 0)
	host.add(6, "add-admin", "started", 0) // a power cut: the end is missing
	want := "job-J003 change-4 change-3 job-J001 job-J002 change-1 job-J000"
	for limit := 1; limit < 9; limit++ {
		if got, _ := all(t, s, limit); strings.Join(got, " ") != want {
			t.Errorf("%d at a time: got %s, want %s", limit, strings.Join(got, " "), want)
		}
	}
	page, err := s.List(t.Context(), "", 50)
	if err != nil || page.DamagedLines != 3 || page.HostDown {
		t.Errorf("got %+v, %v", page, err)
	}
	if e := page.Entries[2]; e.Change.Action != "from-the-future" || e.Change.Result != "new-result" || e.Change.Version != "9.0.0" {
		t.Errorf("an entry of a newer version changed: %+v", e.Change)
	}
	if e := page.Entries[5]; e.Change.Result != "done" || !e.At.Equal(noon.Add(2*time.Minute)) {
		t.Errorf("a change that has ended shows as %+v", e)
	}
}

// The clock of the server can jump. Then the order looks odd, but nothing is missing.
func TestAClockThatJumps(t *testing.T) {
	s, host, _ := newTimeline(t, 10, 500, 20, 30)
	for _, minute := range []int{15, 900, 16, 17, -4000, 18} {
		host.add(minute, "test", "done", 0)
	}
	for limit := 1; limit < 12; limit++ {
		if got, _ := all(t, s, limit); len(got) != 10 {
			t.Errorf("%d at a time: got %v", limit, got)
		}
	}
}

func TestAVeryLongTimeline(t *testing.T) {
	var minutes []int
	for i := range 300 {
		minutes = append(minutes, 7*i)
	}
	s, host, _ := newTimeline(t, minutes...)
	for i := range 1000 {
		host.add(2*i, "test", "started", 0)
		host.add(2*i+1, "test", "done", int64(2*i+1))
	}
	if got, pages := all(t, s, 100); len(got) != 1300 || pages > 20 {
		t.Errorf("got %d entries on %d pages", len(got), pages)
	}
}

func TestWithoutHostd(t *testing.T) {
	s, host, _ := newTimeline(t, 1, 2, 3)
	for i := range 10 {
		host.add(i, "test", "done", 0)
	}
	first, err := s.List(t.Context(), "", 3)
	if err != nil {
		t.Fatal(err)
	}
	host.down = true
	if _, err := s.List(t.Context(), first.Older, 3); !errors.Is(err, ErrHostDown) {
		t.Errorf("a gap in the middle isn't noticed: %v", err)
	}
	page, err := s.List(t.Context(), "", 2)
	if err != nil || !page.HostDown || len(page.Entries) != 2 {
		t.Fatalf("got %+v, %v", page, err)
	}
	if page, err = s.List(t.Context(), page.Older, 2); err != nil || len(page.Entries) != 1 || page.Older != "" {
		t.Errorf("the other jobs can't be read: %+v, %v", page, err)
	}
}

func TestPositionsFromStrangers(t *testing.T) {
	s, _, _ := newTimeline(t, 1)
	for _, from := range []string{"x", "1", "1.2", "-1.2.x", "1.2.3.4", "99999999999999999999.1.x", "1..x"} {
		if _, err := s.List(t.Context(), from, 5); !errors.Is(err, ErrBadPosition) {
			t.Errorf("%q: got %v", from, err)
		}
	}
}

func TestFollowing(t *testing.T) {
	s, host, hub := newTimeline(t)
	admin, member := hub.Read("ana", true), hub.Read("ion", false)
	defer admin.Close()
	defer member.Close()
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	ended := make(chan struct{})
	go func() { s.Follow(ctx); close(ended) }()
	next := func() any {
		t.Helper()
		events, _, err := admin.Next(ctx)
		if err != nil || len(events) != 1 {
			t.Fatalf("got %v, %v", events, err)
		}
		return events[0].Data
	}
	host.add(1, "add-admin", "started", 0)
	for range 2 { // the second is a new connection
		stream := &fakeStream{messages: make(chan *hostdv1.WatchAuditEntriesResponse)}
		host.streams <- stream
		stream.messages <- &hostdv1.WatchAuditEntriesResponse{}
		if got, ok := next().(AskAgain); !ok {
			t.Errorf("got %v", got)
		}
		stream.messages <- &hostdv1.WatchAuditEntriesResponse{Entries: host.log}
		if got, ok := next().(Entry); !ok || got.ID != "change-1" || got.Change.Result != "started" {
			t.Errorf("got %v", got)
		}
		close(stream.messages)
	}
	waiting, enough := context.WithTimeout(ctx, 50*time.Millisecond)
	defer enough()
	if events, _, err := member.Next(waiting); err == nil {
		t.Errorf("a member hears %v", events)
	}
	stop()
	<-ended
}
