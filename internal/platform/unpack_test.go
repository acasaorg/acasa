package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestUnpackFolder(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	from, to := t.TempDir(), t.TempDir()
	check(os.Mkdir(from+"/data", 0o750))
	check(os.WriteFile(from+"/data/b\nc", []byte("text"), 0o640))
	check(os.Link(from+"/data/b\nc", from+"/data/second"))
	check(os.Symlink("/etc/passwd", from+"/data/link"))
	hole, err := os.Create(from + "/data/hole")
	check(err)
	check(errors.Join(hole.Truncate(64<<20), hole.Close()))
	packed := filepath.Join(t.TempDir(), "app.tar")
	check(PackFolder(t.Context(), from, packed))
	f, err := os.Open(packed)
	check(err)
	defer func() { _ = f.Close() }()
	check(UnpackFolder(t.Context(), f, to))
	check(SyncDisk(to))

	if text, err := os.ReadFile(to + "/data/second"); err != nil || string(text) != "text" {
		t.Errorf("got %q, %v", text, err)
	}
	if link, err := os.Readlink(to + "/data/link"); err != nil || link != "/etc/passwd" {
		t.Errorf("the link leads to %q, %v", link, err)
	}
	var one, two, empty syscall.Stat_t
	check(errors.Join(syscall.Lstat(to+"/data/b\nc", &one), syscall.Lstat(to+"/data/second", &two), syscall.Lstat(to+"/data/hole", &empty)))
	if one.Ino != two.Ino || one.Mode&0o7777 != 0o640 {
		t.Errorf("one file became two, or has other rights: %o", one.Mode)
	}
	if empty.Size != 64<<20 || empty.Blocks > 1<<10 {
		t.Errorf("the hole has %d bytes in %d blocks", empty.Size, empty.Blocks)
	}

	if err := UnpackFolder(t.Context(), strings.NewReader("no tar file, but long enough to look at"), to); err == nil {
		t.Error("it unpacks anything")
	}
	stopped, stop := context.WithCancel(t.Context())
	stop()
	if err := UnpackFolder(stopped, strings.NewReader(""), to); !errors.Is(err, context.Canceled) {
		t.Errorf("stopped: %v", err)
	}
	if err := UnpackFolder(t.Context(), strings.NewReader(""), to+":/x"); err == nil {
		t.Error("it takes a path that systemd reads as two")
	}
}
