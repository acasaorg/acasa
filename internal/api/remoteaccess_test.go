package api

import (
	"strings"
	"testing"
)

func TestSystemSpecsAndRemoteAccessRoutes(t *testing.T) {
	s, ana, ion, _ := family(t)

	// Both admin and member can read server hardware specs and remote access status.
	a := s.send(request{method: "GET", path: "/api/v1/system/specs", token: ion})
	s.want(a, 200, "")
	if a.json["cpu_model"] == "" || a.json["os_name"] == "" {
		t.Fatalf("expected hardware specs, got %s", a.Body)
	}

	// Members cannot read or mutate admin remote access configuration.
	s.want(s.send(request{method: "GET", path: "/api/v1/remote-access/config", token: ion}), 403, "admins_only")
	s.want(s.send(request{
		method: "POST",
		path:   "/api/v1/remote-access/connect",
		token:  ion,
		body:   `{"provider":"tailscale"}`,
	}), 403, "admins_only")

	// Admin reads provider list including tailscale, headscale, netbird, pangolin.
	a = s.send(request{method: "GET", path: "/api/v1/remote-access/config", token: ana})
	s.want(a, 200, "")
	for _, want := range []string{`"tailscale"`, `"headscale"`, `"netbird"`, `"pangolin"`} {
		if !strings.Contains(a.Body.String(), want) {
			t.Fatalf("expected provider %s in %s", want, a.Body)
		}
	}

	// Connecting Tailscale with an auth key succeeds and never echoes the key back.
	a = s.send(request{
		method: "POST",
		path:   "/api/v1/remote-access/connect",
		token:  ana,
		body:   `{"provider":"tailscale","hostname":"mybox","auth_key":"tskey-auth-super-secret","password":"` + anaPassword + `"}`,
	})
	s.want(a, 200, "")
	if a.json["state"] != "connected" || strings.Contains(a.Body.String(), "tskey-auth-super-secret") {
		t.Fatalf("unexpected connect response: %s", a.Body)
	}

	// Signed-in status reflects Tailscale connected.
	a = s.send(request{method: "GET", path: "/api/v1/remote-access/status", token: ion})
	s.want(a, 200, "")
	if a.json["provider"] != "tailscale" || a.json["state"] != "connected" {
		t.Fatalf("unexpected member status: %s", a.Body)
	}

	// Connecting Headscale Control Plane installs the managed headscale (+ headplane) stack.
	a = s.send(request{
		method: "POST",
		path:   "/api/v1/remote-access/connect",
		token:  ana,
		body:   `{"provider":"headscale","headscale_role":"control_plane","headplane_enabled":true,"control_url":"https://hs.example.com","base_domain":"home.internal","hostname":"acasa","password":"` + anaPassword + `"}`,
	})
	s.want(a, 200, "")
	if a.json["state"] != "connected" || a.json["headscale_role"] != "control_plane" {
		t.Fatalf("unexpected headscale control plane response: %s", a.Body)
	}

	// Its setup is saved with the configured URL.
	a = s.send(request{method: "GET", path: "/api/v1/store/export", token: ana})
	s.want(a, 200, "")
	if !strings.Contains(a.Body.String(), "https://hs.example.com") {
		t.Fatalf("expected the saved headscale env: %s", a.Body)
	}

	// Planned providers return 501 with clear code.
	s.want(s.send(request{
		method: "POST",
		path:   "/api/v1/remote-access/connect",
		token:  ana,
		body:   `{"provider":"netbird","password":"` + anaPassword + `"}`,
	}), 501, "remote_provider_coming_soon")

	// Disconnect resets state to disconnected.
	a = s.send(request{method: "POST", path: "/api/v1/remote-access/disconnect", token: ana, body: `{"password":"` + anaPassword + `"}`})
	s.want(a, 200, "")
	if a.json["state"] != "disconnected" {
		t.Fatalf("expected disconnected, got %s", a.Body)
	}
}
