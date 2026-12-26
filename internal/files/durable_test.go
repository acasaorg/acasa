package files

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// flushed is one write to the disk, and what the folder looked like at that moment.
type flushed struct {
	path string
	size int64
	here []string // which of the watched names existed
}

// watchFlushes records every write to the disk, and which of these files exist at that moment.
func watchFlushes(t *testing.T, watched ...string) func() []flushed {
	t.Helper()
	var mu sync.Mutex
	var seen []flushed
	writeOut := fsync
	fsync = func(f *os.File) error {
		one := flushed{}
		one.path, _ = os.Readlink(fmt.Sprintf("/proc/self/fd/%d", f.Fd()))
		if info, err := f.Stat(); err == nil {
			one.size = info.Size()
		}
		for _, w := range watched {
			if _, err := os.Lstat(w); err == nil {
				one.here = append(one.here, w)
			}
		}
		mu.Lock()
		seen = append(seen, one)
		mu.Unlock()
		return writeOut(f)
	}
	t.Cleanup(func() { fsync = writeOut })
	return func() []flushed {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// has says whether something whose path ends like this was written to the disk
// while exactly these of the watched files existed.
func has(all []flushed, end string, size int64, here ...string) bool {
	return slices.ContainsFunc(all, func(f flushed) bool {
		return strings.HasSuffix(f.path, end) && (size < 0 || f.size == size) && slices.Equal(f.here, here)
	})
}

// between makes a move copy, as it does between two disks.
func between(t *testing.T) {
	t.Helper()
	forceCrossCopy = true
	t.Cleanup(func() { forceCrossCopy = false })
}

func reads(t *testing.T, name, want string) {
	t.Helper()
	got, err := os.ReadFile(name)
	if err != nil || string(got) != want {
		t.Errorf("%s holds %.40q, want %.40q (%v)", name, got, want, err)
	}
}

// A file that changes after it was copied and before the source is deleted must stay.
func TestAMoveKeepsWhatChangedAfterItWasCopied(t *testing.T) {
	between(t)
	for name, change := range map[string]func(file string, was os.FileInfo) error{
		"longer": func(file string, _ os.FileInfo) error { return os.WriteFile(file, []byte("longer than before"), 0o644) },
		// Only the kernel's own time tells.
		"same size and date": func(file string, was os.FileInfo) error {
			return errors.Join(os.WriteFile(file, []byte("after!"), 0o644), os.Chtimes(file, was.ModTime(), was.ModTime()))
		},
		"another file": func(file string, was os.FileInfo) error {
			return errors.Join(os.WriteFile(file+".new", []byte("after!"), 0o644), os.Chtimes(file+".new", was.ModTime(), was.ModTime()),
				os.Rename(file+".new", file)) //nolint:forbidigo // as an editor saves
		},
	} {
		t.Run(name, func(t *testing.T) {
			tr, dir := tree(t)
			write(t, dir+"/from/1.txt", "before")
			write(t, dir+"/from/2.txt", "before")
			time.Sleep(20 * time.Millisecond) // more than one step of the clock of the file system
			changed, want := "", ""
			err := tr.CrossMove(t.Context(), "from", "to", func(p TransferProgress) {
				if p.FilesCopied != 1 || changed != "" {
					return
				}
				// The first of the two is copied. Which one that is, the target says.
				copied, err := filepath.Glob(dir + "/.acasa-*/item/*.txt")
				if len(copied) == 0 {
					copied, err = filepath.Glob(dir + "/.acasa-uploads/*/*/item/*.txt")
				}
				must(t, err)
				for _, c := range copied {
					if info, err := os.Stat(c); err == nil && info.Size() > 0 {
						changed = filepath.Join(dir, "from", filepath.Base(c))
					}
				}
				was, err := os.Stat(changed)
				must(t, err)
				must(t, change(changed, was))
				got, err := os.ReadFile(changed)
				must(t, err)
				want = string(got)
			})
			if err == nil {
				t.Error("the move says that all is well")
			}
			reads(t, changed, want)
			reads(t, filepath.Join(dir, "to", filepath.Base(changed)), "before")
		})
	}
}

// A file that changes while it is copied could be half old and half new.
func TestAFileThatChangesWhileItIsCopied(t *testing.T) {
	between(t)
	tr, dir := tree(t)
	write(t, dir+"/film", strings.Repeat("a", 3*transferCopyBufSize))
	once := sync.OnceFunc(func() {
		f, err := os.OpenFile(dir+"/film", os.O_WRONLY, 0)
		must(t, err)
		_, err = f.WriteAt([]byte("new"), 0)
		must(t, errors.Join(err, f.Close()))
	})
	time.Sleep(20 * time.Millisecond)
	wants(t, "changed while copying", tr.CrossMove(t.Context(), "film", "moved", func(TransferProgress) { once() }), ErrBusy)
	reads(t, dir+"/film", "new"+strings.Repeat("a", 3*transferCopyBufSize-3))
	if _, err := os.Lstat(dir + "/moved"); err == nil {
		t.Error("half of it was put into place")
	}
}

// The clock of a file system moves in steps. A file that has just changed could change again
// in the same step, and nobody would see it.
func TestACopyWaitsForTheClock(t *testing.T) {
	between(t)
	tr, dir := tree(t)
	write(t, dir+"/film", "a")
	start := time.Now()
	must(t, tr.CrossMove(t.Context(), "film", "moved", nil))
	if took := time.Since(start); took < settled-20*time.Millisecond {
		t.Errorf("copied after %v", took)
	}
}

func TestACopyStopsAtTheSizeThatTheFileHad(t *testing.T) {
	tr, dir := tree(t)
	write(t, dir+"/log", strings.Repeat("a", transferCopyBufSize))
	most := int64(0)
	err := tr.Copy(t.Context(), "log", "copy", func(p TransferProgress) {
		if most = p.BytesCopied; most < 10*transferCopyBufSize {
			f, err := os.OpenFile(dir+"/log", os.O_WRONLY|os.O_APPEND, 0)
			must(t, err)
			_, err = f.WriteString(strings.Repeat("a", transferCopyBufSize))
			must(t, errors.Join(err, f.Close()))
		}
	})
	wants(t, "a growing file", err, ErrBusy)
	if most > transferCopyBufSize+1 {
		t.Errorf("%d bytes were copied", most)
	}
}

// What the disk gives back must be what was read. Here somebody else writes in between.
func TestAWrongCopyIsNoticed(t *testing.T) {
	between(t)
	tr, dir := tree(t)
	write(t, dir+"/film", strings.Repeat("a", 1000))
	once := sync.OnceFunc(func() {
		found, err := filepath.Glob(dir + "/.acasa-*/item")
		if len(found) == 0 {
			found, err = filepath.Glob(dir + "/.acasa-uploads/*/*/item")
		}
		must(t, err)
		if len(found) != 1 {
			t.Fatalf("copies: %q", found)
		}
		f, err := os.OpenFile(found[0], os.O_WRONLY, 0)
		must(t, err)
		_, err = f.WriteAt([]byte("b"), 500)
		must(t, errors.Join(err, f.Close()))
	})
	if err := tr.CrossMove(t.Context(), "film", "moved", func(TransferProgress) { once() }); !errors.Is(err, errChecksumMismatch) {
		t.Errorf("got %v, want a wrong checksum", err)
	}
	reads(t, dir+"/film", strings.Repeat("a", 1000))
	if _, err := os.Lstat(dir + "/moved"); err == nil {
		t.Error("the wrong copy was put into place")
	}
}

func TestACopyIsOnTheDiskBeforeTheSourceGoes(t *testing.T) {
	between(t)
	tr, dir := tree(t)
	write(t, dir+"/from/film", strings.Repeat("a", 1000))
	must(t, os.Mkdir(dir+"/to", 0o755))
	source, target := dir+"/from/film", dir+"/to/film"
	all := watchFlushes(t, source, target)
	must(t, tr.CrossMove(t.Context(), "from/film", "to/film", nil))
	if !has(all(), "/item", 1000, source) {
		t.Error("the bytes weren't on the disk before the copy got its name")
	}
	if !has(all(), dir+"/to", -1, source, target) {
		t.Error("the new name wasn't on the disk before the source was deleted")
	}
	if !has(all(), dir+"/from", -1, target) {
		t.Error("the deletion wasn't on the disk before the answer")
	}
}

func TestTheTrashIsOnTheDisk(t *testing.T) {
	tr, dir := tree(t)
	write(t, dir+"/docs/letter", "Dear")
	file := dir + "/docs/letter"
	all := watchFlushes(t, file)
	item, err := tr.Trash(t.Context(), "docs/letter")
	must(t, err)
	if !has(all(), item.ID+".json", -1, file) || !has(all(), "/"+trashDirName+"/"+strconv.Itoa(os.Geteuid()), -1, file) {
		t.Error("the file moved before its description was on the disk")
	}
	if !has(all(), dir+"/docs", -1) {
		t.Error("the move wasn't on the disk before the answer")
	}
	before := len(all())
	must(t, tr.Restore(t.Context(), "", item.ID, "", false))
	if !has(all()[before:], dir+"/docs", -1, file) {
		t.Error("the way back wasn't on the disk before the answer")
	}
}

func TestAnUploadIsOnTheDisk(t *testing.T) {
	tr, dir := tree(t)
	must(t, os.Mkdir(dir+"/docs", 0o755))
	file := dir + "/docs/letter"
	all := watchFlushes(t, file)
	up, err := tr.CreateUpload(t.Context(), "docs/letter", 4)
	must(t, err)
	if !has(all(), up.ID+".json", -1) {
		t.Error("an upload was promised that a power cut would lose")
	}
	_, err = tr.WriteUploadChunk(t.Context(), up.ID, 0, strings.NewReader("De"))
	must(t, err)
	if !has(all(), up.ID+".part", 2) {
		t.Error("the first half wasn't on the disk before the answer")
	}
	_, err = tr.WriteUploadChunk(t.Context(), up.ID, 2, strings.NewReader("ar"))
	must(t, err)
	if !has(all(), up.ID+".part", 4) {
		t.Error("the bytes weren't on the disk before the file got its name")
	}
	if !has(all(), dir+"/docs", -1, file) {
		t.Error("the name wasn't on the disk before the answer")
	}
	reads(t, file, "Dear")
}

// Nobody else can enter the folder that a copy is made in, and the copy has the rights of its target.
func TestTheRightsOfACopy(t *testing.T) {
	tr, dir := tree(t)
	write(t, dir+"/secret/run.sh", "echo")
	must(t, os.Chmod(dir+"/secret/run.sh", 0o600))
	must(t, os.Mkdir(dir+"/shared", 0o755))
	must(t, os.Chmod(dir+"/shared", 0o770))
	checked := false
	must(t, tr.Copy(t.Context(), "secret", "shared/copy", func(TransferProgress) {
		found, err := filepath.Glob(dir + "/shared/.acasa-*")
		if len(found) == 0 {
			found, err = filepath.Glob(dir + "/.acasa-uploads/*/*")
		}
		must(t, err)
		for _, f := range found {
			info, err := os.Lstat(f)
			must(t, err)
			if checked = true; info.Mode().Perm()&0o077 != 0 {
				t.Errorf("others can enter %s: %v", f, info.Mode())
			}
		}
	}))
	if !checked {
		t.Error("nothing was looked at")
	}
	for name, want := range map[string]os.FileMode{"/shared/copy": 0o770, "/shared/copy/run.sh": 0o660} {
		info, err := os.Stat(dir + name)
		must(t, err)
		if info.Mode().Perm() != want {
			t.Errorf("%s: %v, want %v", name, info.Mode().Perm(), want)
		}
	}
}
