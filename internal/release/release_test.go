package release

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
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
	// A real program, because it must be for this processor.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Remove(filepath.Join(root, "bin/acasa")), CopyFile(self, filepath.Join(root, "bin/acasa"), 0o700),
		os.WriteFile(filepath.Join(root, versionFile), []byte("v1.0.0\n"), 0o600)); err != nil {
		t.Fatal(err)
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
		{"a unit is missing", func() error { return os.Remove(filepath.Join(target, "units/acasad.socket")) }},
	} {
		if err := c.damage(); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(Stage(from, target), Place(target)); err != nil {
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

func TestVersion(t *testing.T) {
	if got, err := Version(newRelease(t, "")); err != nil || got != "v1.0.0" {
		t.Error(got, err)
	}
	for name, damage := range map[string]func(release string) error{
		"no unit": func(r string) error { return os.Remove(filepath.Join(r, "units/acasad.socket")) },
		"a link": func(r string) error {
			return errors.Join(os.Remove(filepath.Join(r, "bin/acasad")), os.Symlink("acasa", filepath.Join(r, "bin/acasad")))
		},
		"a path as version": func(r string) error { return os.WriteFile(filepath.Join(r, versionFile), []byte("v1.0.0/../x"), 0o600) },
		"not a program":     func(r string) error { return os.WriteFile(filepath.Join(r, "bin/acasa"), []byte("text"), 0o600) },
	} {
		release := newRelease(t, "")
		if err := damage(release); err != nil {
			t.Fatal(err)
		}
		if got, err := Version(release); err == nil {
			t.Errorf("%s: looks like %s", name, got)
		}
	}
}

func TestAFolderIsNeverALink(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core")
	if err := os.Symlink(t.TempDir(), path); err != nil {
		t.Fatal(err)
	}
	if err := MakeFolder(path, 0o700, os.Getuid(), os.Getgid()); err == nil {
		t.Error("followed a link")
	}
}

func TestState(t *testing.T) {
	p := At(t.TempDir())
	if got, err := p.LoadState(); err != nil || got != (State{}) {
		t.Errorf("without a file: got %v, %v", got, err)
	}
	if err := os.MkdirAll(p.Home, 0o700); err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]State{
		`{"version": "v1.2.3", "finished": true}`: {Version: "v1.2.3", Finished: true},
		`{"version": "v1.2.3", "fin`:              {},
		"":                                        {},
	} {
		if err := os.WriteFile(p.State, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := p.LoadState(); err != nil || got != want {
			t.Errorf("%q: got %v, %v", text, got, err)
		}
	}
	if err := errors.Join(os.Remove(p.State), os.Mkdir(p.State, 0o700)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.LoadState(); err == nil {
		t.Error("a file that can't be read looks like none")
	}
}

func TestPort(t *testing.T) {
	p := At(t.TempDir())
	for _, port := range []int{DefaultPort, 8080, DefaultPort} {
		if err := os.MkdirAll(p.Units, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := p.SavePort(port); err != nil {
			t.Fatal(err)
		}
		if got, err := p.Port(); err != nil || got != port {
			t.Errorf("got %d instead of %d, %v", got, port, err)
		}
	}
	for _, text := range []string{"[Socket]\nListenStream=\n", "", "ListenStream=x\n"} {
		if err := os.WriteFile(p.PortFile, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := p.Port(); err == nil {
			t.Errorf("%q: got %d", text, got)
		}
	}
}

func TestUnpack(t *testing.T) {
	from := newRelease(t, "")
	names, err := files(from)
	if err != nil {
		t.Fatal(err)
	}
	pack := func(change func(name string) *tar.Header) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "acasa.tar.gz")
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		zip := gzip.NewWriter(f)
		out := tar.NewWriter(zip)
		add := func(h *tar.Header, text []byte) {
			h.Mode, h.Size = 0o4777, int64(len(text))
			err := out.WriteHeader(h)
			if err == nil {
				_, err = out.Write(text)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		for _, name := range names {
			text, err := os.ReadFile(filepath.Join(from, name))
			if err != nil {
				t.Fatal(err)
			}
			h := change(name)
			if h == nil {
				continue
			}
			if h.Typeflag != tar.TypeReg {
				text = nil
			}
			add(h, text)
		}
		if err := errors.Join(out.Close(), zip.Close(), f.Close()); err != nil {
			t.Fatal(err)
		}
		return path
	}
	normal := func(name string) *tar.Header { return &tar.Header{Typeflag: tar.TypeReg, Name: "acasa/" + name} }

	p := At(t.TempDir())
	if err := os.MkdirAll(p.Releases, 0o700); err != nil {
		t.Fatal(err)
	}
	version, target, err := Unpack(pack(normal), p)
	if err != nil || version != "v1.0.0" || target != p.Release("v1.0.0") {
		t.Fatal(version, target, err)
	}
	if err := Place(target); err != nil {
		t.Fatal(err)
	}
	if same, err := sameRelease(from, target); err != nil || !same {
		t.Error("the unpacked release differs", err)
	}
	if info, err := os.Stat(filepath.Join(target, "bin/acasad")); err != nil || info.Mode() != 0o755 {
		t.Error(info, err)
	}

	for name, change := range map[string]func(h *tar.Header) *tar.Header{
		"leads out":        func(h *tar.Header) *tar.Header { h.Name = "acasa/units/../../../../x"; return h },
		"an absolute path": func(h *tar.Header) *tar.Header { h.Name = "/etc/x"; return h },
		"another file":     func(h *tar.Header) *tar.Header { h.Name = "acasa/bin/sshd"; return h },
		"twice":            func(h *tar.Header) *tar.Header { h.Name = "acasa/bin/acasad"; return h },
		"missing":          func(*tar.Header) *tar.Header { return nil },
		"a link": func(h *tar.Header) *tar.Header {
			h.Typeflag, h.Linkname = tar.TypeSymlink, "/etc/passwd"
			return h
		},
	} {
		archive := pack(func(name string) *tar.Header {
			h := normal(name)
			if name == "units/acasad.socket" {
				return change(h)
			}
			return h
		})
		if _, _, err := Unpack(archive, p); err == nil {
			t.Errorf("%s: unpacked", name)
		}
		if entries, err := os.ReadDir(p.Releases); err != nil || len(entries) != 1 {
			t.Errorf("%s: left %v, %v", name, entries, err)
		}
	}
}

func TestCommandIsOurs(t *testing.T) {
	p := At(t.TempDir())
	path := p.Command
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		make func() error
		want bool
	}{
		{"nothing", func() error { return nil }, true},
		{"our link", func() error { return os.Symlink(p.Program(), path) }, true},
		{"another link", func() error { return os.Symlink("/opt/acasa", path) }, false},
		{"a program", func() error { return os.WriteFile(path, nil, 0o600) }, false},
	} {
		if err := errors.Join(os.RemoveAll(path), c.make()); err != nil {
			t.Fatal(err)
		}
		if got, err := p.CommandIsOurs(); err != nil || got != c.want {
			t.Errorf("%s: %v, %v", c.name, got, err)
		}
	}
}

func TestRemoveOthers(t *testing.T) {
	if err := removeOthers(filepath.Join(t.TempDir(), "gone")); err != nil {
		t.Error(err) // an uninstall would never finish
	}
}
