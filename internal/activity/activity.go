// Package activity combines acasa-hostd's append-only audit log with jobs into
// one read-only timeline. docs/architecture/activity.md explains the rules.
package activity

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/jobs"
)

// Entry kinds. Plain strings so new event sources can join without breaking
// installed apps.
const (
	KindAudit = "audit"
	KindJob   = "job"
)

const (
	defaultLimit  = 50
	maxLimit      = 200
	auditPageSize = 500
	maxAuditPages = 50
	auditTimeout  = 2 * time.Second
)

var errAuditTruncated = errors.New("audit log exceeded read page limit")

// Feed is one page of the unified Activity & Health timeline, newest first.
type Feed struct {
	Entries           []Entry
	AuditUnavailable  bool
	AuditDamagedLines int
}

// Entry is one item in the timeline: either a read-only audit entry from
// acasa-hostd or a job from acasad.
type Entry struct {
	ID    string
	Kind  string
	At    time.Time
	Audit *AuditEntry
	Job   *jobs.Job
}

// AuditEntry is one immutable line from acasa-hostd's append-only audit log.
type AuditEntry struct {
	Number    int64
	Version   string
	StartedAs int64
	Action    string
	Result    string
	ProvenBy  string
	Details   map[string]string
}

// Service builds the read-only timeline from jobs and acasa-hostd's audit log.
type Service struct {
	jobs *jobs.Service
	host hostdv1.HostServiceClient
}

// New creates a timeline service. Either dependency may be nil when unavailable.
func New(work *jobs.Service, host hostdv1.HostServiceClient) *Service {
	return &Service{jobs: work, host: host}
}

// List returns the newest timeline entries for the caller.
// Admins see both the read-only hostd audit log and all jobs.
// Members see only their own jobs, never audit entries or other accounts' jobs.
func (s *Service) List(ctx context.Context, accountID string, isAdmin bool, limit int) (Feed, error) {
	if err := ctx.Err(); err != nil {
		return Feed{}, err
	}
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}

	var entries []Entry
	// Fail closed: a non-admin with an empty accountID must never query all accounts' jobs.
	if s.jobs != nil && (isAdmin || accountID != "") {
		of := accountID
		if isAdmin {
			of = ""
		}
		list, err := s.jobs.List(ctx, of)
		if err != nil {
			return Feed{}, err
		}
		for i := range list {
			job := list[i]
			entries = append(entries, Entry{
				ID:   "job:" + job.ID,
				Kind: KindJob,
				At:   job.CreatedAt.UTC(),
				Job:  &job,
			})
		}
	}

	var (
		auditUnavailable  bool
		auditDamagedLines int
	)
	if isAdmin {
		if s.host == nil {
			auditUnavailable = true
		} else {
			auditEntries, damaged, err := s.listRecentAudit(ctx, limit)
			if err != nil {
				if ctx.Err() != nil {
					return Feed{}, ctx.Err()
				}
				auditUnavailable = true
			} else {
				auditDamagedLines = damaged
				entries = append(entries, auditEntries...)
			}
		}
	}

	slices.SortFunc(entries, compareEntries)
	if len(entries) > limit {
		entries = entries[:limit]
	}
	if entries == nil {
		entries = []Entry{}
	}

	return Feed{
		Entries:           entries,
		AuditUnavailable:  auditUnavailable,
		AuditDamagedLines: auditDamagedLines,
	}, nil
}

func (s *Service) listRecentAudit(ctx context.Context, limit int) ([]Entry, int, error) {
	// One shared deadline across the whole read so a slow hostd cannot stall
	// a single request across multiple pages.
	callCtx, cancel := context.WithTimeout(ctx, auditTimeout)
	defer cancel()

	var (
		after     int64
		damaged   int
		recent    []*hostdv1.AuditEntry
		completed bool
	)
	for range maxAuditPages {
		resp, err := s.host.ListAuditEntries(callCtx, &hostdv1.ListAuditEntriesRequest{
			After: after,
			Limit: auditPageSize,
		})
		if err != nil {
			return nil, 0, err
		}
		damaged = int(resp.GetDamagedLines())
		page := resp.GetEntries()
		if len(page) == 0 {
			completed = true
			break
		}
		recent = append(recent, page...)
		if len(recent) > limit {
			recent = recent[len(recent)-limit:]
		}
		nextAfter := page[len(page)-1].GetNumber()
		if nextAfter <= after {
			completed = true
			break
		}
		after = nextAfter
		if len(page) < auditPageSize {
			completed = true
			break
		}
	}
	if !completed {
		return nil, damaged, errAuditTruncated
	}

	out := make([]Entry, len(recent))
	for i, e := range recent {
		var details map[string]string
		if len(e.GetDetails()) > 0 {
			details = maps.Clone(e.GetDetails())
		}
		var at time.Time
		if ts := e.GetTime(); ts != nil {
			at = ts.AsTime().UTC()
		}
		out[i] = Entry{
			ID:   "audit:" + strconv.FormatInt(e.GetNumber(), 10),
			Kind: KindAudit,
			At:   at,
			Audit: &AuditEntry{
				Number:    e.GetNumber(),
				Version:   e.GetVersion(),
				StartedAs: e.GetStartedAs(),
				Action:    e.GetAction(),
				Result:    e.GetResult(),
				ProvenBy:  e.GetProvenBy(),
				Details:   details,
			},
		}
	}
	return out, damaged, nil
}

// compareEntries orders entries newest first with a strict weak ordering:
// timestamp descending, then kind ascending, then audit sequence number
// descending (for audit entries), then ID descending.
func compareEntries(a, b Entry) int {
	if !a.At.Equal(b.At) {
		if a.At.After(b.At) {
			return -1
		}
		return 1
	}
	if c := strings.Compare(a.Kind, b.Kind); c != 0 {
		return c
	}
	if a.Kind == KindAudit && a.Audit != nil && b.Audit != nil && a.Audit.Number != b.Audit.Number {
		if a.Audit.Number > b.Audit.Number {
			return -1
		}
		return 1
	}
	return strings.Compare(b.ID, a.ID)
}
