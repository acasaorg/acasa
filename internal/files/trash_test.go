package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestTrashListRestoreAndNoOverwrite(t *testing.T) {
	tr, dir := tree(t)
	write(t, dir+"/docs/report.txt", "quarterly")

	item, err := tr.Trash(t.Context(), "docs/report.txt")
	must(t, err)
	if item.ID == "" || item.OriginalPath != "docs/report.txt" || item.Name != "report.txt" || item.Kind != File || item.Size != 9 {
		t.Fatalf("unexpected trash item: %+v", item)
	}
	if item.ExpiresAt.Sub(item.TrashedAt) != TrashRetention {
		t.Fatalf("retention = %v, want %v", item.ExpiresAt.Sub(item.TrashedAt), TrashRetention)
	}
	if _, err := os.Stat(dir + "/docs/report.txt"); !os.IsNotExist(err) {
		t.Fatalf("original file still present: %v", err)
	}

	// Regular List must hide .acasa-trash completely.
	entries, _, err := tr.List(t.Context(), "")
	must(t, err)
	for _, e := range entries {
		if e.Name == trashDirName {
			t.Fatal("List exposed .acasa-trash")
		}
	}

	// ListTrash sees the trashed item with more=false.
	trashed, more, err := tr.ListTrash(t.Context(), "")
	must(t, err)
	if more || len(trashed) != 1 || trashed[0].ID != item.ID || trashed[0].OriginalPath != "docs/report.txt" {
		t.Fatalf("ListTrash got %+v more=%t", trashed, more)
	}

	// Restore MUST NEVER overwrite a new file created at the original path!
	write(t, dir+"/docs/report.txt", "new-version")
	wants(t, "restore onto existing", tr.Restore(t.Context(), item.Subvolume, item.ID, "", false), ErrNameTaken)
	raw, err := os.ReadFile(dir + "/docs/report.txt")
	must(t, err)
	if string(raw) != "new-version" {
		t.Fatalf("existing file overwritten: %q", string(raw))
	}

	// Restore to an alternate name ("keep both") succeeds cleanly and removes trash metadata.
	must(t, tr.Restore(t.Context(), item.Subvolume, item.ID, "docs/report (restored).txt", false))
	restored, err := os.ReadFile(dir + "/docs/report (restored).txt")
	must(t, err)
	if string(restored) != "quarterly" {
		t.Fatalf("restored content = %q", string(restored))
	}
	trashed, _, err = tr.ListTrash(t.Context(), "")
	must(t, err)
	if len(trashed) != 0 {
		t.Fatalf("expected empty trash after restore, got %+v", trashed)
	}
}

func TestTrashRestoreSymlinkRedirectionParentMissingAndControlChars(t *testing.T) {
	tr, dir := tree(t)

	// 1. C6: Parent replaced with a symlink to another folder MUST be refused!
	write(t, dir+"/sub/private.txt", "secret")
	must(t, os.Mkdir(dir+"/public", 0o755))
	item, err := tr.Trash(t.Context(), "sub/private.txt")
	must(t, err)
	must(t, os.Remove(dir+"/sub"))
	must(t, os.Symlink("public", dir+"/sub"))
	wants(t, "restore into symlinked parent", tr.Restore(t.Context(), item.Subvolume, item.ID, "", false), ErrOutside)
	if _, err := os.Stat(dir + "/public/private.txt"); !os.IsNotExist(err) {
		t.Fatal("file silently restored through symlink into public/")
	}

	// 2. I8: Deleted parent folder returns distinct ErrParentNotFound.
	must(t, os.Remove(dir+"/sub"))
	wants(t, "restore with missing parent", tr.Restore(t.Context(), item.Subvolume, item.ID, "", false), ErrParentNotFound)

	// 3. I5: Existing file with control character in original name can be trashed & restored!
	ctrlName := "Icon\r"
	write(t, dir+"/"+ctrlName, "mac")
	ctrlItem, err := tr.Trash(t.Context(), ctrlName)
	must(t, err)
	must(t, tr.Restore(t.Context(), ctrlItem.Subvolume, ctrlItem.ID, "", false))
	raw, err := os.ReadFile(dir + "/" + ctrlName)
	must(t, err)
	if string(raw) != "mac" {
		t.Fatalf("restored control-char file = %q", string(raw))
	}

	// 4. Direct symlink trashing & restoring moves the symlink itself without touching target.
	outside := t.TempDir()
	write(t, outside+"/keep.txt", "safe")
	must(t, os.Symlink(outside+"/keep.txt", dir+"/mylink"))
	linkItem, err := tr.Trash(t.Context(), "mylink")
	must(t, err)
	must(t, tr.Restore(t.Context(), linkItem.Subvolume, linkItem.ID, "", false))
	target, err := os.Readlink(dir + "/mylink")
	must(t, err)
	if target != outside+"/keep.txt" {
		t.Fatalf("restored symlink target = %q", target)
	}
}

func TestTrashSecurityRefusesSymlinkPermSetgidAndBadIDs(t *testing.T) {
	// 1. Swapped .acasa-trash symlink MUST be refused.
	tr1, dir1 := tree(t)
	outside := t.TempDir()
	write(t, dir1+"/secret.txt", "abc")
	must(t, os.Symlink(outside, dir1+"/"+trashDirName))
	wants(t, "symlink .acasa-trash", func() error { _, err := tr1.Trash(t.Context(), "secret.txt"); return err }(), ErrNotPossible)
	if _, err := os.Stat(dir1 + "/secret.txt"); err != nil {
		t.Fatalf("file moved despite symlinked trash: %v", err)
	}

	// 2. Group/world-accessible .acasa-trash/<uid> MUST be refused.
	tr2, dir2 := tree(t)
	write(t, dir2+"/secret.txt", "abc")
	uidDir := filepath.Join(dir2, trashDirName, strconv.Itoa(os.Geteuid()))
	must(t, os.MkdirAll(uidDir, 0o755))
	must(t, os.Chmod(uidDir, 0o755))
	wants(t, "non-0700 uid trash dir", func() error { _, err := tr2.Trash(t.Context(), "secret.txt"); return err }(), ErrNotPossible)

	// 3. Setgid on .acasa-trash parent MUST be refused.
	trSetgid, dirSetgid := tree(t)
	write(t, dirSetgid+"/secret.txt", "abc")
	must(t, os.Mkdir(filepath.Join(dirSetgid, trashDirName), 0o700))
	must(t, os.Chmod(filepath.Join(dirSetgid, trashDirName), 0o700|os.ModeSetgid))
	wants(t, "setgid .acasa-trash", func() error { _, err := trSetgid.Trash(t.Context(), "secret.txt"); return err }(), ErrNotPossible)

	// 4. Symlinked .acasa-trash/<uid> MUST be refused.
	tr3, dir3 := tree(t)
	write(t, dir3+"/secret.txt", "abc")
	must(t, os.Mkdir(filepath.Join(dir3, trashDirName), 0o700))
	must(t, os.Symlink(outside, filepath.Join(dir3, trashDirName, strconv.Itoa(os.Geteuid()))))
	wants(t, "symlink uid trash dir", func() error { _, err := tr3.Trash(t.Context(), "secret.txt"); return err }(), ErrNotPossible)

	// 5. Cannot trash .acasa-* paths, root ".", traversal paths, or U+FFFD subvols.
	tr4, _ := tree(t)
	for _, bad := range []string{"", ".", "../x", ".acasa-trash", "a/.acasa-uploads/x"} {
		wants(t, "trash "+bad, func() error { _, err := tr4.Trash(t.Context(), bad); return err }(), ErrBadName)
	}
	for _, badID := range []string{"", "..", "../etc", "abc", "lower12345", "A/B1234567"} {
		wants(t, "restore bad id "+badID, tr4.Restore(t.Context(), "", badID, "", false), ErrBadName)
		wants(t, "delete bad id "+badID, tr4.DeleteTrash(t.Context(), "", badID), ErrBadName)
	}
	// I6: U+FFFD in subvolume path rejected.
	wants(t, "list trash U+FFFD", func() error { _, _, err := tr4.ListTrash(t.Context(), "bad\ufffd"); return err }(), ErrBadName)
	wants(t, "purge trash U+FFFD", func() error { _, err := tr4.PurgeExpiredTrash(t.Context(), "bad\ufffd", time.Now()); return err }(), ErrBadName)
}

func TestDeleteTrashFolder0000LargeBatchFIFOAndNeverFollowsSymlinks(t *testing.T) {
	tr, dir := tree(t)
	outside := t.TempDir()
	write(t, outside+"/keep.txt", "precious")

	write(t, dir+"/album/ro500/photo.jpg", "img")
	write(t, dir+"/album/zero000/hidden.txt", "hidden")
	must(t, unix.Mkfifo(dir+"/album/pipe", 0o644))
	must(t, os.Symlink(outside, dir+"/album/escape-link"))
	// Create >1,100 files in album/many to prove C2 (Reopen between ReadDir batches, zero ENOTEMPTY!).
	for i := range 1100 {
		write(t, fmt.Sprintf("%s/album/many/f-%04d.txt", dir, i), "x")
	}

	must(t, os.Chmod(dir+"/album/ro500", 0o500))
	must(t, os.Chmod(dir+"/album/zero000", 0o000))
	t.Cleanup(func() {
		_ = os.Chmod(dir+"/album/ro500", 0o700)
		_ = os.Chmod(dir+"/album/zero000", 0o700)
	})

	item, err := tr.Trash(t.Context(), "album")
	must(t, err)
	if item.Kind != Folder {
		t.Fatalf("kind = %q, want folder", item.Kind)
	}

	must(t, tr.DeleteTrash(t.Context(), item.Subvolume, item.ID))

	// Outside target of symlink inside trashed folder MUST remain completely untouched!
	raw, err := os.ReadFile(outside + "/keep.txt")
	must(t, err)
	if string(raw) != "precious" {
		t.Fatalf("outside symlink target was modified: %q", string(raw))
	}
	trashed, _, err := tr.ListTrash(t.Context(), "")
	must(t, err)
	if len(trashed) != 0 {
		t.Fatalf("trash not empty after delete: %+v", trashed)
	}
	wants(t, "delete again", tr.DeleteTrash(t.Context(), item.Subvolume, item.ID), ErrNotFound)
}

func TestPurgeExpiredTrashCorruptMetaOrphansAndHTTP(t *testing.T) {
	tr, dir := tree(t)
	h := Routes(tr)

	write(t, dir+"/old.txt", "old")
	write(t, dir+"/fresh.txt", "fresh")
	write(t, dir+"/corrupt.txt", "keepme")

	// Trash via HTTP POST /files/trash.
	w1 := ask(t, h, "POST", "/files/trash", `{"path":"old.txt"}`)
	if w1.Code != 200 {
		t.Fatalf("POST /files/trash old.txt: %d %s", w1.Code, w1.Body.String())
	}
	var itOld trashItemJSON
	must(t, json.Unmarshal(w1.Body.Bytes(), &itOld))

	w2 := ask(t, h, "POST", "/files/trash", `{"path":"fresh.txt"}`)
	if w2.Code != 200 {
		t.Fatalf("POST /files/trash fresh.txt: %d %s", w2.Code, w2.Body.String())
	}
	var itFresh trashItemJSON
	must(t, json.Unmarshal(w2.Body.Bytes(), &itFresh))

	itCorrupt, err := tr.Trash(t.Context(), "corrupt.txt")
	must(t, err)

	// I9: Corrupt metadata (zero ExpiresMs) MUST NOT be purged!
	uidDir := filepath.Join(dir, trashDirName, strconv.Itoa(os.Geteuid()))
	corruptRaw, _ := json.Marshal(trashMeta{ID: itCorrupt.ID, OriginalPath: "corrupt.txt", Name: "corrupt.txt", Kind: File, TrashedMs: 0, ExpiresMs: 0})
	must(t, os.WriteFile(filepath.Join(uidDir, itCorrupt.ID+".json"), corruptRaw, 0o600))

	// A description without an item gets cleaned up by Purge.
	orphanPath := filepath.Join(uidDir, "ORPHANID1234567890.json")
	must(t, os.WriteFile(orphanPath, []byte(`{}`), 0o600))

	// GET /files/trash lists valid items (excludes corrupt metadata).
	wList := ask(t, h, "GET", "/files/trash?path=", "")
	if wList.Code != 200 {
		t.Fatalf("GET /files/trash: %d %s", wList.Code, wList.Body.String())
	}
	var listed struct {
		Items []trashItemJSON `json:"items"`
		More  bool            `json:"more"`
	}
	must(t, json.Unmarshal(wList.Body.Bytes(), &listed))
	if len(listed.Items) != 2 || listed.More {
		t.Fatalf("expected 2 valid trashed items, got %+v", listed)
	}

	// Purged every day, old.txt goes after 30 days. fresh.txt came in later, as far as its description says.
	day := time.UnixMilli(itOld.TrashedMs)
	freshRaw, err := json.Marshal(trashMeta{
		ID: itFresh.ID, OriginalPath: "fresh.txt", Name: "fresh.txt", Kind: File, Size: 5,
		TrashedMs: day.Add(5 * 24 * time.Hour).UnixMilli(), ExpiresMs: day.Add(35 * 24 * time.Hour).UnixMilli(),
	})
	must(t, err)
	must(t, os.WriteFile(filepath.Join(uidDir, itFresh.ID+".json"), freshRaw, 0o600))
	for n := range 33 {
		removed, err := tr.PurgeExpiredTrash(t.Context(), "", day.Add(time.Duration(n)*24*time.Hour))
		must(t, err)
		if n < 30 && removed != 0 || n > 31 && removed != 0 {
			t.Fatalf("day %d: %d removed", n, removed)
		}
	}
	if _, err := os.Stat(filepath.Join(uidDir, itOld.ID+".item")); !os.IsNotExist(err) {
		t.Error("old.txt is still there after 32 days")
	}
	if wPurge := ask(t, h, "POST", "/files/trash/purge", `{"subvolume":""}`); wPurge.Code != 200 || wPurge.Body.String() != "{\"removed\":0}\n" {
		t.Fatalf("POST /files/trash/purge: %d %q", wPurge.Code, wPurge.Body.String())
	}
	if _, err := os.Stat(orphanPath); !os.IsNotExist(err) {
		t.Fatal("stale orphan metadata was not cleaned up")
	}
	if _, err := os.Stat(filepath.Join(uidDir, itCorrupt.ID+".item")); err != nil {
		t.Fatal("corrupt metadata caused premature deletion of payload!")
	}

	// HTTP restore conflict returns 409 name_taken, then HTTP delete removes it cleanly.
	write(t, dir+"/fresh.txt", "collision")
	wConflict := ask(t, h, "POST", "/files/trash/restore", `{"subvolume":"","id":"`+itFresh.ID+`"}`)
	if wConflict.Code != 409 || !strings.Contains(wConflict.Body.String(), "name_taken") {
		t.Fatalf("HTTP restore conflict got %d %s, want 409 name_taken", wConflict.Code, wConflict.Body.String())
	}
	wDel := ask(t, h, "POST", "/files/trash/delete", `{"subvolume":"","id":"`+itFresh.ID+`"}`)
	if wDel.Code != 204 {
		t.Fatalf("POST /files/trash/delete got %d %s", wDel.Code, wDel.Body.String())
	}

	// Missing ?path on GET /files/trash -> 400; canceled context on purge -> 503.
	if wBad := ask(t, h, "GET", "/files/trash", ""); wBad.Code != 400 {
		t.Errorf("missing path got %d, want 400", wBad.Code)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := tr.PurgeExpiredTrash(ctx, "", time.Now()); err == nil {
		t.Error("canceled PurgeExpiredTrash returned nil")
	}
}

// Whatever goes into the trash must come out of it, also with a path that takes a lot of space.
func TestALongPathComesBackFromTheTrash(t *testing.T) {
	for _, letter := range []string{"&", "\x01"} {
		tr, dir := tree(t)
		part := strings.Repeat(letter, 250)
		folder := strings.Join(slices.Repeat([]string{part}, 6), "/")
		write(t, dir+"/"+folder+"/photo.jpg", "x")
		item, err := tr.Trash(t.Context(), folder+"/photo.jpg")
		must(t, err)
		if items, _, err := tr.ListTrash(t.Context(), ""); err != nil || len(items) != 1 {
			t.Errorf("the list shows %d (%v)", len(items), err)
		}
		must(t, tr.Restore(t.Context(), "", item.ID, "", false))
		reads(t, dir+"/"+folder+"/photo.jpg", "x")
	}
}

func TestADescriptionThatIsTooLongIsRefusedBeforeTheMove(t *testing.T) {
	old := maxTrashMetaSize
	maxTrashMetaSize = 150
	t.Cleanup(func() { maxTrashMetaSize = old })
	tr, dir := tree(t)
	name := strings.Repeat("a", 100)
	write(t, dir+"/"+name, "x")
	_, err := tr.Trash(t.Context(), name)
	wants(t, "too long", err, ErrNotPossible)
	reads(t, dir+"/"+name, "x")
}

// inTrash says whether an item can still be restored.
func inTrash(t *testing.T, tr *Tree, id string) bool {
	t.Helper()
	items, _, err := tr.ListTrash(t.Context(), "")
	must(t, err)
	return slices.ContainsFunc(items, func(i TrashItem) bool { return i.ID == id })
}

func TestAWrongClockDeletesNothing(t *testing.T) {
	const day = 24 * time.Hour
	now := time.Now()
	purge := func(t *testing.T, tr *Tree, at time.Time) {
		t.Helper()
		_, err := tr.PurgeExpiredTrash(t.Context(), "", at)
		must(t, err)
	}
	// comeIn puts something into the trash while the clock is behind or ahead.
	comeIn := func(t *testing.T, off time.Duration) (*Tree, string) {
		t.Helper()
		tr, dir := tree(t)
		write(t, dir+"/photo", "x")
		item, err := tr.Trash(t.Context(), "photo")
		must(t, err)
		raw, err := json.Marshal(trashMeta{
			ID: item.ID, OriginalPath: "photo", Name: "photo", Kind: File, Size: 1,
			TrashedMs: now.Add(off).UnixMilli(), ExpiresMs: now.Add(off + TrashRetention).UnixMilli(),
		})
		must(t, err)
		must(t, os.WriteFile(filepath.Join(dir, trashDirName, strconv.Itoa(os.Geteuid()), item.ID+".json"), raw, 0o600))
		return tr, item.ID
	}

	t.Run("behind when it came in", func(t *testing.T) {
		tr, id := comeIn(t, -40*day)
		purge(t, tr, now)
		purge(t, tr, now)
		for n := range 29 {
			purge(t, tr, now.Add(time.Duration(n)*day))
		}
		if !inTrash(t, tr, id) {
			t.Error("deleted before 30 days had passed")
		}
	})
	t.Run("ahead for one purge", func(t *testing.T) {
		tr, id := comeIn(t, 0)
		purge(t, tr, now)
		for range 40 {
			purge(t, tr, now.Add(3650*day))
		}
		if !inTrash(t, tr, id) {
			t.Error("deleted by a clock that is ten years ahead")
		}
	})
	t.Run("behind after each start", func(t *testing.T) {
		tr, id := comeIn(t, 0)
		for range 60 {
			purge(t, tr, now.Add(-400*day))
			purge(t, tr, now.Add(31*day))
		}
		if !inTrash(t, tr, id) {
			t.Error("deleted by a clock that jumps")
		}
	})
	t.Run("what was counted is lost", func(t *testing.T) {
		tr, id := comeIn(t, -40*day)
		for n := range 40 {
			if n == 20 {
				must(t, os.WriteFile(filepath.Join(tr.rootDir, trashDirName, strconv.Itoa(os.Geteuid()), sightingsName), []byte("{dama"), 0o600))
			}
			purge(t, tr, now.Add(time.Duration(n)*day))
		}
		if !inTrash(t, tr, id) {
			t.Error("deleted, although the days weren't known")
		}
	})
	t.Run("right again", func(t *testing.T) {
		tr, id := comeIn(t, 0)
		purge(t, tr, now.Add(3650*day))
		for n := range 32 {
			purge(t, tr, now.Add(time.Duration(n)*day))
		}
		if inTrash(t, tr, id) {
			t.Error("one wrong day keeps it forever")
		}
	})
}

// Younger items must not hide an old one.
func TestPurgeLooksAtEveryItem(t *testing.T) {
	tr, dir := tree(t)
	write(t, dir+"/old", "x")
	old, err := tr.Trash(t.Context(), "old")
	must(t, err)
	uidDir := filepath.Join(dir, trashDirName, strconv.Itoa(os.Geteuid()))
	later := time.Now().Add(365 * 24 * time.Hour).UnixMilli()
	for i := range 6000 {
		id := fmt.Sprintf("YOUNG%05d", i)
		raw, err := json.Marshal(trashMeta{ID: id, OriginalPath: "a", Name: "a", Kind: File, TrashedMs: 1, ExpiresMs: later})
		must(t, err)
		must(t, os.WriteFile(filepath.Join(uidDir, id+".json"), raw, 0o600))
		must(t, os.WriteFile(filepath.Join(uidDir, id+".item"), nil, 0o600))
	}
	for n := range 33 {
		_, err := tr.PurgeExpiredTrash(t.Context(), "", time.Now().Add(time.Duration(n)*24*time.Hour))
		must(t, err)
	}
	if inTrash(t, tr, old.ID) {
		t.Error("the old item is still there")
	}
}

// A deletion that was cut off must not look like a folder that can be restored.
func TestHalfADeletionIsNotRestored(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can delete everything")
	}
	tr, dir := tree(t)
	write(t, dir+"/album/1.jpg", "one")
	write(t, dir+"/other", "x")
	item, err := tr.Trash(t.Context(), "album")
	must(t, err)
	other, err := tr.Trash(t.Context(), "other")
	must(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	stopAfterMark(t, cancel)
	if err := tr.DeleteTrash(ctx, "", item.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want an end in the middle", err)
	}
	items, _, err := tr.ListTrash(t.Context(), "")
	must(t, err)
	if len(items) != 2 {
		t.Errorf("the list shows %+v", items)
	}
	for _, i := range items {
		if i.Deleting != (i.ID == item.ID) {
			t.Errorf("%s: deleting is %t", i.Name, i.Deleting)
		}
	}
	wants(t, "restore", tr.Restore(t.Context(), "", item.ID, "", false), ErrPartlyDeleted)
	must(t, tr.Restore(t.Context(), "", item.ID, "", true))
	reads(t, dir+"/album/1.jpg", "one")

	// Another one is finished by the next purge, without waiting for 30 days.
	ctx, cancel = context.WithCancel(t.Context())
	stopAfterMark(t, cancel)
	if err := tr.DeleteTrash(ctx, "", other.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want an end in the middle", err)
	}
	if n, err := tr.PurgeExpiredTrash(t.Context(), "", time.Now()); err != nil || n != 1 {
		t.Errorf("purged %d (%v)", n, err)
	}
	if left, _ := filepath.Glob(dir + "/" + trashDirName + "/*/" + other.ID + "*"); len(left) != 0 {
		t.Errorf("left: %q", left)
	}
}

// stopAfterMark ends a request when the first change of the trash is on the disk.
func stopAfterMark(t *testing.T, cancel func()) {
	t.Helper()
	before := fsync
	fsync = func(f *os.File) error { cancel(); return before(f) }
	t.Cleanup(func() { fsync = before })
}

func TestAFolderWithManyLevelsCanBeDeleted(t *testing.T) {
	tr, dir := tree(t)
	deep := dir + "/deep" + strings.Repeat("/a", 700)
	write(t, deep+"/file", "x")
	item, err := tr.Trash(t.Context(), "deep")
	must(t, err)
	must(t, tr.DeleteTrash(t.Context(), "", item.ID))
	left, err := filepath.Glob(dir + "/" + trashDirName + "/*/*")
	must(t, err)
	if len(left) != 0 {
		t.Errorf("left: %q", left)
	}
}

func TestNothingGoesToTheTrashForAClientThatLeft(t *testing.T) {
	tr, dir := tree(t)
	write(t, dir+"/photo", "x")
	ctx, leave := context.WithCancel(t.Context())
	tr.trashMu.Lock() // something else is going on
	done := make(chan error)
	go func() { _, err := tr.Trash(ctx, "photo"); done <- err }()
	time.Sleep(20 * time.Millisecond)
	leave()
	tr.trashMu.Unlock()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	reads(t, dir+"/photo", "x")
}

// One item that can't be deleted must not keep the others.
func TestPurgeGoesOnAfterAnItemThatStays(t *testing.T) {
	tr, dir := tree(t)
	uidDir := filepath.Join(dir, trashDirName, strconv.Itoa(os.Geteuid()))
	for _, name := range []string{"a", "b", "c"} {
		write(t, dir+"/"+name+"/file", "x")
		_, err := tr.Trash(t.Context(), name)
		must(t, err)
	}
	items, _, err := tr.ListTrash(t.Context(), "")
	must(t, err)
	// Its new name is taken, so its deletion can't start.
	must(t, os.Mkdir(filepath.Join(uidDir, items[0].ID+goneSuffix), 0o700))
	for n := range 33 {
		_, err = tr.PurgeExpiredTrash(t.Context(), "", time.Now().Add(time.Duration(n)*24*time.Hour))
	}
	if err == nil {
		t.Error("the purge says that all is well")
	}
	for i, item := range items {
		if there := inTrash(t, tr, item.ID); there != (i == 0) {
			t.Errorf("item %d: still there is %t", i, there)
		}
	}
}
