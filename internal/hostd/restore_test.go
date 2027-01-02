package hostd

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/release"
)

func TestTheAdminsInARestore(t *testing.T) {
	if admins, waiting := Admins(t.TempDir()); admins != nil || waiting {
		t.Errorf("without any file: %v %v", admins, waiting)
	}
	fresh := t.TempDir()
	if _, err := CreateSetupCode(fresh); err != nil {
		t.Fatal(err)
	}
	if admins, waiting := Admins(fresh); admins != nil || !waiting {
		t.Errorf("a new server: %v %v", admins, waiting)
	}

	h := claimed(t)
	if admins, waiting := Admins(h.dir); !slices.Equal(admins, []string{ana}) || waiting {
		t.Errorf("with an owner: %v %v", admins, waiting)
	}
	if err := os.WriteFile(filepath.Join(h.dir, linuxUsersCopy), []byte("the newest"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Without the admins, everything else stays.
	in := t.TempDir()
	next := filepath.Join(in, "state")
	code, err := StateForRestore(h.dir, "", in)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(next)
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(linuxUsersCopy) {
		t.Errorf("the new state has %v %v", entries, err)
	}
	// What the updater does, and then a new acasa-hostd.
	before := filepath.Join(t.TempDir(), "before")
	if err := release.Replace(filepath.Join(h.dir, "state"), before); err != nil {
		t.Fatal(err)
	}
	if err := release.Replace(next, filepath.Join(h.dir, "state")); err != nil {
		t.Fatal(err)
	}
	if err := release.Replace(filepath.Join(in, setupFile), filepath.Join(h.dir, setupFile)); err != nil {
		t.Fatal(err)
	}
	h = start(t, h.dir)
	h.wantState(hostdv1.SetupState_SETUP_STATE_WAITING)
	h.want("", h.claim(code, ion, anaPassword))

	// Undo: the admins from before, and the newest of the rest.
	if err := os.WriteFile(filepath.Join(before, filepath.Base(linuxUsersCopy)), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := StateForRestore(h.dir, before, in); err != nil || code != "" {
		t.Fatalf("with admins: %q %v", code, err)
	}
	if text, err := os.ReadFile(filepath.Join(next, filepath.Base(linuxUsersCopy))); err != nil || string(text) != "the newest" {
		t.Errorf("the Linux users: %q %v", text, err)
	}
	back := t.TempDir()
	if err := release.Replace(next, filepath.Join(back, "state")); err != nil {
		t.Fatal(err)
	}
	if admins, _ := Admins(back); !slices.Equal(admins, []string{ana}) {
		t.Errorf("the admins from before: %v", admins)
	}
}
