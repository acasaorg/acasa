package files

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestMoveNoReplace20ConcurrentWriters(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })

	const workers = 20
	for i := range workers {
		name := "src-" + strconv.Itoa(i)
		if err := root.WriteFile(name, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var (
		wg     sync.WaitGroup
		wins   atomic.Int32
		exists atomic.Int32
	)
	start := make(chan struct{})
	for i := range workers {
		wg.Go(func() {
			<-start
			err := MoveNoReplace(root, ".", "src-"+strconv.Itoa(i), root, ".", "winner.txt")
			switch {
			case err == nil:
				wins.Add(1)
			case errors.Is(err, ErrExists):
				exists.Add(1)
			default:
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
	close(start)
	wg.Wait()

	if wins.Load() != 1 || exists.Load() != workers-1 {
		t.Fatalf("wins=%d exists=%d, want 1 and %d", wins.Load(), exists.Load(), workers-1)
	}
}

func TestCopyVerifyMoveProtectsExistingInheritsModeAndHandlesFIFO(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	dstDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dstDir, "shared"), 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dstDir, "shared"), 0o770); err != nil {
		t.Fatal(err)
	}
	srcRoot, err := os.OpenRoot(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srcRoot.Close() })
	dstRoot, err := os.OpenRoot(dstDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dstRoot.Close() })

	payload := bytes.Repeat([]byte("acasa-checksum-test-"), 8192)
	if err := srcRoot.WriteFile("video.bin", payload, 0o600); err != nil {
		t.Fatal(err)
	}

	// Refuses FIFO without hanging.
	fifoPath := filepath.Join(srcDir, "pipe")
	if err := unix.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CopyVerifyMove(t.Context(), srcRoot, "pipe", dstRoot, "pipe-out", nil); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("FIFO CopyVerifyMove: err = %v, want ErrNotRegular", err)
	}

	// When destination exists, CopyVerifyMove must fail fast with ErrExists and keep source intact.
	if err := dstRoot.WriteFile("existing.bin", []byte("keep-me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CopyVerifyMove(t.Context(), srcRoot, "video.bin", dstRoot, "existing.bin", nil); !errors.Is(err, ErrExists) {
		t.Fatalf("existing dst: err = %v, want ErrExists", err)
	}
	if got, err := dstRoot.ReadFile("existing.bin"); err != nil || string(got) != "keep-me" {
		t.Fatalf("existing destination was modified: %q, %v", got, err)
	}
	if _, err := srcRoot.Stat("video.bin"); err != nil {
		t.Fatalf("source should still exist after refused move: %v", err)
	}

	// Moving to a fresh name reports progress, inherits destination folder perms, matches bytes, and removes source.
	var lastCopied, lastTotal int64
	err = CopyVerifyMove(t.Context(), srcRoot, "video.bin", dstRoot, "shared/moved.bin", func(copied, total int64) {
		lastCopied, lastTotal = copied, total
	})
	if err != nil {
		t.Fatalf("CopyVerifyMove: %v", err)
	}
	if lastCopied != int64(len(payload)) || lastTotal != int64(len(payload)) {
		t.Errorf("progress = %d/%d, want %d", lastCopied, lastTotal, len(payload))
	}
	if got, err := dstRoot.ReadFile("shared/moved.bin"); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("moved payload mismatch: len=%d err=%v", len(got), err)
	}
	st, err := dstRoot.Stat("shared/moved.bin")
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm()&0o060 != 0o060 {
		t.Errorf("CopyVerifyMove into 0770 folder should inherit group rw, got %#o", st.Mode().Perm())
	}
	if _, err := srcRoot.Stat("video.bin"); !os.IsNotExist(err) {
		t.Errorf("source should be removed after verified move: %v", err)
	}
}

func TestOpenStagingDirZeroTrust(t *testing.T) {
	t.Parallel()

	uid := os.Getuid()
	policy := StagingPolicy{ParentOwnerUID: uid, UserUID: uid}

	t.Run("valid staging chain succeeds", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		setupStaging(t, dir, uid)
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		f, err := OpenStagingDir(root, policy)
		if err != nil {
			t.Fatalf("OpenStagingDir: %v", err)
		}
		_ = f.Close()
	})

	t.Run("symlink parent refused", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		other := t.TempDir()
		if err := os.Symlink(other, filepath.Join(dir, stagingParentDir)); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		if _, err := OpenStagingDir(root, policy); !errors.Is(err, ErrStagingUntrusted) {
			t.Fatalf("err = %v, want ErrStagingUntrusted", err)
		}
	})

	t.Run("symlink user staging dir refused", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		parent := filepath.Join(dir, stagingParentDir)
		if err := os.MkdirAll(parent, 0o755); err != nil {
			t.Fatal(err)
		}
		other := t.TempDir()
		if err := os.Chmod(other, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(other, filepath.Join(parent, strconv.Itoa(uid))); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		if _, err := OpenStagingDir(root, policy); !errors.Is(err, ErrStagingUntrusted) {
			t.Fatalf("err = %v, want ErrStagingUntrusted", err)
		}
	})

	t.Run("non-0700 or setgid user staging dir or wrong owner refused", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		setupStaging(t, dir, uid)
		userDir := filepath.Join(dir, stagingParentDir, strconv.Itoa(uid))
		if err := os.Chmod(userDir, 0o755); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		if _, err := OpenStagingDir(root, policy); !errors.Is(err, ErrStagingUntrusted) {
			t.Fatalf("mode 0755: err = %v, want ErrStagingUntrusted", err)
		}
		if err := os.Chmod(userDir, os.ModeSetgid|0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenStagingDir(root, policy); !errors.Is(err, ErrStagingUntrusted) {
			t.Fatalf("setgid 02700: err = %v, want ErrStagingUntrusted", err)
		}
		if err := os.Chmod(userDir, 0o700); err != nil {
			t.Fatal(err)
		}
		wrongOwner := StagingPolicy{ParentOwnerUID: uid + 1, UserUID: uid}
		if _, err := OpenStagingDir(root, wrongOwner); !errors.Is(err, ErrStagingUntrusted) {
			t.Fatalf("wrong parent owner: err = %v, want ErrStagingUntrusted", err)
		}
	})
}

func TestUploadManagerResumeConflictsSizeAndEnospc(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	metaDir := filepath.Join(t.TempDir(), "uploads-meta")
	uid := os.Getuid()
	setupStaging(t, dir, uid)
	sharedDir := filepath.Join(dir, "shared")
	if err := os.MkdirAll(sharedDir, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sharedDir, 0o770); err != nil {
		t.Fatal(err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })

	policy := StagingPolicy{ParentOwnerUID: uid, UserUID: uid}
	mgr, err := NewUploadManager(root, metaDir, policy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	// 1. Client-invented upload IDs and internal-dir destinations are refused.
	if _, err := mgr.Get("../evil"); !errors.Is(err, ErrUploadNotFound) {
		t.Fatalf("invented ID: err = %v, want ErrUploadNotFound", err)
	}
	if _, err := mgr.Create(stagingParentDir+"/x.txt", 1); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("upload into staging dir: err = %v, want ErrInvalidPath", err)
	}
	if _, err := mgr.Create(trashParentDir+"/x.txt", 1); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("upload into trash dir: err = %v, want ErrInvalidPath", err)
	}

	// 2. Two-part resumable upload across manager restart + shared-folder mode inheritance.
	part1 := "hello from phone "
	part2 := "after reconnect!"
	info, err := mgr.Create("shared/note.txt", int64(len(part1)+len(part2)))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if off, err := mgr.WriteChunk(t.Context(), info.ID, 0, strings.NewReader(part1)); err != nil || off != int64(len(part1)) {
		t.Fatalf("WriteChunk part1: off=%d err=%v", off, err)
	}
	// Finishing with missing bytes must be refused EVEN for ConflictKeepBoth.
	if _, err := mgr.Finish(t.Context(), info.ID, ConflictKeepBoth); !errors.Is(err, ErrSizeMismatch) {
		t.Fatalf("early Finish(KeepBoth): err = %v, want ErrSizeMismatch", err)
	}

	// Simulate worker stop + restart with a fresh UploadManager.
	_ = mgr.Close()
	mgr2, err := NewUploadManager(root, metaDir, policy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr2.Close() })

	gotInfo, err := mgr2.Get(info.ID)
	if err != nil || gotInfo.Offset != int64(len(part1)) {
		t.Fatalf("Get after restart: %+v, %v", gotInfo, err)
	}
	if off, err := mgr2.WriteChunk(t.Context(), info.ID, gotInfo.Offset, strings.NewReader(part2)); err != nil || off != int64(len(part1)+len(part2)) {
		t.Fatalf("WriteChunk part2: off=%d err=%v", off, err)
	}
	finalRel, err := mgr2.Finish(t.Context(), info.ID, ConflictFail)
	if err != nil || finalRel != "shared/note.txt" {
		t.Fatalf("Finish: rel=%q err=%v", finalRel, err)
	}
	gotBytes, err := root.ReadFile("shared/note.txt")
	if err != nil || string(gotBytes) != part1+part2 {
		t.Fatalf("uploaded content = %q, %v", gotBytes, err)
	}
	st, err := root.Stat("shared/note.txt")
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm()&0o060 != 0o060 {
		t.Errorf("uploaded file in 0770 folder should inherit group rw, got %#o", st.Mode().Perm())
	}

	// 3. Conflict handling: ConflictFail keeps original, ConflictKeepBoth renames cleanly (including dotfiles).
	info2, err := mgr2.Create("shared/note.txt", 4)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr2.WriteChunk(t.Context(), info2.ID, 0, strings.NewReader("new2")); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr2.Finish(t.Context(), info2.ID, ConflictFail); !errors.Is(err, ErrExists) {
		t.Fatalf("ConflictFail: err = %v, want ErrExists", err)
	}
	keptRel, err := mgr2.Finish(t.Context(), info2.ID, ConflictKeepBoth)
	if err != nil || keptRel != "shared/note (1).txt" {
		t.Fatalf("ConflictKeepBoth: rel=%q err=%v", keptRel, err)
	}
	if got := keepBothCandidate(".bashrc", "", 1); got != ".bashrc (1)" {
		t.Errorf("dotfile keepBoth = %q, want .bashrc (1)", got)
	}
	if stem, ext := splitStemAndExt(".bashrc"); stem != ".bashrc" || ext != "" {
		t.Errorf("splitStemAndExt(.bashrc) = %q, %q", stem, ext)
	}

	// 4. Free-space guard refuses upload when disk does not have enough room.
	mgr2.freeBytes = func(int) (uint64, error) { return 1024, nil }
	if _, err := mgr2.Create("shared/huge.bin", 10<<20); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("low space Create: err = %v, want ErrNoSpace", err)
	}
	mgr2.freeBytes = statfsFreeBytesFD

	// 5. Writer locker cancels a stalled old writer when a new connection resumes,
	//    and respects ctx cancellation if waiting for lock.
	info3, err := mgr2.Create("shared/race.bin", 8)
	if err != nil {
		t.Fatal(err)
	}
	firstStarted := make(chan struct{})
	firstDone := make(chan error, 1)
	go func() {
		_, werr := mgr2.WriteChunk(t.Context(), info3.ID, 0, blockingReader{onRead: func() { close(firstStarted) }})
		firstDone <- werr
	}()
	<-firstStarted
	if _, err := mgr2.WriteChunk(t.Context(), info3.ID, 0, strings.NewReader("12345678")); err != nil {
		t.Fatalf("second writer failed: %v", err)
	}
	if firstErr := <-firstDone; !errors.Is(firstErr, context.Canceled) {
		t.Errorf("old writer should have been canceled, got %v", firstErr)
	}
	// Verify per-upload lock map entry is cleaned up when idle.
	mgr2.mu.Lock()
	lockCount := len(mgr2.locks)
	mgr2.mu.Unlock()
	if lockCount != 0 {
		t.Errorf("locks map leaked %d entries", lockCount)
	}
}

type blockingReader struct{ onRead func() }

func (b blockingReader) Read([]byte) (int, error) {
	if b.onRead != nil {
		b.onRead()
	}
	time.Sleep(50 * time.Millisecond)
	return 0, io.EOF
}

func TestStoreBrowseSearchDownloadSymlinkEscapeInternalDirsAndTrashSecurity(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(dir, "escape.txt")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(dir, "named.pipe"), 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// Symlink escape, .. traversal, FIFO download, and internal directories must all be refused.
	if _, _, err := store.OpenDownload("escape.txt"); err == nil {
		t.Error("expected symlink escape to be refused by os.Root")
	}
	if _, _, err := store.OpenDownload("../secret.txt"); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("traversal err = %v, want ErrInvalidPath", err)
	}
	if _, _, err := store.OpenDownload("named.pipe"); !errors.Is(err, ErrNotRegular) {
		t.Errorf("FIFO OpenDownload err = %v, want ErrNotRegular", err)
	}
	if _, err := store.List(stagingParentDir); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("List(.acasa-uploads) err = %v, want ErrInvalidPath", err)
	}
	if _, err := store.List(trashParentDir + "/1000"); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("List(.acasa-trash/1000) err = %v, want ErrInvalidPath", err)
	}
	if err := store.Mkdir(trashParentDir + "/evil"); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("Mkdir(.acasa-trash/evil) err = %v, want ErrInvalidPath", err)
	}

	// Mkdir, write, list, search, download.
	if err := store.Mkdir("Photos"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if err := store.Root().WriteFile("Photos/beach.jpg", []byte("0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := store.List(".")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) == 0 || entries[0].Name != "Photos" || !entries[0].IsDir {
		t.Errorf("unexpected root list: %+v", entries)
	}
	found, err := store.Search(t.Context(), "BEACH", 10)
	if err != nil || len(found) != 1 || found[0].Path != "Photos/beach.jpg" {
		t.Errorf("Search = %+v, %v", found, err)
	}

	// Trash, list trash, restore (with conflict protection), and 30-day expiry purge.
	baseNow := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return baseNow }

	trashed, err := store.Trash("Photos/beach.jpg")
	if err != nil {
		t.Fatalf("Trash: %v", err)
	}
	// Internal .acasa-trash directory must stay hidden from List(".").
	rootAfterTrash, err := store.List(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range rootAfterTrash {
		if e.Name == trashParentDir || e.Name == stagingParentDir {
			t.Errorf("internal folder %q leaked into List", e.Name)
		}
	}

	// Inject a malicious sidecar attempting ../../Photos deletion via PurgeExpired.
	userTrashDir := filepath.Join(dir, trashParentDir, strconv.Itoa(os.Getuid()))
	maliciousMeta, _ := json.Marshal(TrashEntry{
		ID:           "../../Photos",
		Name:         "Photos",
		OriginalPath: "Photos",
		DeletedAt:    baseNow.Add(-60 * 24 * time.Hour),
	})
	if err := os.WriteFile(filepath.Join(userTrashDir, "0123456789abcdef01234567.json"), maliciousMeta, 0o600); err != nil {
		t.Fatal(err)
	}
	// Also inject a sidecar attempting Restore into .acasa-uploads.
	evilRestoreID := "fedcba9876543210fedcba98"
	evilRestoreMeta, _ := json.Marshal(TrashEntry{
		ID:           evilRestoreID,
		Name:         "pwn",
		OriginalPath: stagingParentDir + "/pwn",
		DeletedAt:    baseNow,
	})
	if err := os.WriteFile(filepath.Join(userTrashDir, evilRestoreID+".json"), evilRestoreMeta, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userTrashDir, evilRestoreID), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Restore(evilRestoreID); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("Restore into internal dir: err = %v, want ErrInvalidPath", err)
	}
	// Clean up evil restore fixture so trash list has only the valid entry.
	_ = os.Remove(filepath.Join(userTrashDir, evilRestoreID+".json"))
	_ = os.Remove(filepath.Join(userTrashDir, evilRestoreID))

	trashList, err := store.ListTrash()
	if err != nil || len(trashList) != 1 || trashList[0].ID != trashed.ID {
		t.Fatalf("ListTrash = %+v, %v", trashList, err)
	}

	// Put another file in the original spot -> Restore must refuse to overwrite!
	if err := store.Root().WriteFile("Photos/beach.jpg", []byte("new-file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Restore(trashed.ID); !errors.Is(err, ErrExists) {
		t.Fatalf("Restore onto existing file: err = %v, want ErrExists", err)
	}
	if err := store.Root().Remove("Photos/beach.jpg"); err != nil {
		t.Fatal(err)
	}
	restoredPath, err := store.Restore(trashed.ID)
	if err != nil || restoredPath != "Photos/beach.jpg" {
		t.Fatalf("Restore: path=%q err=%v", restoredPath, err)
	}

	// Trash again and verify 30-day purge removes expired items only and NEVER deletes Photos via malicious JSON.
	if _, err := store.Trash("Photos/beach.jpg"); err != nil {
		t.Fatal(err)
	}
	if purged, err := store.PurgeExpired(baseNow.Add(29 * 24 * time.Hour)); err != nil || purged != 0 {
		t.Fatalf("PurgeExpired at 29d: purged=%d err=%v", purged, err)
	}
	if purged, err := store.PurgeExpired(baseNow.Add(31 * 24 * time.Hour)); err != nil || purged != 1 {
		t.Fatalf("PurgeExpired at 31d: purged=%d err=%v", purged, err)
	}
	if _, err := store.Root().Stat("Photos"); err != nil {
		t.Fatalf("Photos directory was unexpectedly deleted by malicious trash JSON: %v", err)
	}
	if remaining, err := store.ListTrash(); err != nil || len(remaining) != 0 {
		t.Errorf("expected empty trash after purge, got %+v, %v", remaining, err)
	}

	// Tampered trash dir mode (0755 instead of 0700) must be refused.
	if err := os.Chmod(userTrashDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ListTrash(); !errors.Is(err, ErrStagingUntrusted) {
		t.Errorf("mode 0755 trash dir: err = %v, want ErrStagingUntrusted", err)
	}
}

func setupStaging(t *testing.T, rootDir string, uid int) {
	t.Helper()
	parent := filepath.Join(rootDir, stagingParentDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	userDir := filepath.Join(parent, strconv.Itoa(uid))
	if err := os.MkdirAll(userDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(userDir, 0o700); err != nil {
		t.Fatal(err)
	}
}
