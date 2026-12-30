package settings

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/database"
)

func openTestDB(t *testing.T) (*database.DB, *Service) {
	t.Helper()
	d, err := database.Open(t.Context(), filepath.Join(t.TempDir(), "acasa.db"), db.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	svc := New(d)
	svc.now = func() time.Time { return time.Date(2026, 12, 30, 18, 0, 0, 0, time.UTC) }
	return d, svc
}

func seedAccount(t *testing.T, d *database.DB, id string) {
	t.Helper()
	err := d.Write(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(),
			`INSERT INTO accounts (id, name, name_key, role, created_at) VALUES (?, ?, ?, 'admin', 1)`, id, "user-"+id, "user-"+strings.ToLower(id))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestServerSettingsLifecycle(t *testing.T) {
	_, svc := openTestDB(t)

	got, err := svc.Server(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.ServerName != "" || got.DefaultTheme != ThemeSystem || got.DefaultBackdrop != BackdropMist {
		t.Fatalf("unexpected defaults: %+v", got)
	}

	name := "  Home Rack  "
	theme := ThemeDark
	backdrop := BackdropRose
	updated, err := svc.UpdateServer(t.Context(), ServerPatch{
		ServerName:      &name,
		DefaultTheme:    &theme,
		DefaultBackdrop: &backdrop,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.ServerName != "Home Rack" || updated.DefaultTheme != ThemeDark || updated.DefaultBackdrop != BackdropRose {
		t.Fatalf("unexpected updated settings: %+v", updated)
	}

	again, err := svc.Server(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if again != updated {
		t.Fatalf("round-trip mismatch: got %+v, want %+v", again, updated)
	}
}

func TestServerSettingsValidation(t *testing.T) {
	_, svc := openTestDB(t)

	badName := "bad\nname"
	if _, err := svc.UpdateServer(t.Context(), ServerPatch{ServerName: &badName}); !errors.Is(err, ErrInvalidServerName) {
		t.Fatalf("control char: got %v, want %v", err, ErrInvalidServerName)
	}
	longName := strings.Repeat("a", 65)
	if _, err := svc.UpdateServer(t.Context(), ServerPatch{ServerName: &longName}); !errors.Is(err, ErrInvalidServerName) {
		t.Fatalf("long name: got %v, want %v", err, ErrInvalidServerName)
	}
	badTheme := "neon"
	if _, err := svc.UpdateServer(t.Context(), ServerPatch{DefaultTheme: &badTheme}); !errors.Is(err, ErrInvalidTheme) {
		t.Fatalf("bad theme: got %v, want %v", err, ErrInvalidTheme)
	}
	emptyBackdrop := ""
	if _, err := svc.UpdateServer(t.Context(), ServerPatch{DefaultBackdrop: &emptyBackdrop}); !errors.Is(err, ErrInvalidBackdrop) {
		t.Fatalf("empty server backdrop: got %v, want %v", err, ErrInvalidBackdrop)
	}
}

func TestAccountPreferencesLifecycleAndValidation(t *testing.T) {
	d, svc := openTestDB(t)
	seedAccount(t, d, "A1")

	got, err := svc.Preferences(t.Context(), "A1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Theme != ThemeSystem || got.Backdrop != BackdropInherit || got.OnboardingCompleted || len(got.HomeLayout) != 0 {
		t.Fatalf("unexpected defaults: %+v", got)
	}

	want := AccountPreferences{
		Theme:    ThemeLight,
		Backdrop: BackdropSlate,
		HomeLayout: []WidgetPref{
			{ID: "cpu", Visible: true, Size: SizeCompact},
			{ID: "addresses", Visible: true, Size: SizeWide},
			{ID: "backups", Visible: false, Size: SizeCompact},
		},
		OnboardingCompleted: true,
	}
	saved, err := svc.SavePreferences(t.Context(), "A1", want)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := svc.Preferences(t.Context(), "A1")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Theme != ThemeLight || loaded.Backdrop != BackdropSlate || !loaded.OnboardingCompleted || len(loaded.HomeLayout) != 3 {
		t.Fatalf("unexpected loaded prefs: %+v (saved %+v)", loaded, saved)
	}

	// Reject unknown widget, duplicate widget, and unknown size.
	for _, bad := range [][]WidgetPref{
		{{ID: "unknown", Visible: true, Size: SizeCompact}},
		{{ID: "cpu", Visible: true, Size: SizeCompact}, {ID: "cpu", Visible: false, Size: SizeWide}},
		{{ID: "cpu", Visible: true, Size: "huge"}},
	} {
		if _, err := svc.SavePreferences(t.Context(), "A1", AccountPreferences{
			Theme: ThemeDark, HomeLayout: bad,
		}); !errors.Is(err, ErrInvalidHomeLayout) {
			t.Fatalf("layout %+v: got %v, want %v", bad, err, ErrInvalidHomeLayout)
		}
	}
}
