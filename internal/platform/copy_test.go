package platform

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestCopyFolder(t *testing.T) {
	from, to := filepath.Join(t.TempDir(), "-from"), filepath.Join(t.TempDir(), "to")
	do := func(errs ...error) {
		t.Helper()
		for _, err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	old := time.Date(2020, 2, 3, 4, 5, 6, 0, time.UTC)
	file, second := filepath.Join(from, "file"), filepath.Join(from, "second")
	do(os.Mkdir(from, 0o700), os.WriteFile(file, []byte("x"), 0o640), os.Link(file, second),
		os.Symlink("/etc/shadow", filepath.Join(from, "link")), unix.Mkfifo(filepath.Join(from, "pipe"), 0o600),
		os.WriteFile(filepath.Join(from, "hole"), nil, 0o600), os.Truncate(filepath.Join(from, "hole"), 1<<30),
		os.Chtimes(file, old, old))
	do(CopyFolder(t.Context(), from, to))

	if got, err := os.Readlink(filepath.Join(to, "link")); err != nil || got != "/etc/shadow" {
		t.Errorf("the link is %q, %v", got, err)
	}
	a, err := os.Stat(filepath.Join(to, "file"))
	do(err)
	b, err := os.Stat(filepath.Join(to, "second"))
	do(err)
	original, err := os.Stat(file)
	do(err)
	if !os.SameFile(a, b) || os.SameFile(a, original) || a.Mode() != 0o640 || !a.ModTime().Equal(old) {
		t.Errorf("the file is %v %v, and a hard link: %v", a.Mode(), a.ModTime(), os.SameFile(a, b))
	}
	hole, err := os.Stat(filepath.Join(to, "hole"))
	do(err)
	if used := hole.Sys().(*syscall.Stat_t).Blocks * 512; hole.Size() != 1<<30 || used > 1<<20 {
		t.Errorf("the hole has %d bytes and uses %d", hole.Size(), used)
	}
	pipe, err := os.Lstat(filepath.Join(to, "pipe"))
	do(err)
	if pipe.Mode().Type() != os.ModeNamedPipe {
		t.Errorf("the pipe is %v", pipe.Mode())
	}
	if CopyFolder(t.Context(), filepath.Join(from, "nothing"), to+"2") == nil {
		t.Error("a folder that isn't there was copied")
	}
}
