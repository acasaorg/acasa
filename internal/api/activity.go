package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/activity"
)

// Activity is a page of the timeline.
type Activity struct {
	Entries      []ActivityEntry `json:"entries" doc:"Newest first"`
	Older        string          `json:"older,omitempty" doc:"Send it as before to get the next page. Missing at the end"`
	HostDown     bool            `json:"host_unavailable,omitzero" doc:"The changes are missing, because a part of the server doesn't answer. An event with the type activity says when it is worth asking again"`
	DamagedLines int             `json:"damaged_lines,omitzero" doc:"So many lines of the server's own log can't be read"`
}

// ActivityEntry is one thing that happened.
type ActivityEntry struct {
	ID     string    `json:"id" doc:"Stays the same while something goes on. When an older page brings an ID again, that is an older state: ignore it"`
	At     time.Time `json:"at"`
	By     string    `json:"by,omitempty" doc:"Who confirmed it or started it: the ID of an account, setup-code, or root for a command on the server. An account may be gone. New values appear over time. Missing when nobody did, or for a job of acasa itself"`
	Change *Change   `json:"change,omitempty" doc:"Something that only the admins or root may do. An entry has this, or job, or something that a newer server knows"`
	Job    *Job      `json:"job,omitempty"`
}

// Change is what acasa-hostd wrote into its log.
type Change struct {
	Action  string            `json:"action" doc:"Such as claim-server, add-admin, change-password, remove-admin, reset-admins, start, update-acasa or restore-acasa. New ones appear over time, also after going back to an older version: for an unknown one, an app shows a general text and the value itself"`
	Result  string            `json:"result" doc:"started, as long as the end isn't known, or done, failed, refused, locked or damaged. Treat an unknown one like an unknown action"`
	Version string            `json:"version" doc:"The version of acasa that wrote this"`
	Details map[string]string `json:"details,omitempty" doc:"Such as account, for the account that it is about"`
}

func toActivityEntry(e activity.Entry) ActivityEntry {
	out := ActivityEntry{ID: e.ID, At: e.At, By: e.By}
	if e.Change != nil {
		change := Change(*e.Change)
		out.Change = &change
	}
	if e.Job != nil {
		job := toJob(*e.Job)
		out.Job = &job
	}
	return out
}

type activityInput struct {
	Before string `query:"before" maxLength:"100" doc:"The value older of the page before"`
	Limit  int    `query:"limit" minimum:"1" maximum:"100" default:"50"`
}

func addActivity(r *routes) {
	add(r, admins, huma.Operation{
		OperationID: "list-activity", Method: http.MethodGet, Path: "/api/v1/activity",
		Summary: "Read what happened on the server: changes by admins and all jobs",
	}, func(ctx context.Context, in *activityInput) (*struct{ Body Activity }, error) {
		page, err := r.Activity.List(ctx, in.Before, in.Limit)
		switch {
		case errors.Is(err, activity.ErrBadPosition):
			return nil, &Problem{status: http.StatusUnprocessableEntity, Code: "bad_request", Details: []string{"query.before: no position"}}
		case errors.Is(err, activity.ErrHostDown):
			return nil, accounts.ErrHostDown
		case err != nil:
			return nil, err
		}
		out := Activity{Entries: make([]ActivityEntry, len(page.Entries)), Older: page.Older, HostDown: page.HostDown, DamagedLines: page.DamagedLines}
		for i, e := range page.Entries {
			out.Entries[i] = toActivityEntry(e)
		}
		return &struct{ Body Activity }{out}, nil
	})
}
