package api

import (
	"net/http"
	"slices"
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

	// Members know only the apps that they were given.
	s.want(s.send(request{method: "GET", path: kuma, token: ion}), 404, "app_not_found")
	do("install", "running")
	s.want(s.send(request{method: "GET", path: kuma, token: ion}), 404, "app_not_found")
	give := func(app string) {
		t.Helper()
		me := s.send(request{method: "GET", path: "/api/v1/session", token: ion})
		s.want(me, 200, "")
		s.want(s.send(request{method: "PUT", path: "/api/v1/apps/" + app + "/people/" + me.json["id"].(string), token: ana}), 204, "")
	}
	give("uptime-kuma")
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
	a := s.send(request{method: "GET", path: "/api/v1/store/apps", token: ana})
	s.want(a, 200, "")
	if !strings.Contains(a.Body.String(), `"old-app"`) || !strings.Contains(a.Body.String(), `"jellyfin"`) {
		t.Errorf("got %s", a.Body)
	}
	s.want(s.send(request{method: "GET", path: "/api/v1/store/apps/old-app", token: ana}), 200, "")
	s.want(s.send(request{method: "GET", path: "/api/v1/store/apps/no-such-app", token: ana}), 404, "app_not_found")
	// Uninstalling has taken the app away from everybody.
	a = s.send(request{method: "GET", path: "/api/v1/store/apps", token: ion})
	s.want(a, 200, "")
	if apps := a.json["apps"].([]any); len(apps) != 0 {
		t.Errorf("a member sees %v", apps)
	}

	// An app that left the list can still be deleted when only its data is here.
	s.host.Put(&hostdv1.GetAppResponse{AppId: "old-app", Version: "1.0.0", EverFinished: true, Removed: true, State: hostdv1.AppState_APP_STATE_REMOVED})
	s.want(s.send(request{method: "GET", path: "/api/v1/store/apps/old-app", token: ana}), 200, "")
	a = s.send(request{method: "GET", path: "/api/v1/store/apps", token: ana})
	s.want(a, 200, "")
	if !strings.Contains(a.Body.String(), `"old-app"`) {
		t.Errorf("got %s", a.Body)
	}

	const remove = "/api/v1/store/apps/old-app/delete"
	s.want(s.send(request{method: "POST", path: remove, token: ion, body: fields("password", otherPassword)}), 403, "admins_only")
	s.want(s.send(request{method: "POST", path: remove, token: ana, body: fields("password", "wrong wrong wrong")}), 403, "wrong_name_or_password")
	// The acasa-hostd that checks passwords here has no apps.
	s.want(s.send(request{method: "POST", path: remove, token: ana, body: fields("password", anaPassword)}), 409, "app_not_installed")
	if calls := s.host.Calls(); slices.Contains(calls, "delete") {
		t.Errorf("it was deleted: %v", calls)
	}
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

func TestTheOfferOfAnUpdate(t *testing.T) {
	s, ana, ion, _ := family(t)
	const kuma = "/api/v1/store/apps/uptime-kuma"
	s.host.Updated("uptime-kuma", "2.5.0", "2.5.13", hostdv1.AppUpdateResult_APP_UPDATE_RESULT_RETURNED, hostdv1.AppState_APP_STATE_RUNNING)
	a := s.send(request{method: "GET", path: kuma, token: ana})
	s.want(a, 200, "")
	last, _ := a.json["last_update"].(map[string]any)
	if a.json["update_version"] != "2.5.13" || last["worked"] != false || last["reason"] != "app_unhealthy" || last["to"] != "2.5.13" {
		t.Errorf("got %s", a.Body)
	}
	for _, entry := range a.json["pending_changes"].([]any) {
		if v := entry.(map[string]any)["version"]; v == "2.5.0" {
			t.Errorf("version %v isn't new", v)
		}
	}
	list := s.send(request{method: "GET", path: "/api/v1/store/apps", token: ana})
	if s.want(list, 200, ""); strings.Count(list.Body.String(), `"update_available":true`) != 1 {
		t.Errorf("got %s", list.Body)
	}

	me := s.send(request{method: "GET", path: "/api/v1/session", token: ion})
	s.want(me, 200, "")
	s.want(s.send(request{method: "POST", path: kuma + "/jobs", token: ana, body: fields("action", "start")}), http.StatusAccepted, "")
	for end := time.Now().Add(10 * time.Second); s.send(request{method: "PUT", path: "/api/v1/apps/uptime-kuma/people/" + me.json["id"].(string), token: ana}).Code != 204; {
		if time.Now().After(end) {
			t.Fatal("the gateway doesn't know the app")
		}
		time.Sleep(5 * time.Millisecond)
	}
	a = s.send(request{method: "GET", path: kuma, token: ion})
	if s.want(a, 200, ""); a.json["update_version"] != nil || a.json["last_update"] != nil {
		t.Errorf("a member sees %s", a.Body)
	}

	s.host.Updated("uptime-kuma", "2.5.0", "2.5.13", hostdv1.AppUpdateResult_APP_UPDATE_RESULT_UPDATED, hostdv1.AppState_APP_STATE_RUNNING)
	s.want(s.send(request{method: "POST", path: kuma + "/jobs", token: ana, body: fields("action", "update")}), 409, "app_no_update")
}
