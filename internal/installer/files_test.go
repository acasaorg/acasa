package installer

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func newRelease(t *testing.T, text string) string {
	t.Helper()
	root := t.TempDir()
	for folder, names := range map[string][]string{"bin": programs, "units": units} {
		if err := os.Mkdir(filepath.Join(root, folder), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			if err := os.WriteFile(filepath.Join(root, folder, name), []byte(text+name), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return root
}

func TestCopyRelease(t *testing.T) {
	from, target := newRelease(t, "new"), filepath.Join(t.TempDir(), "1.0.0")
	program := filepath.Join(target, "bin/acasad")
	for _, c := range []struct {
		name   string
		damage func() error
	}{
		{"nothing is there", func() error { return nil }},
		{"it is there", func() error { return nil }},
		{"half a copy is there", func() error { return os.MkdirAll(filepath.Join(target+".partial", "bin/acasad"), 0o700) }},
		{"a program is damaged", func() error { return os.WriteFile(program, []byte("nex"), 0o600) }},
		{"a program is longer", func() error { return os.WriteFile(program, []byte("newacasad+"), 0o600) }},
		{"a unit has another name", func() error { return os.Symlink("x", filepath.Join(target, "units/new")) }},
	} {
		if err := c.damage(); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(stageRelease(from, target), placeRelease(target)); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if same, err := sameRelease(from, target); err != nil || !same {
			t.Errorf("%s: the copy differs, %v", c.name, err)
		}
		if info, err := os.Stat(program); err != nil || info.Mode().Perm() != 0o755 {
			t.Errorf("%s: %v, %v", c.name, info, err)
		}
	}
}

func TestHalfADownload(t *testing.T) {
	if err := complete(newRelease(t, "")); err != nil {
		t.Error(err)
	}
	if err := complete(t.TempDir()); err == nil {
		t.Error("an empty folder looks complete")
	}
}

func TestAFolderIsNeverALink(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core")
	if err := os.Symlink(t.TempDir(), path); err != nil {
		t.Fatal(err)
	}
	if err := makeFolder(path, 0o700, os.Getuid(), os.Getgid()); err == nil {
		t.Error("followed a link")
	}
}

func TestState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "installation.json")
	for text, want := range map[string]state{
		`{"version": "v1.2.3", "finished": true}`: {Version: "v1.2.3", Finished: true},
		`{"version": "v1.2.3", "fin`:              {},
		"":                                        {},
	} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := readState(path); err != nil || got != want {
			t.Errorf("%q: got %v, %v", text, got, err)
		}
	}
	if got, err := readState(path + ".missing"); err != nil || got != (state{}) {
		t.Errorf("without a file: got %v, %v", got, err)
	}
}

func TestPort(t *testing.T) {
	for text, want := range map[string]int{
		"[Socket]\nListenStream=\nListenStream=8080\n": 8080,
		"[Socket]\nListenStream=\n":                    0,
		"":                                             0,
		"ListenStream=x\n":                             0,
	} {
		if got, err := parsePort(text); got != want || (err != nil) != (want == 0) {
			t.Errorf("%q: got %d, %v", text, got, err)
		}
	}
}
