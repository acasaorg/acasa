package api

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestStoreInstallConfigRollbackAndMemberIsolation(t *testing.T) {
	s, ana, ion, _ := family(t)

	// Store lists curated starter apps.
	a := s.send(request{method: "GET", path: "/api/v1/store/apps", token: ana})
	s.want(a, 200, "")
	if !strings.Contains(a.Body.String(), `"jellyfin"`) || !strings.Contains(a.Body.String(), `"uptime-kuma"`) {
		t.Fatalf("expected starter catalogue apps, got %s", a.Body)
	}

	// Members cannot install apps.
	s.want(s.send(request{
		method: "POST",
		path:   "/api/v1/store/apps/jellyfin/install",
		token:  ion,
		body:   `{}`,
	}), 403, "admins_only")

	// Admin installs Jellyfin with a custom .env entry.
	a = s.send(request{
		method: "POST",
		path:   "/api/v1/store/apps/jellyfin/install",
		token:  ana,
		body:   `{"env_text":"TZ=Europe/Bucharest\nAPI_KEY=secret-test-val\n"}`,
	})
	s.want(a, 200, "")
	if a.json["mode"] != "curated" {
		t.Fatalf("expected curated mode, got %s", a.Body)
	}

	// Admin sees .env and Compose files in detail; member NEVER sees .env or Compose files.
	a = s.send(request{method: "GET", path: "/api/v1/store/apps/jellyfin", token: ana})
	s.want(a, 200, "")
	if !strings.Contains(a.Body.String(), "secret-test-val") {
		t.Fatalf("expected admin to see .env values, got %s", a.Body)
	}
	a = s.send(request{method: "GET", path: "/api/v1/store/apps/jellyfin", token: ion})
	s.want(a, 200, "")
	if strings.Contains(a.Body.String(), "secret-test-val") {
		t.Fatalf("member must never receive admin .env values: %s", a.Body)
	}

	// Admin saves an override Compose file + updated .env, then rolls back.
	var detail StoreAppDetail
	a = s.send(request{method: "GET", path: "/api/v1/store/apps/jellyfin", token: ana})
	if err := json.Unmarshal(a.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	saveBody, _ := json.Marshal(SaveAppConfigBody{
		EnvText: "TZ=UTC\n",
		ComposeFiles: []ComposeFileBody{
			{Name: "compose.yaml", Content: detail.ComposeYAML},
			{Name: "compose.override.yaml", Content: "services:\n  jellyfin:\n    environment:\n      TZ: UTC\n"},
		},
		AutoUpdate: "manual",
	})
	a = s.send(request{method: "PUT", path: "/api/v1/store/apps/jellyfin/config", token: ana, body: string(saveBody)})
	s.want(a, 200, "")
	if !strings.Contains(a.Body.String(), `"mode":"override"`) {
		t.Fatalf("expected override mode, got %s", a.Body)
	}

	// Export & rollback work cleanly.
	exp := s.send(request{method: "GET", path: "/api/v1/store/export", token: ana})
	s.want(exp, 200, "")
	if !strings.Contains(exp.Body.String(), "compose.override.yaml") {
		t.Fatalf("expected override file in export, got %s", exp.Body)
	}
	rb := s.send(request{method: "POST", path: "/api/v1/store/apps/jellyfin/rollback", token: ana})
	s.want(rb, 200, "")
	if rb.json["mode"] != "curated" {
		t.Fatalf("expected rollback to curated mode, got %s", rb.Body)
	}
}
