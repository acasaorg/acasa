package platform

import (
	"archive/tar"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

func TestPackFolder(t *testing.T) {
	from := t.TempDir()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(os.Mkdir(from+"/data", 0o755))
	check(os.WriteFile(from+"/data/b\nc", []byte("text"), 0o640))
	check(os.Link(from+"/data/b\nc", from+"/data/second"))
	check(os.Symlink("/etc/passwd", from+"/data/link"))
	check(unix.Mkfifo(from+"/data/pipe", 0o600))
	hole, err := os.Create(from + "/data/hole")
	check(err)
	check(errors.Join(hole.Truncate(64<<20), hole.Close()))
	to := filepath.Join(t.TempDir(), "app.tar")
	check(PackFolder(t.Context(), from, to))
	info, err := os.Stat(to)
	check(err)
	if info.Mode() != 0o600 || info.Size() > 1<<20 {
		t.Errorf("the file has %v and %d bytes", info.Mode(), info.Size())
	}
	f, err := os.Open(to)
	check(err)
	defer func() { _ = f.Close() }()
	var names []string
	r := tar.NewReader(f)
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		check(err)
		names = append(names, string(h.Typeflag)+h.Name)
		if h.Name == "./data/hole" && h.Size != 64<<20 {
			t.Errorf("the hole has %d bytes", h.Size)
		}
		if h.Uname != "" && h.Uid != os.Getuid() {
			t.Errorf("%s belongs to %s", h.Name, h.Uname)
		}
	}
	if want := []string{"5./", "5./data/", "0./data/b\nc", "0./data/hole", "2./data/link", "6./data/pipe", "1./data/second"}; !slices.Equal(names, want) {
		t.Errorf("packed %q, want %q", names, want)
	}
	if err := PackFolder(t.Context(), from, to); err == nil {
		t.Error("it replaces a file")
	}
	gone := filepath.Join(t.TempDir(), "gone.tar")
	if err := PackFolder(t.Context(), from+"/none", gone); err == nil {
		t.Error("packed a missing folder")
	}
	if _, err := os.Lstat(gone); err == nil {
		t.Error("half a file is left")
	}
}
