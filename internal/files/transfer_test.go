package files

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestCopyAndCrossMoveFileWithProgressMtimeAndChecksum(t *testing.T) {
	tr, dir := tree(t)
	payload := strings.Repeat("acasa-checksum-test-", 5000)
	write(t, dir+"/src/doc.txt", payload)
	wantTime := time.Date(2025, 6, 15, 10, 30, 0, 0, time.UTC)
	must(t, os.Chtimes(dir+"/src/doc.txt", wantTime, wantTime))
	must(t, tr.MakeFolder("dst"))

	// 1. Copy preserves source, preserves mtime, reports progress, and never overwrites destination.
	var last TransferProgress
	calls := 0
	must(t, tr.Copy(t.Context(), "src/doc.txt", "dst/doc.txt", func(p TransferProgress) {
		calls++
		last = p
	}))
	if calls == 0 || last.BytesCopied != int64(len(payload)) || last.TotalBytes != int64(len(payload)) || last.FilesCopied != 1 {
		t.Fatalf("unexpected progress: calls=%d last=%+v", calls, last)
	}
	got, err := os.ReadFile(dir + "/dst/doc.txt")
	must(t, err)
	if string(got) != payload {
		t.Fatal("copied payload mismatch")
	}
	fi, err := os.Stat(dir + "/dst/doc.txt")
	must(t, err)
	if !fi.ModTime().UTC().Equal(wantTime) {
		t.Fatalf("mtime = %v, want %v", fi.ModTime().UTC(), wantTime)
	}
	if _, err := os.Stat(dir + "/src/doc.txt"); err != nil {
		t.Fatalf("Copy deleted source: %v", err)
	}
	wants(t, "copy onto existing", tr.Copy(t.Context(), "src/doc.txt", "dst/doc.txt", nil), ErrNameTaken)
	wants(t, "copy file onto itself", tr.Copy(t.Context(), "src/doc.txt", "src/doc.txt", nil), ErrNameTaken)

	// 2. CrossMove (forced through cross-disk copy+checksum+delete path) moves and deletes original.
	origForce := forceCrossCopy
	forceCrossCopy = true
	t.Cleanup(func() { forceCrossCopy = origForce })

	must(t, tr.CrossMove(t.Context(), "src/doc.txt", "dst/moved.txt", nil))
	moved, err := os.ReadFile(dir + "/dst/moved.txt")
	must(t, err)
	if string(moved) != payload {
		t.Fatal("cross-moved payload mismatch")
	}
	if _, err := os.Stat(dir + "/src/doc.txt"); !os.IsNotExist(err) {
		t.Fatalf("source still exists after CrossMove: %v", err)
	}
}

func TestCrossMoveLargeFolderSymlinksMidCopyAdditionAndAcasaGuard(t *testing.T) {
	tr, dir := tree(t)
	outside := t.TempDir()
	write(t, outside+"/keep.txt", "untouched")

	// Include >600 files to prove large batch handling works cleanly without ENOTEMPTY.
	for i := range 600 {
		write(t, fmt.Sprintf("%s/album/nested/f-%04d.txt", dir, i), "x")
	}
	must(t, os.Symlink(outside, dir+"/album/out-link"))

	origForce := forceCrossCopy
	forceCrossCopy = true
	t.Cleanup(func() { forceCrossCopy = origForce })

	var last TransferProgress
	must(t, tr.CrossMove(t.Context(), "album", "archive", func(p TransferProgress) { last = p }))
	if last.FilesCopied != 601 || last.TotalFiles != 601 || last.BytesCopied != 600 {
		t.Fatalf("folder progress got %+v", last)
	}
	if _, err := os.Stat(dir + "/album"); !os.IsNotExist(err) {
		t.Fatalf("source folder still exists: %v", err)
	}
	linkTarget, err := os.Readlink(dir + "/archive/out-link")
	must(t, err)
	if linkTarget != outside {
		t.Fatalf("link target = %q, want %q", linkTarget, outside)
	}
	outBytes, err := os.ReadFile(outside + "/keep.txt")
	must(t, err)
	if string(outBytes) != "untouched" {
		t.Fatalf("outside target modified: %q", string(outBytes))
	}

	// C2: A new file added to source directory mid-CrossMove MUST NEVER be deleted!
	write(t, dir+"/live/a.txt", "first")
	added := false
	err = tr.CrossMove(t.Context(), "live", "live-moved", func(_ TransferProgress) {
		if !added {
			added = true
			write(t, dir+"/live/arrived-late.txt", "precious-new-file")
		}
	})
	if err == nil {
		t.Fatal("expected post-commit error when new file arrived mid-CrossMove")
	}
	late, readErr := os.ReadFile(dir + "/live/arrived-late.txt")
	must(t, readErr)
	if string(late) != "precious-new-file" {
		t.Fatalf("newly arrived file lost or damaged: %q", string(late))
	}

	// C4: Source directory containing .acasa-* entry MUST be refused for CrossMove!
	write(t, dir+"/withacasa/.acasa-uploads/1000/part", "active")
	write(t, dir+"/withacasa/doc.txt", "hi")
	wants(t, "crossmove with .acasa-*", tr.CrossMove(t.Context(), "withacasa", "withacasa-dst", nil), ErrBusy)
	if _, err := os.Stat(dir + "/withacasa/.acasa-uploads/1000/part"); err != nil {
		t.Fatal(".acasa-uploads data was touched despite refusal")
	}
}

func TestTransferSafetyGuardsMidCancelReadOnlyRaceAndHTTP(t *testing.T) {
	tr, dir := tree(t)
	write(t, dir+"/dir/a.txt", strings.Repeat("z", 128*1024))
	must(t, unix.Mkfifo(dir+"/fifo", 0o644))

	// Refuses copying/moving a folder into itself.
	wants(t, "copy into itself", tr.Copy(t.Context(), "dir", "dir/sub", nil), ErrIntoItself)
	wants(t, "move into itself", tr.CrossMove(t.Context(), "dir", "dir", nil), ErrIntoItself)

	// Never blocks on or copies a FIFO.
	wants(t, "copy fifo", tr.Copy(t.Context(), "fifo", "fifo2", nil), ErrNotPossible)

	// Refuses when free space check fails.
	origReserve := freeReserve
	freeReserve = ^uint64(0) / 2
	t.Cleanup(func() { freeReserve = origReserve })
	wants(t, "disk full", tr.Copy(t.Context(), "dir/a.txt", "b.txt", nil), ErrDiskFull)
	freeReserve = origReserve

	// I2: Read-only source parent refused upfront before copying anything!
	if os.Geteuid() != 0 {
		write(t, dir+"/ro/file.txt", "ro")
		must(t, os.Chmod(dir+"/ro", 0o555))
		t.Cleanup(func() { _ = os.Chmod(dir+"/ro", 0o755) })
		origForce := forceCrossCopy
		forceCrossCopy = true
		wants(t, "crossmove from read-only parent", tr.CrossMove(t.Context(), "ro/file.txt", "moved-ro.txt", nil), ErrNotAllowed)
		forceCrossCopy = origForce
		if _, err := os.Stat(dir + "/moved-ro.txt"); !os.IsNotExist(err) {
			t.Fatal("destination created even though source parent was read-only")
		}
	}

	// Mid-copy cancellation leaves original intact, destination absent, and zero .acasa-new-* behind!
	ctx, cancel := context.WithCancel(t.Context())
	err := tr.Copy(ctx, "dir/a.txt", "canceled.txt", func(_ TransferProgress) {
		cancel()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("mid-copy cancel got %v, want context.Canceled", err)
	}
	if _, err := os.Stat(dir + "/canceled.txt"); !os.IsNotExist(err) {
		t.Fatalf("destination exists after mid-copy cancel")
	}
	entries, err := os.ReadDir(dir)
	must(t, err)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ours+"new-") || len(uploadFiles(t, dir)) != 0 {
			t.Fatalf("stranded hidden staging dir after cancel: %s", e.Name())
		}
	}

	// Concurrent copies onto the same destination name: exactly one wins!
	var wins, taken atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			err := tr.Copy(t.Context(), "dir/a.txt", "race.txt", nil)
			switch {
			case err == nil:
				wins.Add(1)
			case errors.Is(err, ErrNameTaken):
				taken.Add(1)
			default:
				t.Errorf("unexpected race error: %v", err)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 || taken.Load() != 7 {
		t.Fatalf("wins=%d taken=%d, want 1 and 7", wins.Load(), taken.Load())
	}

	// HTTP POST /files/transfer works for both copy and move.
	h := Routes(tr)
	wCopy := ask(t, h, "POST", "/files/transfer", `{"from":"dir/a.txt","to":"copied.txt","delete_source":false}`)
	if wCopy.Code != 204 {
		t.Fatalf("HTTP copy got %d %s", wCopy.Code, wCopy.Body.String())
	}
	wDup := ask(t, h, "POST", "/files/transfer", `{"from":"dir/a.txt","to":"copied.txt","delete_source":false}`)
	if wDup.Code != 409 {
		t.Fatalf("HTTP copy conflict got %d %s, want 409", wDup.Code, wDup.Body.String())
	}
	wMove := ask(t, h, "POST", "/files/transfer", `{"from":"copied.txt","to":"moved.txt","delete_source":true}`)
	if wMove.Code != 204 {
		t.Fatalf("HTTP move got %d %s", wMove.Code, wMove.Body.String())
	}
}
