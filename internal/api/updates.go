package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/acasaorg/acasa/internal/selfupdate"
)

// Updates says what is known about new versions of acasa.
type Updates struct {
	Installed string        `json:"installed" doc:"The version that is running"`
	Looks     string        `json:"looks" doc:"daily: once a day. only_now: when an admin asks. not_yet: this version doesn't look for new ones. own_build: somebody built this version, and there are no new ones for it. Treat an unknown value like only_now"`
	Now       time.Time     `json:"now" doc:"The clock of the server. A wrong one makes a good list of versions look too old"`
	LookedAt  *time.Time    `json:"looked_at,omitempty" doc:"Missing before the first time"`
	WorkedAt  *time.Time    `json:"worked_at,omitempty" doc:"When looking worked for the last time"`
	Problem   string        `json:"problem,omitempty" doc:"Why looking didn't work. unreachable: no internet, or the website is down. untrusted: what came isn't signed by acasa, or is older than what the server knows. ended: the newest list is too old, so perhaps somebody hides the next one. clock: the clock of the server is behind"`
	Overdue   bool          `json:"overdue" doc:"Looking hasn't worked for so long that an admin should know without asking"`
	Withdrawn bool          `json:"withdrawn" doc:"The installed version has a serious mistake, and nobody should use it any more"`
	Offer     *UpdateOffer  `json:"offer,omitempty" doc:"The version that this server can get now"`
	Result    *UpdateResult `json:"result,omitempty" doc:"How the last update ended, until an admin has seen it"`
	Job       *Job          `json:"job,omitempty" doc:"The update that runs, or one that failed in the last day. Its steps are downloading and installing. Its error codes are stopped, went_back, proof_gone: the download took longer than an hour, so it needs the password again and goes on where it was, update_untrusted, no_space, and host_unavailable"`
}

// UpdateResult is how an update ended.
type UpdateResult struct {
	Number int64     `json:"number" doc:"For saying that an admin has seen it"`
	From   string    `json:"from"`
	To     string    `json:"to"`
	Worked bool      `json:"worked" doc:"If not, the version from before is running, with all its data"`
	Reason string    `json:"reason,omitempty" doc:"Why it didn't work, in English, for people who know servers"`
	At     time.Time `json:"at"`
}

// UpdateOffer is a new version.
type UpdateOffer struct {
	Version  string            `json:"version"`
	Date     time.Time         `json:"date"`
	Size     int64             `json:"size_bytes" doc:"Of the download"`
	Security bool              `json:"security" doc:"It closes a hole that the installed version has"`
	News     map[string]string `json:"news" doc:"What is new, as plain text by language. en is always there. Never show it as HTML"`
	Missing  int64             `json:"missing_bytes" doc:"How much space must become free first, or 0"`
	WentBack bool              `json:"went_back" doc:"This server had it already, and it didn't work. An app offers to try again, but doesn't announce it"`
}

func toUpdates(s selfupdate.Status) Updates {
	when := func(t time.Time) *time.Time {
		if t.IsZero() {
			return nil
		}
		return &t
	}
	out := Updates{
		Installed: s.Installed, Looks: string(s.Looks), Now: s.Now, LookedAt: when(s.LookedAt), WorkedAt: when(s.WorkedAt),
		Problem: string(s.Problem), Overdue: s.Overdue, Withdrawn: s.Withdrawn,
	}
	if o := s.Offer; o != nil {
		out.Offer = &UpdateOffer{Version: o.Version, Date: o.Date, Size: o.Size, Security: o.Security, News: o.News, Missing: o.Missing, WentBack: o.WentBack}
	}
	if u := s.Result; u != nil {
		out.Result = &UpdateResult{Number: u.Number, From: u.From, To: u.To, Worked: u.Worked, Reason: u.Reason, At: u.At}
	}
	if s.Job != nil {
		j := toJob(*s.Job)
		out.Job = &j
	}
	return out
}

type (
	startUpdateInput struct {
		Body struct {
			Version  string `json:"version" maxLength:"100" doc:"The one that the person has seen. It is refused when another one is offered by now"`
			Password string `json:"password" maxLength:"1024" doc:"Of the admin who asks"`
		}
	}
	seenInput struct {
		Body struct {
			Number int64 `json:"number" minimum:"1"`
		}
	}
	updatesOutput       struct{ Body Updates }
	updateSettingsInput struct {
		Body struct {
			Daily bool `json:"daily" doc:"Whether to look once a day"`
		}
	}
)

func addUpdates(r *routes) {
	answer := func(s selfupdate.Status, err error) (*updatesOutput, error) { return &updatesOutput{toUpdates(s)}, err }

	add(r, admins, huma.Operation{
		OperationID: "get-updates", Method: http.MethodGet, Path: "/api/v1/updates",
		Summary: "See whether there is a new version of acasa",
	}, func(ctx context.Context, _ *none) (*updatesOutput, error) { return answer(r.Updates.Status(ctx)) })

	add(r, admins, huma.Operation{
		OperationID: "look-for-updates", Method: http.MethodPost, Path: "/api/v1/updates/look",
		Summary:     "Look for a new version now",
		Description: "It can take half a minute. When it doesn't work, the answer has a problem.",
	}, func(ctx context.Context, _ *none) (*updatesOutput, error) { return answer(r.Updates.Look(ctx, true)) })

	add(r, admins, huma.Operation{
		OperationID: "set-update-settings", Method: http.MethodPut, Path: "/api/v1/updates/settings",
		Summary: "Choose whether the server looks for new versions once a day",
	}, func(ctx context.Context, in *updateSettingsInput) (*updatesOutput, error) {
		return answer(r.Updates.LookDaily(ctx, in.Body.Daily))
	})

	add(r, admins, huma.Operation{
		OperationID: "start-update", Method: http.MethodPost, Path: "/api/v1/updates/start",
		Summary: "Download the new version and install it, with the password of the admin",
	}, func(ctx context.Context, in *startUpdateInput) (*updatesOutput, error) {
		c := callerOf(ctx)
		return answer(r.Updates.Start(ctx, c.session, c.address, in.Body.Password, in.Body.Version))
	})

	add(r, admins, huma.Operation{
		OperationID: "stop-update", Method: http.MethodPost, Path: "/api/v1/updates/stop",
		Summary: "Stop the download. Once it installs, it is too late",
	}, func(ctx context.Context, _ *none) (*none, error) { return nil, r.Updates.Stop(ctx) })

	add(r, admins, huma.Operation{
		OperationID: "saw-update-result", Method: http.MethodPost, Path: "/api/v1/updates/seen",
		Summary: "Say that an admin has seen how the last update ended",
	}, func(ctx context.Context, in *seenInput) (*updatesOutput, error) {
		return answer(r.Updates.SawResult(ctx, in.Body.Number))
	})
}
