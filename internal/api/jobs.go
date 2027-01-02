package api

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"reflect"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/activity"
	"github.com/acasaorg/acasa/internal/appstore"
	"github.com/acasaorg/acasa/internal/jobs"
	"github.com/acasaorg/acasa/internal/metrics"
	"github.com/acasaorg/acasa/internal/notifications"
	"github.com/acasaorg/acasa/internal/remoteaccess"
	"github.com/acasaorg/acasa/internal/selfupdate"
)

// Job is long work, such as an update or a backup.
type Job struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind" doc:"What it does. New ones appear over time: for an unknown one, an app shows a general name"`
	Subject    string     `json:"subject" doc:"What it works on"`
	State      string     `json:"state" doc:"running, done, failed, or interrupted when the server stopped in the middle. Treat an unknown value like running. A finished job never runs again: when a list says running after an event told the end, the event is right"`
	ErrorCode  string     `json:"error_code,omitempty" doc:"Why it failed"`
	Step       string     `json:"step,omitempty" doc:"What it does right now, or did last"`
	Done       int64      `json:"done" doc:"How much of the total is done"`
	Total      int64      `json:"total" doc:"0 when nobody knows"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// Event is one message of the live stream.
type Event struct {
	Type     string         `json:"type" doc:"ready: the connection is new or missed something, so ask for everything on screen again. job: this job has a new state. metrics: how busy the server is, for admins. alert: this alert has a new state. activity: a new entry of the timeline, for admins. Without an entry in it, ask for the timeline again. updates: what is known about new versions of acasa, for admins. apps: an app was installed, started, stopped or removed, so ask for the apps and the store again. updating: acasa is replaced, and can't be reached for some seconds. Ask for /api/v1/health until it answers, and load the page again. Ignore an unknown value"`
	Account  string         `json:"account_id,omitempty" doc:"ready: whose news this connection brings. A browser may have changed the person in the meantime, so compare it"`
	Job      *Job           `json:"job,omitempty"`
	Metrics  *Metrics       `json:"metrics,omitempty"`
	Alert    *Alert         `json:"alert,omitempty"`
	Activity *ActivityEntry `json:"activity,omitempty"`
	Updates  *Updates       `json:"updates,omitempty"`
	// A text of its own, and not an object, so that every client can read it.
	UpdatingTo *string `json:"updating_to,omitempty" doc:"updating: the new version. Empty when it doesn't happen after all"`
}

func toJob(j jobs.Job) Job {
	out := Job{
		ID: j.ID, Kind: j.Kind, Subject: j.Subject, State: string(j.State), ErrorCode: j.ErrorCode, Step: j.Step,
		Done: j.Done, Total: j.Total, CreatedAt: j.CreatedAt,
	}
	if !j.FinishedAt.IsZero() {
		out.FinishedAt = &j.FinishedAt
	}
	return out
}

func addJobs(r *routes) {
	add(r, signedIn, huma.Operation{
		OperationID: "list-jobs", Method: http.MethodGet, Path: "/api/v1/jobs",
		Summary: "List the newest jobs: all of them for an admin, their own for a member",
	}, func(ctx context.Context, _ *none) (*struct{ Body []Job }, error) {
		me := callerOf(ctx).session.Account
		of := me.ID
		if me.Role == accounts.Admin {
			of = "" // all
		}
		list, err := r.Jobs.List(ctx, of)
		out := make([]Job, len(list))
		for i, j := range list {
			out[i] = toJob(j)
		}
		return &struct{ Body []Job }{out}, err
	})

	add(r, signedIn, huma.Operation{
		OperationID: "watch-events", Method: http.MethodGet, Path: "/api/v1/events",
		Summary:     "Hear about every change",
		Description: "Server-sent events, each with one Event as JSON in its data. The connection stays open. After it breaks, connect again.",
		Responses: map[string]*huma.Response{"200": {
			Description: "OK",
			Content:     map[string]*huma.MediaType{"text/event-stream": {Schema: r.huma.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[Event](), true, "Event")}},
		}},
	}, func(ctx context.Context, _ *none) (*huma.StreamResponse, error) {
		return &huma.StreamResponse{Body: func(hc huma.Context) { r.stream(ctx, hc) }}, nil
	})
}

const (
	// checkEvery is how long somebody still hears something after they were
	// signed out. It also keeps the connection open through routers.
	checkEvery = 15 * time.Second
	// restBetween collects quick changes. Nobody can see more than 5 a second.
	restBetween  = 200 * time.Millisecond
	writeTimeout = 10 * time.Second
)

// stream writes the events itself, because the helper of Huma writes times in
// another form than the rest of the API.
func (r *routes) stream(ctx context.Context, hc huma.Context) {
	c := callerOf(ctx)
	_, w := unwrap(hc)
	admin := c.session.Account.Role == accounts.Admin
	reader := r.Live.Read(c.session.Account.ID, admin)
	defer reader.Close()

	hc.SetHeader("Content-Type", "text/event-stream")
	out := http.NewResponseController(w)
	send := func(text string) bool {
		_ = out.SetWriteDeadline(time.Now().Add(r.writeTimeout)) // somebody who doesn't read
		_, err := w.Write([]byte(text))
		return err == nil && out.Flush() == nil
	}
	event := func(e Event) bool {
		raw, err := json.Marshal(e, wireOptions)
		return err == nil && send("data: "+string(raw)+"\n\n")
	}

	// The reader exists already, so nothing gets lost between this and the
	// answers that the app asks for now.
	ready := Event{Type: "ready", Account: c.session.Account.ID}
	// Browsers wait up to 5 seconds before they connect again. That is longer than
	// the pages wait before they say that the server is gone.
	if !send("retry: 1000\n\n") || !event(ready) {
		return
	}
	check := time.Now().Add(r.checkEvery)
	for {
		// Also when events never stop, or a busy server would never check.
		if !time.Now().Before(check) {
			now, err := r.Accounts.Authenticate(ctx, c.token)
			if err != nil || (now.Account.Role == accounts.Admin) != admin || !send(": still here\n\n") {
				return
			}
			check = time.Now().Add(r.checkEvery)
		}
		waiting, stop := context.WithDeadline(ctx, check)
		events, missed, err := reader.Next(waiting)
		stop()
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, context.DeadlineExceeded):
			continue
		case err != nil:
			return
		case missed && !event(ready):
			return
		}
		for _, e := range events {
			var out Event
			switch data := e.Data.(type) {
			case jobs.Job:
				job := toJob(data)
				out = Event{Type: "job", Job: &job}
			case metrics.Sample:
				m := toMetrics(data)
				out = Event{Type: "metrics", Metrics: &m}
			case notifications.Alert:
				a := toAlert(data)
				out = Event{Type: "alert", Alert: &a}
			case notifications.AlertRefresh:
				out = Event{Type: "alert"}
			case activity.Entry:
				entry := toActivityEntry(data)
				out = Event{Type: "activity", Activity: &entry}
			case activity.AskAgain:
				out = Event{Type: "activity"}
			case selfupdate.Status:
				u := toUpdates(data)
				out = Event{Type: "updates", Updates: &u}
			case appstore.Changed:
				out = Event{Type: "apps"}
			case selfupdate.Updating:
				out = Event{Type: "updating", UpdatingTo: &data.Version}
			case remoteaccess.LiveUpdate:
				out = Event{Type: "remote_access"}
			default:
				continue
			}
			if !event(out) {
				return
			}
		}
		select {
		case <-time.After(restBetween):
		case <-ctx.Done():
			return
		}
	}
}
