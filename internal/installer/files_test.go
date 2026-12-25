package installer

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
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
	defer unix.Umask(unix.Umask(0o077)) // a hardened server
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
		{"a program can't run", func() error { return os.Chmod(program, 0o600) }},                    //nolint:gosec // the damage
		{"acasad can't look inside", func() error { return os.Chmod(filepath.Dir(program), 0o700) }}, //nolint:gosec // the damage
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
		for _, folder := range []string{".", "bin", "units"} {
			if ok, err := hasMode(filepath.Join(target, folder), 0o755); err != nil || !ok {
				t.Errorf("%s: acasad can't read %s, %v", c.name, folder, err)
			}
		}
	}
}

func TestIsOurs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acasa")
	for _, c := range []struct {
		name string
		make func() error
		want bool
	}{
		{"nothing", func() error { return nil }, true},
		{"our link", func() error { return os.Symlink(program, path) }, true},
		{"another link", func() error { return os.Symlink("/opt/acasa", path) }, false},
		{"a program", func() error { return os.WriteFile(path, nil, 0o600) }, false},
	} {
		if err := errors.Join(os.RemoveAll(path), c.make()); err != nil {
			t.Fatal(err)
		}
		if got, err := isOurs(path); err != nil || got != c.want {
			t.Errorf("%s: %v, %v", c.name, got, err)
		}
	}
}

func TestGroupMembers(t *testing.T) {
	const groups = "root:x:0:\nacasa-old:x:7:eve\nacasa:x:8:dan,acasa,bob\nempty:x:9:\n"
	const users = "root:x:0:0::/:/bin/sh\nacasa:x:5:8::/:/bin/false\ncarl:x:6:8::/:/bin/sh\nbob:x:7:8::/:/bin/sh\n"
	for name, want := range map[string]string{"acasa": "bob carl dan", "empty": "", "old": "-"} {
		others, found := groupMembers(groups, users, name)
		if !found {
			others = []string{"-"}
		}
		if got := strings.Join(others, " "); got != want {
			t.Errorf("%s has %q", name, got)
		}
	}
}

func TestRemoveOthers(t *testing.T) {
	if err := removeOthers(filepath.Join(t.TempDir(), "gone")); err != nil {
		t.Error(err) // an uninstall would never finish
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

func TestIsOurUnit(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.service")
	ours := filepath.Join(dir, "ours.service")
	foreign := filepath.Join(dir, "foreign.service")
	linked := filepath.Join(dir, "linked.service")
	subdir := filepath.Join(dir, "dir.service")
	if err := os.WriteFile(ours, []byte(managedMarker+"\n[Unit]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(foreign, []byte("[Unit]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(ours, linked); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(subdir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path string
		want bool
	}{
		{missing, true},
		{ours, true},
		{foreign, false},
		{linked, false},
		{subdir, false},
	} {
		if got, err := isOurUnit(c.path); err != nil || got != c.want {
			t.Errorf("%s: got %v, %v; want %v", c.path, got, err, c.want)
		}
	}
}

func TestLinkLeavesForeignDotNew(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "acasa")
	dotNew := target + ".new"
	if err := os.WriteFile(dotNew, []byte("foreign"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := link(program, target); err != nil {
		t.Fatalf("link: %v", err)
	}
	if to, err := os.Readlink(target); err != nil || to != program {
		t.Errorf("Readlink = %q, %v; want %q", to, err, program)
	}
	if data, err := os.ReadFile(dotNew); err != nil || string(data) != "foreign" {
		t.Errorf("foreign .new was modified: %q, %v", data, err)
	}
}

func TestRemoveEmptyDir(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	nonEmpty := filepath.Join(dir, "nonempty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(nonEmpty, 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(nonEmpty, "override.conf")
	if err := os.WriteFile(keep, []byte("[Socket]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := removeEmptyDir(empty); err != nil {
		t.Fatalf("removeEmptyDir(empty): %v", err)
	}
	if _, err := os.Stat(empty); !os.IsNotExist(err) {
		t.Errorf("empty dir still exists: %v", err)
	}
	if err := removeEmptyDir(nonEmpty); err != nil {
		t.Fatalf("removeEmptyDir(nonEmpty): %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("file inside non-empty dir disappeared: %v", err)
	}
	if err := removeEmptyDir(filepath.Join(dir, "missing")); err != nil {
		t.Errorf("removeEmptyDir(missing): %v", err)
	}
}
