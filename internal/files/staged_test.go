package files

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// album is three files of three megabytes, so that a copy has a middle.
func album(t *testing.T, dir string) {
	t.Helper()
	for _, name := range []string{"1", "2", "3"} {
		write(t, dir+"/album/"+name, strings.Repeat(name, 3<<20))
	}
}

func wholeAlbum(t *testing.T, dir string) {
	t.Helper()
	for _, name := range []string{"1", "2", "3"} {
		reads(t, dir+"/"+name, strings.Repeat(name, 3<<20))
	}
}

// A worker that is killed leaves a copy behind. The next one finds and removes it.
func TestACopyThatWasCutOffIsRemoved(t *testing.T) {
	between(t)
	tr, dir := tree(t)
	album(t, dir)
	must(t, os.Mkdir(dir+"/target", 0o755))
	// The disk as it is in the middle, which is what a kill leaves.
	after := t.TempDir()
	once := sync.OnceFunc(func() { must(t, os.CopyFS(after, os.DirFS(dir))) })
	must(t, tr.CrossMove(t.Context(), "album", "target/album", func(p TransferProgress) {
		if p.FilesCopied == 2 {
			once()
		}
	}))
	wholeAlbum(t, dir+"/target/album")
	if left := uploadFiles(t, dir); len(left) != 0 {
		t.Errorf("a whole move leaves %q", left)
	}

	must(t, os.Chmod(after+"/"+uploadsDirName, 0o700))
	if left := uploadFiles(t, after); len(left) != 2 {
		t.Fatalf("after the kill: %q", left)
	}
	next, err := Open(after)
	must(t, err)
	t.Cleanup(func() { _ = next.Close() })
	must(t, os.Chmod(uploadFiles(t, after)[0]+"/..", 0o700))
	must(t, next.Tidy(t.Context()))
	if left := uploadFiles(t, after); len(left) != 0 {
		t.Errorf("still there: %q", left)
	}
	wholeAlbum(t, after+"/album")
	must(t, next.CrossMove(t.Context(), "album", "target/album", nil))
	wholeAlbum(t, after+"/target/album")
}

// Whoever cleans up while a copy still runs must not take parts of it. The source would be deleted.
func TestTidyLeavesARunningCopyAlone(t *testing.T) {
	between(t)
	tr, dir := tree(t)
	album(t, dir)
	other, err := Open(dir) // another worker
	must(t, err)
	t.Cleanup(func() { _ = other.Close() })
	must(t, tr.CrossMove(t.Context(), "album", "moved", func(TransferProgress) {
		must(t, errors.Join(tr.Tidy(t.Context()), other.Tidy(t.Context())))
	}))
	wholeAlbum(t, dir+"/moved")
}

func TestAStopEndsACopyCleanly(t *testing.T) {
	between(t)
	tr, dir := tree(t)
	album(t, dir)
	middle, done := make(chan struct{}), make(chan error, 1)
	once := sync.OnceFunc(func() { close(middle); time.Sleep(20 * time.Millisecond) })
	go func() {
		done <- tr.CrossMove(t.Context(), "album", "moved", func(p TransferProgress) {
			if p.FilesCopied == 1 {
				once()
			}
		})
	}()
	<-middle
	must(t, tr.Close())
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("the copy ended with %v", err)
		}
	default:
		t.Error("the worker stopped before the copy did")
	}
	if left := uploadFiles(t, dir); len(left) != 0 {
		t.Errorf("left: %q", left)
	}
	wholeAlbum(t, dir+"/album")
	if _, err := os.Lstat(dir + "/moved"); err == nil {
		t.Error("half of it was put into place")
	}
	if err := tr.Copy(t.Context(), "album", "again", nil); err == nil {
		t.Error("a copy starts after the end")
	}
}

func TestACopyWithoutADescription(t *testing.T) {
	tr, dir := tree(t)
	must(t, os.Mkdir(dir+"/a", 0o755))
	must(t, tr.Copy(t.Context(), "a", "b", nil)) // makes the folders
	lost := dir + "/" + uploadsDirName + "/" + strconv.Itoa(os.Geteuid()) + "/LOSTCOPY.copy"
	write(t, lost+"/film", "x")
	year := time.Now().Add(-365 * 24 * time.Hour)
	must(t, os.Chtimes(lost, year, year))
	must(t, tr.Tidy(t.Context()))
	reads(t, lost+"/film", "x") // the date is that of the source, so it may still be going on
	lostAfter = 0
	t.Cleanup(func() { lostAfter = uploadRetention })
	must(t, tr.Tidy(t.Context()))
	if left := uploadFiles(t, dir); len(left) != 0 {
		t.Errorf("left: %q", left)
	}
}
