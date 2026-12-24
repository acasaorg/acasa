package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/activity"
)

// ActivityFeed is the unified read-only Activity & Health timeline.
type ActivityFeed struct {
	Entries           []ActivityEntry `json:"entries" doc:"Newest first"`
	AuditUnavailable  bool            `json:"audit_unavailable,omitzero" doc:"True for admins when acasa-hostd could not be reached for the audit log"`
	AuditDamagedLines int             `json:"audit_damaged_lines,omitzero" doc:"Number of unreadable lines in acasa-hostd's audit log"`
}

// ActivityEntry is one item on the timeline: an immutable audit record or a job.
type ActivityEntry struct {
	ID    string      `json:"id"`
	Kind  string      `json:"kind" doc:"audit or job. Ignore unknown values"`
	At    time.Time   `json:"at"`
	Audit *AuditEntry `json:"audit,omitempty"`
	Job   *Job        `json:"job,omitempty"`
}

// AuditEntry is one read-only entry from acasa-hostd's append-only audit log.
type AuditEntry struct {
	Number    int64             `json:"number"`
	Version   string            `json:"version"`
	StartedAs int64             `json:"started_as,omitzero" doc:"Entry number where this plan began, or omitted when no plan ran"`
	Action    string            `json:"action" doc:"What happened, such as claim-server or change-password. Newer versions may add actions; show unknown values as given"`
	Result    string            `json:"result" doc:"Outcome, such as started, done, failed, refused or locked. Show unknown values as given"`
	ProvenBy  string            `json:"proven_by,omitempty" doc:"Account ID whose proof was accepted, setup-code, or root. Show unknown values as given"`
	Details   map[string]string `json:"details,omitempty" doc:"Structured metadata about the entry"`
}

type activityInput struct {
	Limit int `query:"limit" minimum:"1" maximum:"200" default:"50" doc:"Maximum number of timeline entries to return"`
}

func toActivityFeed(f activity.Feed) ActivityFeed {
	entries := make([]ActivityEntry, len(f.Entries))
	for i, e := range f.Entries {
		item := ActivityEntry{
			ID:   e.ID,
			Kind: e.Kind,
			At:   e.At,
		}
		if e.Audit != nil {
			item.Audit = &AuditEntry{
				Number:    e.Audit.Number,
				Version:   e.Audit.Version,
				StartedAs: e.Audit.StartedAs,
				Action:    e.Audit.Action,
				Result:    e.Audit.Result,
				ProvenBy:  e.Audit.ProvenBy,
				Details:   e.Audit.Details,
			}
		}
		if e.Job != nil {
			j := toJob(*e.Job)
			item.Job = &j
		}
		entries[i] = item
	}
	return ActivityFeed{
		Entries:           entries,
		AuditUnavailable:  f.AuditUnavailable,
		AuditDamagedLines: f.AuditDamagedLines,
	}
}

func addActivity(r *routes) {
	add(r, signedIn, huma.Operation{
		OperationID: "list-activity",
		Method:      http.MethodGet,
		Path:        "/api/v1/activity",
		Summary:     "Read the Activity & Health timeline",
		Description: "Combines acasa-hostd's append-only audit log (admins only) with jobs, newest first. Read-only.",
	}, func(ctx context.Context, in *activityInput) (*struct{ Body ActivityFeed }, error) {
		me := callerOf(ctx).session.Account
		feed, err := r.Activity.List(ctx, me.ID, me.Role == accounts.Admin, in.Limit)
		if err != nil {
			return nil, err
		}
		return &struct{ Body ActivityFeed }{Body: toActivityFeed(feed)}, nil
	})
}
