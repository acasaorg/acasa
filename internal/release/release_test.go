package release

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
			if err := os.WriteFile(filepath.Join(root, folder, name), []byte(managed+"\n"+text+name), 0o600); err != nil {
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
		CopyFile(self, filepath.Join(root, "bin/acasa-updater"), 0o700),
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
		"no program":        func(r string) error { return os.Remove(filepath.Join(r, "bin/acasad")) },
		"a path as version": func(r string) error { return os.WriteFile(filepath.Join(r, versionFile), []byte("v1.0.0/../x"), 0o600) },
		"a unit without our mark": func(r string) error {
			return os.WriteFile(filepath.Join(r, "units/acasa-extra.timer"), []byte("[Timer]\n"), 0o600)
		},
		"the updater is a script": func(r string) error {
			return os.WriteFile(filepath.Join(r, "bin/acasa-updater"), []byte("#!/bin/sh\n"), 0o600)
		},
		"acasad for another processor": func(r string) error {
			text, err := os.ReadFile(filepath.Join(r, "bin/acasa"))
			if err == nil {
				text[18]++ // the processor in the header of a program
				err = os.WriteFile(filepath.Join(r, "bin/acasad"), text, 0o600)
			}
			return err
		},
		"not a program": func(r string) error { return os.WriteFile(filepath.Join(r, "bin/acasa"), []byte("text"), 0o600) },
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

func TestLocked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	look := func(want bool) {
		t.Helper()
		if got, err := Locked(path); err != nil || got != want {
			t.Errorf("got %v, %v, want %v", got, err, want)
		}
	}
	look(false) // nothing has run since the server started
	unlock, free, err := Lock(path)
	if err != nil || !free {
		t.Fatal(free, err)
	}
	look(true)
	unlock()
	look(false)
	if unlock, free, err = Lock(path); err != nil || !free { // looking keeps nobody out
		t.Fatal(free, err)
	}
	unlock()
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
	if err := errors.Join(os.MkdirAll(filepath.Join(from, "share/_app/@a+b"), 0o700),
		os.WriteFile(filepath.Join(from, "share/_app/@a+b/plugin.json"), []byte("{}"), 0o600),
		os.WriteFile(filepath.Join(from, "share/LICENSE"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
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

	defer unix.Umask(unix.Umask(0o077)) // a hardened server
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
	if ok, err := hasMode(filepath.Join(target, "share/_app/@a+b"), 0o755); err != nil || !ok {
		t.Error("acasad can't read share", err)
	}

	for name, change := range map[string]func(h *tar.Header) *tar.Header{
		"leads out":          func(h *tar.Header) *tar.Header { h.Name = "acasa/units/../../../../x"; return h },
		"leads out of share": func(h *tar.Header) *tar.Header { h.Name = "acasa/share/../x"; return h },
		"hidden":             func(h *tar.Header) *tar.Header { h.Name = "acasa/share/.x"; return h },
		"an absolute path":   func(h *tar.Header) *tar.Header { h.Name = "/etc/x"; return h },
		"another file":       func(h *tar.Header) *tar.Header { h.Name = "acasa/bin/sshd"; return h },
		"twice":              func(h *tar.Header) *tar.Header { h.Name = "acasa/bin/acasad"; return h },
		"missing":            func(*tar.Header) *tar.Header { return nil },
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

func TestTooManyFiles(t *testing.T) {
	var archive bytes.Buffer
	out := tar.NewWriter(&archive)
	for i := range maxFiles + 1 {
		if err := out.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: fmt.Sprintf("acasa/share/%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	added := 0
	err := eachFile(tar.NewReader(&archive), func(string, io.Reader) error { added++; return nil })
	if err == nil || added != maxFiles {
		t.Errorf("%d files, %v", added, err)
	}
}

func TestDamagedArchive(t *testing.T) {
	var whole bytes.Buffer
	zip, err := gzip.NewWriterLevel(&whole, gzip.NoCompression)
	if err != nil {
		t.Fatal(err)
	}
	out := tar.NewWriter(zip)
	text := []byte("a program of acasa")
	if err := out.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "acasa/bin/acasad", Size: int64(len(text))}); err != nil {
		t.Fatal(err)
	}
	if _, err := out.Write(text); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(out.Close(), zip.Close()); err != nil {
		t.Fatal(err)
	}
	read := func(archive []byte) error {
		packed, err := gzip.NewReader(bytes.NewReader(archive))
		if err != nil {
			return err
		}
		if err := eachFile(tar.NewReader(packed), func(_ string, from io.Reader) error {
			_, err := io.Copy(io.Discard, from)
			return err
		}); err != nil {
			return err
		}
		return wholeStream(packed)
	}
	if err := read(whole.Bytes()); err != nil {
		t.Error(err)
	}
	damaged := bytes.Replace(whole.Bytes(), text, []byte("a program of acasA"), 1)
	if err := read(damaged); !errors.Is(err, gzip.ErrChecksum) {
		t.Errorf("one other byte: %v", err)
	}
	if err := read(whole.Bytes()[:whole.Len()-8]); err == nil {
		t.Error("the end is missing")
	}
}

// Such a file is a few bytes in an archive, and 3 GB on the disk.
func TestSparseFile(t *testing.T) {
	const size = 3 << 30
	var archive bytes.Buffer
	out := tar.NewWriter(&archive)
	where := fmt.Appendf(nil, "1\n%d\n1\n", size-1) // one piece, at the end
	text := append(append(where, make([]byte, 512-len(where))...), 'x')
	// Go doesn't write sparse files, so the names of the records change below.
	if err := out.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "acasa/bin/acasad", Size: int64(len(text)), PAXRecords: map[string]string{
		"ABC.sparse.major": "1", "ABC.sparse.minor": "0", "ABC.sparse.name": "acasa/bin/acasad", "ABC.sparse.realsize": strconv.Itoa(size),
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := out.Write(text); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	sparse := bytes.NewReader(bytes.ReplaceAll(archive.Bytes(), []byte("ABC."), []byte("GNU.")))
	added := false
	err := eachFile(tar.NewReader(sparse), func(string, io.Reader) error { added = true; return nil })
	if err == nil || !strings.Contains(err.Error(), "at most") || added {
		t.Errorf("a sparse file: %v", err)
	}
}

func TestUnits(t *testing.T) {
	folder := t.TempDir()
	if err := os.Mkdir(filepath.Join(folder, "units"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"acasad.service": "[Install]", "acasad.socket": "[Install]", "acasa-filed@.service": "", "acasa-filed@.socket": "[Install]",
		"acasa-job.service": "Type=oneshot", "acasa-job.timer": "[Install]", "acasa-once2.service": "Type = oneshot\n [Install] ", "acasa.slice": "", DownloadUnit: "", RecoverUnit: "[Install]",
	} {
		if !mayHave("units/" + name) {
			t.Errorf("%s isn't allowed", name)
		}
		if err := os.WriteFile(filepath.Join(folder, "units", name), []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	us, err := UnitsOf(folder)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		got  []string
		want string
	}{
		{us.Starting(), "acasa-once2.service acasad.service acasa-job.timer acasad.socket"},
		{ToStop(us.All()), "acasad.socket acasa-job.timer acasa-filed@*.socket acasad.service acasa-once2.service acasa-job.service acasa-filed@*.service"},
	} {
		if got := strings.Join(c.got, " "); got != c.want {
			t.Errorf("got %s, want %s", got, c.want)
		}
	}
	if us, err := UnitsOf(filepath.Join(folder, "gone")); err != nil || us != nil {
		t.Error(us, err)
	}
}

// Later versions may add names, but these rules can't change for old ones.
func TestNamesInShare(t *testing.T) {
	for name, want := range map[string]bool{
		"share/a": true, "share/_app/@a+b.js": true,
		"share": false, "share/": false, "share/.a": false, "share/-a": false, "share/a b": false, "share/a/../b": false, "shared/a": false,
	} {
		if mayHave(name) != want {
			t.Errorf("%q: allowed is %v, want %v", name, !want, want)
		}
	}
}

// acasa-hostd writes the file that the unit waits for.
func TestAskForDownloadUnit(t *testing.T) {
	folder := t.TempDir()
	if err := AskForDownloadUnit(folder); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(folder)
	if err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
	text, err := os.ReadFile("../../install/units/acasa-get-update.path")
	if err != nil || !strings.Contains(string(text), "\nPathChanged=/var/lib/acasa/hostd/"+entries[0].Name()+"\n") {
		t.Errorf("the unit waits for something else: %v", err)
	}
}

// After a power cut in the middle of an update, nothing may start before the
// repair, also not a unit that only the newer version has.
func TestOwnUnitsWaitForTheRepair(t *testing.T) {
	const folder = "../../install/units"
	entries, err := os.ReadDir(folder)
	if err != nil || len(entries) < len(units) {
		t.Fatal(entries, err)
	}
	for _, e := range entries {
		text, err := os.ReadFile(filepath.Join(folder, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if e.Name() == RecoverUnit || !strings.Contains(string(text), "\n[Install]\n") {
			continue
		}
		for _, key := range []string{"Requires=", "After="} {
			if !slices.ContainsFunc(strings.Split(string(text), "\n"), func(line string) bool {
				value, ok := strings.CutPrefix(line, key)
				return ok && slices.Contains(strings.Fields(value), RecoverUnit)
			}) {
				t.Errorf("%s needs %s%s", e.Name(), key, RecoverUnit)
			}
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

func TestIsOurs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acasad.service")
	file := func(text string) func() error { return func() error { return os.WriteFile(path, []byte(text), 0o600) } }
	for _, c := range []struct {
		name string
		make func() error
		want bool
	}{
		{"nothing", func() error { return nil }, true},
		{"ours", file(managed + "\n[Unit]\n"), true},
		{"another one", file("[Unit]\n"), false},
		{"empty", file(""), false},
		{"it only mentions us", file("[Unit]\n" + managed + "\n"), false},
		{"longer", file(managed + ".\n"), false},
		{"a masked unit", func() error { return os.Symlink("/dev/null", path) }, false},
		{"a folder", func() error { return os.Mkdir(path, 0o700) }, false},
	} {
		if err := errors.Join(os.RemoveAll(path), c.make()); err != nil {
			t.Fatal(err)
		}
		if got, err := IsOurs(path); err != nil || got != c.want {
			t.Errorf("%s: %v, %v", c.name, got, err)
		}
	}
}

func TestForeignUnits(t *testing.T) {
	p, from := At(t.TempDir()), newRelease(t, "")
	extra := filepath.Join(from, "units/acasa-extra.service")
	if err := errors.Join(os.MkdirAll(p.Units, 0o700), os.MkdirAll(p.OtherUnits[1], 0o700),
		os.WriteFile(extra, []byte(managed+"\n"), 0o600), p.PlaceUnit(from, "acasad.socket")); err != nil {
		t.Fatal(err)
	}
	if got, err := p.ForeignUnits(from); err != nil || got != nil {
		t.Error(got, err)
	}
	inUnits, inPackage := filepath.Join(p.Units, "acasa-extra.service"), filepath.Join(p.OtherUnits[1], RecoverUnit)
	for _, path := range []string{inUnits, inPackage, filepath.Join(p.Units, "acasa-other.service")} {
		if err := os.WriteFile(path, []byte("[Service]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := p.ForeignUnits(from); err != nil || !slices.Equal(got, []string{inUnits, inPackage}) {
		t.Error(got, err)
	}
	if err := p.PlaceUnit(from, "acasa-extra.service"); err != nil {
		t.Error(err)
	}
	if text, err := os.ReadFile(inUnits); err != nil || string(text) != "[Service]\n" {
		t.Errorf("somebody else's unit is now %q, %v", text, err)
	}
}

func TestUsersFile(t *testing.T) {
	p := At(t.TempDir())
	if err := p.SaveUsersFile(); err != nil {
		t.Fatal(err)
	}
	if ours, err := p.UsersFileIsOurs(); err != nil || !ours {
		t.Error("our own file isn't ours", err)
	}
	if err := os.WriteFile(p.UsersFile, []byte("u acasa 555\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ours, err := p.UsersFileIsOurs(); err != nil || ours {
		t.Error("another file is ours", err)
	}
}

func TestLinkAndRemoveEmpty(t *testing.T) {
	folder := t.TempDir()
	path := filepath.Join(folder, "acasa")
	if err := errors.Join(os.WriteFile(path+".new", []byte("mine"), 0o600), Link("x", path), Link("y", path)); err != nil {
		t.Fatal(err)
	}
	if to, err := os.Readlink(path); err != nil || to != "y" {
		t.Error(to, err)
	}
	if err := errors.Join(Remove(path), RemoveEmpty(folder)); err != nil {
		t.Error(err)
	}
	if text, err := os.ReadFile(path + ".new"); err != nil || string(text) != "mine" {
		t.Errorf("somebody else's file is now %q, %v", text, err)
	}
	if err := errors.Join(Remove(path+".new"), RemoveEmpty(folder), RemoveEmpty(folder)); err != nil {
		t.Error(err)
	}
	if _, err := os.Lstat(folder); err == nil {
		t.Error("the empty folder is still there")
	}
}

func TestRemoveOthers(t *testing.T) {
	if err := removeOthers(filepath.Join(t.TempDir(), "gone")); err != nil {
		t.Error(err) // an uninstall would never finish
	}
}
