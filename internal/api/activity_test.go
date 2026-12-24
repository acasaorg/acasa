package api

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestActivityTimeline(t *testing.T) {
	s, ana, ion, _ := family(t)
	ionSess, err := s.routes.Accounts.Authenticate(t.Context(), ion)
	if err != nil {
		t.Fatal(err)
	}
	ionID := ionSess.Account.ID

	if a := s.send(request{method: http.MethodGet, path: "/api/v1/activity"}); a.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: %d %s", a.Code, a.Body)
	}
	if a := s.send(request{method: http.MethodGet, path: "/api/v1/activity?limit=0", token: ana}); a.Code != http.StatusUnprocessableEntity {
		t.Fatalf("limit=0: %d %s", a.Code, a.Body)
	}
	if a := s.send(request{method: http.MethodGet, path: "/api/v1/activity?limit=999", token: ana}); a.Code != http.StatusUnprocessableEntity {
		t.Fatalf("limit=999: %d %s", a.Code, a.Body)
	}

	// Start one system/admin job and one job owned by Ion.
	if _, err := s.jobs.Start(t.Context(), "test", "admin-task", "", map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.jobs.Start(t.Context(), "test", "ion-task", ionID, map[string]string{}); err != nil {
		t.Fatal(err)
	}

	// Admin sees hostd audit entries and all jobs.
	a := s.send(request{method: http.MethodGet, path: "/api/v1/activity", token: ana})
	if a.Code != http.StatusOK {
		t.Fatalf("admin: %d %s", a.Code, a.Body)
	}
	var adminFeed ActivityFeed
	if err := json.Unmarshal(a.Body.Bytes(), &adminFeed); err != nil {
		t.Fatalf("decode admin feed: %v (%s)", err, a.Body)
	}
	var foundAudit, foundAdminJob, foundIonJob bool
	for _, e := range adminFeed.Entries {
		if e.Kind == "audit" && e.Audit != nil && e.Audit.Action == "claim-server" {
			foundAudit = true
		}
		if e.Kind == "job" && e.Job != nil && e.Job.Subject == "admin-task" {
			foundAdminJob = true
		}
		if e.Kind == "job" && e.Job != nil && e.Job.Subject == "ion-task" {
			foundIonJob = true
		}
	}
	if !foundAudit || !foundAdminJob || !foundIonJob {
		t.Errorf("admin missing entries (audit=%v adminJob=%v ionJob=%v): %s", foundAudit, foundAdminJob, foundIonJob, a.Body)
	}

	// ?limit=1 returns at most 1 entry.
	limited := s.send(request{method: http.MethodGet, path: "/api/v1/activity?limit=1", token: ana})
	if limited.Code != http.StatusOK {
		t.Fatalf("limit=1: %d %s", limited.Code, limited.Body)
	}
	var limitedFeed ActivityFeed
	if err := json.Unmarshal(limited.Body.Bytes(), &limitedFeed); err != nil {
		t.Fatalf("decode limited: %v", err)
	}
	if len(limitedFeed.Entries) != 1 {
		t.Errorf("limit=1 returned %d entries, want 1", len(limitedFeed.Entries))
	}

	// Member sees ONLY their own job — never audit entries or admin jobs.
	m := s.send(request{method: http.MethodGet, path: "/api/v1/activity", token: ion})
	if m.Code != http.StatusOK {
		t.Fatalf("member: %d %s", m.Code, m.Body)
	}
	var memberFeed ActivityFeed
	if err := json.Unmarshal(m.Body.Bytes(), &memberFeed); err != nil {
		t.Fatalf("decode member feed: %v (%s)", err, m.Body)
	}
	if len(memberFeed.Entries) != 1 || memberFeed.Entries[0].Kind != "job" || memberFeed.Entries[0].Job.Subject != "ion-task" {
		t.Errorf("member should see only ion-task job, got: %s", m.Body)
	}
}
