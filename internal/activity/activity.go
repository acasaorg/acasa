// Package activity answers "what happened on my server?": one timeline out of the
// audit log of acasa-hostd and the jobs of acasad. It keeps nothing itself.
package activity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/jobs"
	"github.com/acasaorg/acasa/internal/live"
)

// hostTimeout is how long a page waits for acasa-hostd.
const hostTimeout = 5 * time.Second

// Errors that a caller can do something about.
var (
	ErrBadPosition = errors.New("activity: this is no position in the timeline")
	ErrHostDown    = errors.New("activity: acasa-hostd doesn't answer")
)

// Entry is one thing that happened: a change that acasa-hostd recorded, or a job.
type Entry struct {
	// ID stays the same while the thing goes on. The start and the end of a change
	// are two entries in the audit log with one ID here, and the newest counts.
	ID     string
	At     time.Time
	By     string // an account, "setup-code", "root", or empty when nobody confirmed it
	Change *Change
	Job    *jobs.Job
}

// Change is an entry of the audit log, as it was written. A newer acasa may have
// written actions and results that this one doesn't know.
type Change struct {
	Action, Result, Version string
	Details                 map[string]string
}

// AskAgain is a live event: entries may be missing on open pages.
type AskAgain struct{}

// Page is a part of the timeline, newest entry first.
type Page struct {
	Entries []Entry
	Older   string // the position for the next page. Empty at the end
	// HostDown means that the changes are missing, because acasa-hostd doesn't
	// answer. Only the first page can say so.
	HostDown     bool
	DamagedLines int // in the whole audit log
}

// Service reads the timeline.
type Service struct {
	jobs *jobs.Service
	host hostdv1.HostServiceClient
	hub  *live.Hub
}

// New doesn't connect yet.
func New(work *jobs.Service, host hostdv1.HostServiceClient, hub *live.Hub) *Service {
	return &Service{jobs: work, host: host, hub: hub}
}

// position is the last entry of both sources that somebody has seen.
type position struct {
	change int64 // its number
	job    jobs.Job
}

func (p position) String() string {
	return fmt.Sprintf("%d.%d.%s", p.change, p.job.CreatedAt.UnixMilli(), p.job.ID)
}

func parsePosition(text string) (p position, err error) {
	if text == "" {
		return position{change: math.MaxInt64, job: jobs.Job{CreatedAt: time.UnixMilli(math.MaxInt64)}}, nil
	}
	parts := strings.Split(text, ".")
	if len(parts) != 3 {
		return p, ErrBadPosition
	}
	change, err1 := strconv.ParseInt(parts[0], 10, 64)
	at, err2 := strconv.ParseInt(parts[1], 10, 64)
	if err1 != nil || err2 != nil || change < 0 {
		return p, ErrBadPosition
	}
	return position{change: change, job: jobs.Job{CreatedAt: time.UnixMilli(at), ID: parts[2]}}, nil
}

// List returns one page. Start with an empty position, and go on with Older.
func (s *Service) List(ctx context.Context, from string, limit int) (Page, error) {
	at, err := parsePosition(from)
	if err != nil {
		return Page{}, err
	}
	work, err := s.jobs.Before(ctx, at.job, limit+1)
	if err != nil {
		return Page{}, err
	}
	var page Page
	most := 2*limit + 1 // a start and an end for each, and one more
	changes, damaged, err := s.changes(ctx, at.change, most)
	switch {
	case ctx.Err() != nil:
		return Page{}, ctx.Err()
	case err != nil && from != "":
		return Page{}, ErrHostDown // or nobody would notice what is missing in the middle
	case err != nil:
		slog.Warn("the timeline has no changes, because acasa-hostd doesn't answer", "error", err)
		page.HostDown, at.change = true, 0
	}
	page.DamagedLines = damaged

	// Each source keeps its own order, also when the clock of the server jumped.
	seen := map[string]bool{}
	hasMore := len(changes) == most
	for len(page.Entries) < limit {
		var next Entry
		switch {
		case len(changes) == 0 && hasMore, len(changes) == 0 && len(work) == 0:
			// Nobody knows whether the next change is newer than the next job.
			return page.end(at, hasMore), nil
		case len(changes) > 0 && (len(work) == 0 || !changes[0].GetTime().AsTime().Before(work[0].CreatedAt)):
			next, at.change = fromHost(changes[0]), changes[0].GetNumber()
			changes = changes[1:]
		default:
			next = Entry{ID: "job-" + work[0].ID, At: work[0].CreatedAt, By: work[0].Account, Job: &work[0]}
			at.job, work = work[0], work[1:]
		}
		if !seen[next.ID] {
			seen[next.ID] = true
			page.Entries = append(page.Entries, next)
		}
	}
	return page.end(at, hasMore || len(changes) > 0 || len(work) > 0), nil
}

func (p Page) end(at position, hasMore bool) Page {
	if hasMore {
		p.Older = at.String()
	}
	return p
}

// changes returns the newest entries of the audit log below a number, newest
// first.
func (s *Service) changes(ctx context.Context, before int64, limit int) (list []*hostdv1.AuditEntry, damaged int, err error) {
	if before <= 1 {
		return nil, 0, nil // 0 would mean something else to acasa-hostd
	}
	ctx, stop := context.WithTimeout(ctx, hostTimeout)
	defer stop()
	res, err := s.host.ListAuditEntries(ctx, &hostdv1.ListAuditEntriesRequest{Before: before, Limit: int32(limit)}) //nolint:gosec // at most 201
	if err != nil {
		return nil, 0, err
	}
	list = res.GetEntries()
	slices.Reverse(list)
	return list, int(res.GetDamagedLines()), nil
}

func fromHost(e *hostdv1.AuditEntry) Entry {
	number := e.GetNumber()
	if e.GetStartedAs() > 0 {
		number = e.GetStartedAs()
	}
	return Entry{
		ID: "change-" + strconv.FormatInt(number, 10), At: e.GetTime().AsTime(), By: e.GetProvenBy(),
		Change: &Change{Version: e.GetVersion(), Action: e.GetAction(), Result: e.GetResult(), Details: e.GetDetails()},
	}
}

// Follow tells open pages about new changes until ctx ends. The jobs do that
// themselves.
func (s *Service) Follow(ctx context.Context) {
	const shortest, longest = time.Second, 30 * time.Second
	pause := shortest
	for ctx.Err() == nil {
		stream, err := s.host.WatchAuditEntries(ctx, &hostdv1.WatchAuditEntriesRequest{})
		for err == nil {
			var res *hostdv1.WatchAuditEntriesResponse
			if res, err = stream.Recv(); err != nil {
				break
			}
			pause = shortest
			if len(res.GetEntries()) == 0 { // connected, perhaps after a while without
				s.hub.Publish(live.Event{Key: "activity", Data: AskAgain{}})
			}
			for _, e := range res.GetEntries() {
				entry := fromHost(e)
				s.hub.Publish(live.Event{Key: entry.ID, Data: entry})
			}
		}
		if ctx.Err() != nil {
			return
		}
		slog.Warn("new changes can't be followed, trying again", "error", err, "in", pause)
		select {
		case <-time.After(pause):
		case <-ctx.Done():
		}
		pause = min(2*pause, longest)
	}
}
