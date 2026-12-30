package appstore

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/apps"
	"github.com/acasaorg/acasa/internal/database"
)

func openTestService(t *testing.T) *Service {
	t.Helper()
	d, err := database.Open(t.Context(), filepath.Join(t.TempDir(), "acasa.db"), db.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	svc, err := New(d)
	if err != nil {
		t.Fatal(err)
	}
	svc.now = func() time.Time { return time.Date(2026, 12, 30, 22, 0, 0, 0, time.UTC) }
	return svc
}

func TestCuratedInstallOverrideRollbackAndExportImport(t *testing.T) {
	svc := openTestService(t)

	installed, err := svc.InstallFromCatalogue(t.Context(), "jellyfin", InstallInput{})
	if err != nil {
		t.Fatal(err)
	}
	if installed.Mode != ModeCurated || installed.AutoUpdate != AutoUpdateSafe {
		t.Fatalf("unexpected installed mode/policy: %+v", installed)
	}
	if !strings.Contains(installed.EnvText, "TZ=UTC") {
		t.Fatalf("expected default TZ in .env, got %q", installed.EnvText)
	}

	// Add a compose.override.yaml layer -> switches to "override" mode and records rollback point.
	override := "services:\n  jellyfin:\n    environment:\n      TZ: Europe/Bucharest\n"
	updated, _, err := svc.SaveConfig(t.Context(), "jellyfin", ConfigInput{
		EnvText: "TZ=Europe/Bucharest\n",
		ComposeFiles: []apps.ComposeFile{
			installed.ComposeFiles[0],
			{Name: "compose.override.yaml", Content: override},
		},
		AutoUpdate: AutoUpdateManual,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Mode != ModeOverride || !updated.HasRollback || len(updated.ComposeFiles) != 2 {
		t.Fatalf("expected override mode with rollback, got %+v", updated)
	}

	// Export configs, uninstall, re-import, and verify everything comes back!
	bundle, err := svc.ExportConfigs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.Apps) != 1 || len(bundle.Apps[0].ComposeFiles) != 2 {
		t.Fatalf("unexpected export bundle: %+v", bundle)
	}

	// Rollback restores original curated mode & TZ=UTC.
	rolled, err := svc.Rollback(t.Context(), "jellyfin")
	if err != nil {
		t.Fatal(err)
	}
	if rolled.Mode != ModeCurated || len(rolled.ComposeFiles) != 1 || !strings.Contains(rolled.EnvText, "TZ=UTC") {
		t.Fatalf("unexpected rollback result: %+v", rolled)
	}

	if err := svc.Uninstall(t.Context(), "jellyfin"); err != nil {
		t.Fatal(err)
	}
	count, err := svc.ImportConfigs(t.Context(), bundle, false)
	if err != nil || count != 1 {
		t.Fatalf("import failed: count=%d err=%v", count, err)
	}
	restored, err := svc.GetInstalled(t.Context(), "jellyfin")
	if err != nil {
		t.Fatal(err)
	}
	if restored.Mode != ModeOverride || !strings.Contains(restored.EnvText, "Europe/Bucharest") {
		t.Fatalf("unexpected restored stack: %+v", restored)
	}
}

func TestCustomAppRequiresCapabilityConfirmation(t *testing.T) {
	svc := openTestService(t)
	compose := "services:\n  app:\n    image: ghcr.io/example/tool:1.0\n    privileged: true\n"

	_, report, err := svc.CreateCustomApp(t.Context(), CustomAppInput{
		ID:           "my-tool",
		Name:         "My Tool",
		ComposeFiles: []apps.ComposeFile{{Name: "compose.yaml", Content: compose}},
	})
	if !errors.Is(err, ErrCapabilitiesUnconfirmed) || len(report.Warnings) == 0 {
		t.Fatalf("expected ErrCapabilitiesUnconfirmed with warnings, got err=%v report=%+v", err, report)
	}

	created, _, err := svc.CreateCustomApp(t.Context(), CustomAppInput{
		ID:                  "my-tool",
		Name:                "My Tool",
		ComposeFiles:        []apps.ComposeFile{{Name: "compose.yaml", Content: compose}},
		ConfirmCapabilities: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.Source != SourceCustom || created.Mode != ModeCustom || created.AutoUpdate != AutoUpdateManual {
		t.Fatalf("unexpected custom app: %+v", created)
	}
}

func TestCheckImageDigestWithLocalBearerRegistry(t *testing.T) {
	const oldDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	const newDigest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"token":"demo-tok"}`))
		case "/v2/org/app/manifests/1.0":
			if r.Header.Get("Authorization") != "Bearer demo-tok" {
				w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="reg",scope="repository:org/app:pull"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Docker-Content-Digest", newDigest)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	host := strings.TrimPrefix(srv.URL, "http://")
	res, err := CheckImageDigest(t.Context(), srv.Client(), host+"/org/app:1.0@"+oldDigest, "http")
	if err != nil {
		t.Fatal(err)
	}
	if !res.UpdateAvailable || res.RemoteDigest != newDigest {
		t.Fatalf("unexpected digest check result: %+v", res)
	}
}
