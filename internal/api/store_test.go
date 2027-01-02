package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

func TestTheStore(t *testing.T) {
	s, ana, ion, _ := family(t)
	const kuma = "/api/v1/store/apps/uptime-kuma"
	look := func(token string) map[string]any {
		t.Helper()
		a := s.send(request{method: "GET", path: kuma, token: token})
		s.want(a, 200, "")
		return a.json
	}
	do := func(action, state string) {
		t.Helper()
		a := s.send(request{method: "POST", path: kuma + "/jobs", token: ana, body: fields("action", action)})
		s.want(a, http.StatusAccepted, "")
		if a.json["subject"] != "app:uptime-kuma" {
			t.Errorf("got %s", a.Body)
		}
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			now := look(ana)
			if job, _ := now["job"].(map[string]any); job["id"] == a.json["id"] && job["state"] == "done" {
				if now["state"] != state {
					t.Errorf("after %s: got %v, want %s", action, now["state"], state)
				}
				return
			}
			if time.Now().After(end) {
				t.Fatalf("%s doesn't end: %v", action, now)
			}
		}
	}

	if now := look(ana); now["state"] != "not_installed" || now["can_install"] != true || now["offers"] != "ready" || now["installed"] != nil {
		t.Errorf("got %v", now)
	}
	s.want(s.send(request{method: "POST", path: kuma + "/jobs", token: ion, body: fields("action", "install")}), 403, "admins_only")
	s.want(s.send(request{method: "POST", path: kuma + "/jobs", token: ana, body: fields("action", "burn")}), 422, "bad_request")
	s.want(s.send(request{method: "POST", path: "/api/v1/store/apps/jellyfin/jobs", token: ana, body: fields("action", "install")}), 409, "app_not_available")

	do("install", "running")
	if now := look(ion); now["state"] != "running" || now["job"] != nil || now["installed"] == nil {
		t.Errorf("a member sees %v", now)
	}
	do("stop", "stopped")
	do("start", "running")
	do("remove", "removed")
	if now := look(ana); now["can_install"] != true || now["installed"] != nil {
		t.Errorf("got %v", now)
	}

	// Something that the list doesn't know anymore can still be seen and removed.
	s.host.Put(&hostdv1.GetAppResponse{AppId: "old-app", Version: "1.0.0", EverFinished: true, State: hostdv1.AppState_APP_STATE_RUNNING})
	a := s.send(request{method: "GET", path: "/api/v1/store/apps", token: ion})
	s.want(a, 200, "")
	if !strings.Contains(a.Body.String(), `"old-app"`) || !strings.Contains(a.Body.String(), `"jellyfin"`) {
		t.Errorf("got %s", a.Body)
	}
	s.want(s.send(request{method: "GET", path: "/api/v1/store/apps/old-app", token: ion}), 200, "")
	s.want(s.send(request{method: "GET", path: "/api/v1/store/apps/no-such-app", token: ion}), 404, "app_not_found")
}

// They only changed rows of the database, and nothing ever ran.
func TestTheSetupOfAppsWaits(t *testing.T) {
	s, ana, _, _ := family(t)
	for _, r := range []request{
		{method: "POST", path: "/api/v1/store/apps/jellyfin/install", body: `{}`},
		{method: "POST", path: "/api/v1/store/apps/jellyfin/rollback"},
		{method: "DELETE", path: "/api/v1/store/apps/jellyfin"},
	} {
		r.token = ana
		s.want(s.send(r), http.StatusNotImplemented, "app_setup_unavailable")
	}
}
