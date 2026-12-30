package api

import (
	"encoding/json"
	"testing"
)

func TestServerSettingsAndPreferencesRoutes(t *testing.T) {
	s, ana, ion, _ := family(t)

	// Signed-in users can read server settings; only admins can update them.
	a := s.send(request{method: "GET", path: "/api/v1/settings", token: ion})
	s.want(a, 200, "")
	if a.json["default_theme"] != "system" || a.json["default_backdrop"] != "mist" {
		t.Fatalf("unexpected default server settings: %s", a.Body)
	}

	s.want(s.send(request{
		method: "PATCH",
		path:   "/api/v1/settings",
		token:  ion,
		body:   `{"server_name":"My Lab"}`,
	}), 403, "admins_only")

	a = s.send(request{
		method: "PATCH",
		path:   "/api/v1/settings",
		token:  ana,
		body:   `{"server_name":"Vlad Home","default_theme":"dark","default_backdrop":"rose"}`,
	})
	s.want(a, 200, "")
	if a.json["server_name"] != "Vlad Home" || a.json["default_theme"] != "dark" || a.json["default_backdrop"] != "rose" {
		t.Fatalf("unexpected updated server settings: %s", a.Body)
	}

	// Both admins and members can read and save their own preferences independently.
	a = s.send(request{method: "GET", path: "/api/v1/me/preferences", token: ion})
	s.want(a, 200, "")
	if a.json["onboarding_completed"] != false {
		t.Fatalf("expected onboarding_completed=false, got %s", a.Body)
	}

	a = s.send(request{
		method: "PUT",
		path:   "/api/v1/me/preferences",
		token:  ion,
		body:   `{"theme":"light","backdrop":"slate","onboarding_completed":true,"home_layout":[{"id":"apps","visible":true,"size":"wide"},{"id":"addresses","visible":true,"size":"compact"}]}`,
	})
	s.want(a, 200, "")

	// Ana's preferences remain untouched.
	a = s.send(request{method: "GET", path: "/api/v1/me/preferences", token: ana})
	s.want(a, 200, "")
	if a.json["theme"] != "system" || a.json["onboarding_completed"] != false {
		t.Fatalf("ana preferences changed unexpectedly: %s", a.Body)
	}

	// Ion's preferences persist across requests.
	a = s.send(request{method: "GET", path: "/api/v1/me/preferences", token: ion})
	s.want(a, 200, "")
	var prefs AccountPreferences
	if err := json.Unmarshal(a.Body.Bytes(), &prefs); err != nil {
		t.Fatal(err)
	}
	if prefs.Theme != "light" || prefs.Backdrop != "slate" || !prefs.OnboardingCompleted || len(prefs.HomeLayout) != 2 {
		t.Fatalf("unexpected persisted prefs: %+v", prefs)
	}
}

func TestHomeStatusRoutes(t *testing.T) {
	s, ana, ion, _ := family(t)

	// Backups status is admins-only.
	s.want(s.send(request{method: "GET", path: "/api/v1/backups/status", token: ion}), 403, "admins_only")
	a := s.send(request{method: "GET", path: "/api/v1/backups/status", token: ana})
	s.want(a, 200, "")
	if a.json["state"] != "not_configured" {
		t.Fatalf("unexpected backup status: %s", a.Body)
	}

	// Remote access status is visible to signed-in users.
	a = s.send(request{method: "GET", path: "/api/v1/remote-access/status", token: ion})
	s.want(a, 200, "")
	if a.json["state"] != "not_configured" || a.json["configured"] != false {
		t.Fatalf("unexpected remote access status: %s", a.Body)
	}
}
