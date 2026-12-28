package installer

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acasaorg/acasa/internal/release"
)

// Stopping a slice would kill what runs inside, such as apps.
func TestStoppingLeavesSlicesAlone(t *testing.T) {
	folder := t.TempDir()
	defer func(old release.Paths) { at = old }(at)
	at = release.At(folder)
	units, log := filepath.Join(at.Current, "units"), filepath.Join(folder, "log")
	if err := errors.Join(os.MkdirAll(units, 0o700), os.MkdirAll(at.Units, 0o700)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"acasad.service", "acasad.socket", "acasa-filed@.service", "acasa.slice"} {
		if err := errors.Join(os.WriteFile(filepath.Join(units, name), nil, 0o600), os.WriteFile(filepath.Join(at.Units, name), []byte("# Managed by acasa.\n"), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	// Somebody else's with a name of ours. Nothing may stop or disable it.
	if err := os.WriteFile(filepath.Join(at.Units, "acasa-hostd.service"), []byte("[Service]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := "#!/bin/sh\necho \"$@\" >> " + log + "\n"
	if err := os.WriteFile(filepath.Join(folder, "systemctl"), []byte(fake), 0o700); err != nil { //nolint:gosec // a program
		t.Fatal(err)
	}
	t.Setenv("PATH", folder+":"+os.Getenv("PATH"))

	if err := errors.Join(eachUnit(t.Context(), "stop"), eachUnit(t.Context(), "disable")); err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	const want = "stop acasad.socket|stop acasad.service|stop acasa-filed@*.service|" +
		"disable acasad.socket|disable acasa.slice|disable acasad.service|disable acasa-filed@.service|"
	if got := strings.ReplaceAll(string(text), "\n", "|"); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// Every unit shipped in install/units must carry the managed marker so install
// and self-update never refuse our own release.
func TestBundledUnitsAreMarked(t *testing.T) {
	dir := filepath.Join("..", "..", "install", "units")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("no unit files in install/units")
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(raw), "# Managed by acasa.\n") {
			t.Errorf("install/units/%s does not start with %q", e.Name(), "# Managed by acasa.")
		}
		// Five starts in ten seconds would close it for good, also to the old version.
		if strings.Contains(string(raw), "\n[Install]\n") && !strings.Contains(string(raw), "\nStartLimitIntervalSec=0\n") {
			t.Errorf("install/units/%s has a limit for starts", e.Name())
		}
	}
}
