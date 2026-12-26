package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/acasaorg/acasa/internal/activity"
	"github.com/acasaorg/acasa/internal/jobs"
	"github.com/acasaorg/acasa/internal/live"
)

func (s *server) activity(token, query string) (page Activity) {
	s.t.Helper()
	a := s.send(request{method: "GET", path: "/api/v1/activity" + query, token: token})
	s.want(a, http.StatusOK, "")
	if err := json.Unmarshal(a.Body.Bytes(), &page); err != nil {
		s.t.Fatal(err)
	}
	return page
}

func TestTheTimeline(t *testing.T) {
	s, ana, ion, _ := family(t)
	s.want(s.send(request{method: "GET", path: "/api/v1/activity", token: ion}), http.StatusForbidden, "admins_only")
	s.want(s.send(request{method: "GET", path: "/api/v1/activity"}), http.StatusUnauthorized, "signed_out")

	started, err := s.jobs.Start(t.Context(), "test", "app/immich", s.idOf(ion), nil)
	if err != nil {
		t.Fatal(err)
	}
	page := s.activity(ana, "")
	if len(page.Entries) != 2 || page.Older != "" {
		t.Fatalf("got %+v", page)
	}
	job, claim := page.Entries[0], page.Entries[1]
	if job.Job == nil || job.Job.ID != started.ID || job.By != s.idOf(ion) || job.Change != nil {
		t.Errorf("got %+v", job)
	}
	if claim.Change == nil || claim.Change.Action != "claim-server" || claim.Change.Result != "done" ||
		claim.By != "setup-code" || claim.Change.Details["account"] != s.idOf(ana) || claim.Job != nil {
		t.Errorf("got %+v", claim)
	}

	first := s.activity(ana, "?limit=1")
	if len(first.Entries) != 1 || first.Older == "" {
		t.Fatalf("got %+v", first)
	}
	if second := s.activity(ana, "?limit=1&before="+first.Older); len(second.Entries) != 1 || second.Entries[0].ID != claim.ID {
		t.Errorf("got %+v", second)
	}
	for _, query := range []string{"?before=x", "?before=" + strings.Repeat("1", 101), "?limit=0", "?limit=101"} {
		s.want(s.send(request{method: "GET", path: "/api/v1/activity" + query, token: ana}), http.StatusUnprocessableEntity, "bad_request")
	}
}

// Every admin hears about a change at once. A member never does.
func TestTheTimelineIsLive(t *testing.T) {
	s, ana, ion, _ := family(t)
	admin, member := s.open(s.handler, ana), s.open(s.handler, ion)
	admin.want("ready")
	member.want("ready")
	s.hub.Publish(live.Event{Key: "activity", Data: activity.AskAgain{}})
	if e := admin.next(); e["type"] != "activity" || e["activity"] != nil {
		t.Errorf("got %v", e)
	}
	s.hub.Publish(live.Event{Key: "change-7", Data: activity.Entry{ID: "change-7", Change: &activity.Change{Action: "new"}}})
	e := admin.next()
	if entry, _ := e["activity"].(map[string]any); e["type"] != "activity" || entry["id"] != "change-7" {
		t.Errorf("got %v", e)
	}
	s.hub.Publish(live.Event{Key: "x", Data: jobs.Job{ID: "for ion"}, Account: s.idOf(ion)})
	member.want("job") // and nothing before it
}
