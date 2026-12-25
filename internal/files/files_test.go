package files

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wants(t *testing.T, what string, got error, want *Error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

// tree returns an open folder, and its path to prepare and look at it from outside.
func tree(t *testing.T) (*Tree, string) {
	t.Helper()
	dir := t.TempDir()
	tr, err := Open(dir)
	must(t, err)
	t.Cleanup(func() { _ = tr.Close() })
	return tr, dir
}

func write(t *testing.T, name, text string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(name), 0o755))
	must(t, os.WriteFile(name, []byte(text), 0o644))
}

func TestListSaysWhatEverythingIs(t *testing.T) {
	tr, dir := tree(t)
	write(t, dir+"/photo.jpg", "12345")
	write(t, dir+"/old\xff.txt", "x")
	write(t, dir+"/.acasa-uploads/1000/part", "x")
	must(t, os.Mkdir(dir+"/Holiday", 0o755))
	must(t, unix.Mkfifo(dir+"/pipe", 0o644))
	must(t, os.Symlink("Holiday", dir+"/inside"))
	must(t, os.Symlink("/etc", dir+"/outside"))
	must(t, os.Symlink("nowhere", dir+"/broken"))

	entries, more, err := tr.List(t.Context(), "")
	must(t, err)
	if more {
		t.Error("more, for a small folder")
	}
	var got []string
	for _, e := range entries {
		got = append(got, fmt.Sprintf("%q %s damaged=%t link=%t %d", e.Name, e.Kind, e.Damaged, e.Link, e.Size))
	}
	slices.Sort(got)
	want := []string{
		`"Holiday" folder damaged=false link=false 0`,
		`"broken" other damaged=false link=true 0`,
		`"inside" folder damaged=false link=true 0`,
		`"old\xff.txt" file damaged=true link=false 1`,
		`"outside" other damaged=false link=true 0`,
		`"photo.jpg" file damaged=false link=false 5`,
		`"pipe" other damaged=false link=false 0`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}

	empty, _, err := tr.List(t.Context(), "Holiday")
	if err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("empty folder: %v, %v", empty, err)
	}
	_, _, err = tr.List(t.Context(), "photo.jpg")
	wants(t, "a file as a folder", err, ErrNotAFolder)
}

// The folder is held open, so moving it away doesn't lead the worker elsewhere.
func TestListStaysInTheOpenFolder(t *testing.T) {
	base := t.TempDir()
	write(t, base+"/real/a", "12345")
	tr, err := Open(base + "/real")
	must(t, err)
	defer func() { _ = tr.Close() }()
	must(t, os.Rename(base+"/real", base+"/moved")) //nolint:forbidigo // nothing is there
	write(t, base+"/real/a", "somebody else's")
	entries, _, err := tr.List(t.Context(), "")
	must(t, err)
	if len(entries) != 1 || entries[0].Size != 5 {
		t.Errorf("got %+v", entries)
	}
}

func TestNothingLeadsOutside(t *testing.T) {
	tr, dir := tree(t)
	secret := t.TempDir()
	write(t, secret+"/key", "secret")
	write(t, dir+"/mine", "x")
	must(t, os.Symlink(secret, dir+"/abs"))
	must(t, os.Symlink("../"+filepath.Base(secret), dir+"/rel"))
	must(t, os.Symlink("loop", dir+"/loop"))

	for _, p := range []string{"abs/key", "rel/key", "abs", "loop"} {
		_, _, err := tr.Read(p)
		wants(t, "read "+p, err, ErrOutside)
		_, _, err = tr.List(t.Context(), p)
		wants(t, "list "+p, err, ErrOutside)
		wants(t, "make in "+p, tr.MakeFolder(p+"/new"), ErrOutside)
		wants(t, "move into "+p, tr.Move("mine", p+"/mine"), ErrOutside)
		wants(t, "move out of "+p, tr.Move(p+"/key", "key"), ErrOutside)
	}
	for _, p := range []string{"/etc/passwd", "../key", "a/../../key", "..", "nul\x00", ".acasa-uploads", "a/.acasa-uploads/b"} {
		_, _, err := tr.Read(p)
		wants(t, "read "+p, err, ErrBadName)
		_, _, err = tr.List(t.Context(), p)
		wants(t, "list "+p, err, ErrBadName)
		wants(t, "make "+p, tr.MakeFolder(p), ErrBadName)
		wants(t, "move to "+p, tr.Move("mine", p), ErrBadName)
		wants(t, "move from "+p, tr.Move(p, "taken"), ErrBadName)
	}
	for _, p := range []string{"", ".", "a/.."} {
		wants(t, "make the top", tr.MakeFolder(p), ErrBadName)
		wants(t, "move the top", tr.Move(p, "x"), ErrBadName)
	}
	if _, err := os.Stat(secret + "/key"); err != nil {
		t.Error(err)
	}
}

func TestReadNeverWaitsForAPipe(t *testing.T) {
	tr, dir := tree(t)
	must(t, unix.Mkfifo(dir+"/pipe", 0o644))
	done := make(chan error, 2)
	go func() {
		_, _, err := tr.Read("pipe")
		done <- err
		_, _, err = tr.List(t.Context(), "pipe")
		done <- err
	}()
	for _, want := range []*Error{ErrNotAFile, ErrNotAFolder} {
		select {
		case err := <-done:
			wants(t, "pipe", err, want)
		case <-time.After(5 * time.Second):
			t.Fatal("it waits for the pipe")
		}
	}
	_, _, err := tr.Read(".")
	wants(t, "a folder", err, ErrNotAFile)
	_, _, err = tr.Read("missing")
	wants(t, "missing", err, ErrNotFound)
}

func TestMoveNeverReplaces(t *testing.T) {
	tr, dir := tree(t)
	write(t, dir+"/new", "new")
	write(t, dir+"/old", "old")
	must(t, os.Mkdir(dir+"/empty", 0o755))
	must(t, os.Symlink("nowhere", dir+"/link"))
	for _, to := range []string{"old", "empty", "link", "new"} {
		wants(t, "onto "+to, tr.Move("new", to), ErrNameTaken)
	}
	wants(t, "missing", tr.Move("missing", "x"), ErrNotFound)
	wants(t, "no such folder", tr.Move("new", "missing/x"), ErrNotFound)
	wants(t, "too long", tr.Move("new", string(make256())), ErrBadName)
	wants(t, "new line", tr.Move("new", "a\nb"), ErrBadName)
	wants(t, "damaged", tr.Move("new", "a\xff"), ErrBadName)
	if got, _ := os.ReadFile(dir + "/old"); string(got) != "old" {
		t.Errorf("the old file is now %q", got)
	}
	must(t, tr.Move("new", "empty/newer"))
	if got, _ := os.ReadFile(dir + "/empty/newer"); string(got) != "new" {
		t.Errorf("the moved file is %q", got)
	}
}

func make256() []byte {
	b := make([]byte, 256)
	for i := range b {
		b[i] = 'a'
	}
	return b
}

func TestOnlyOneOfManyMovesWins(t *testing.T) {
	tr, dir := tree(t)
	const n = 20
	for i := range n {
		write(t, fmt.Sprintf("%s/%d", dir, i), "x")
	}
	var won atomic.Int32
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			switch err := tr.Move(fmt.Sprint(i), "same"); {
			case err == nil:
				won.Add(1)
			case !errors.Is(err, ErrNameTaken):
				t.Error(err)
			}
		})
	}
	wg.Wait()
	left, err := os.ReadDir(dir)
	must(t, err)
	if won.Load() != 1 || len(left) != n {
		t.Errorf("%d won, and %d files are left", won.Load(), len(left))
	}
}

func TestMoveIntoItself(t *testing.T) {
	tr, dir := tree(t)
	must(t, os.MkdirAll(dir+"/a/b", 0o755))
	wants(t, "into its own subfolder", tr.Move("a", "a/b/c"), ErrIntoItself)
	must(t, os.Mkdir(dir+"/ab", 0o755))
	must(t, tr.Move("a", "ab/a")) // only looks like it
}

func TestNewFolderIsLikeItsParent(t *testing.T) {
	tr, dir := tree(t)
	for _, mode := range []fs.FileMode{0o700, 0o755, 0o770 | fs.ModeSetgid} {
		name := fmt.Sprintf("%o", mode.Perm())
		must(t, os.Mkdir(dir+"/"+name, 0o700))
		must(t, os.Chmod(dir+"/"+name, mode))
		must(t, tr.MakeFolder(name+"/new"))
		info, err := os.Stat(dir + "/" + name + "/new")
		must(t, err)
		if got := info.Mode() &^ fs.ModeDir; got != mode {
			t.Errorf("in a folder with %v, the new one has %v", mode, got)
		}
		wants(t, "again", tr.MakeFolder(name+"/new"), ErrNameTaken)
		if left, err := os.ReadDir(dir + "/" + name); err != nil || len(left) != 1 {
			t.Errorf("left behind: %v, %v", left, err)
		}
	}
	wants(t, "no parent", tr.MakeFolder("missing/new"), ErrNotFound)
}

func TestTheKernelDecides(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may do everything")
	}
	tr, dir := tree(t)
	write(t, dir+"/closed/a", "x")
	write(t, dir+"/private", "x")
	must(t, os.Chmod(dir+"/private", 0))
	must(t, os.Chmod(dir+"/closed", 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir+"/closed", 0o700) }) //nolint:errcheck // so that it can be deleted
	_, _, err := tr.Read("private")
	wants(t, "read", err, ErrNotAllowed)
	wants(t, "make", tr.MakeFolder("closed/new"), ErrNotAllowed)
	wants(t, "move out", tr.Move("closed/a", "a"), ErrNotAllowed)
}

// /dev/shm is a file system of its own on every Linux.
func TestAnotherDiskIsRefused(t *testing.T) {
	other, err := os.MkdirTemp("/dev/shm", "acasa-test-")
	if err != nil {
		t.Skip("no second file system here: ", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(other) })
	dir := t.TempDir()
	var here, there unix.Stat_t
	must(t, unix.Stat(dir, &here))
	must(t, unix.Stat(other, &there))
	if here.Dev == there.Dev {
		t.Skip("the test folder is on the same file system")
	}
	write(t, dir+"/a", "x")
	tr, err := Open("/") // the one folder that holds both
	must(t, err)
	defer func() { _ = tr.Close() }()
	wants(t, "another disk", tr.Move(dir[1:]+"/a", other[1:]+"/a"), ErrOtherDisk)
	if left, _ := os.ReadDir(other); len(left) != 0 {
		t.Errorf("something arrived: %v", left)
	}
	if got, _ := os.ReadFile(dir + "/a"); string(got) != "x" {
		t.Errorf("the file is now %q", got)
	}
}

// Another member can make a link to a folder of acasa under a harmless name.
func TestNoLinkLeadsToAcasasOwnFolders(t *testing.T) {
	tr, dir := tree(t)
	write(t, dir+"/.acasa-uploads/1000/part", "x")
	write(t, dir+"/mine", "x")
	must(t, os.Symlink(".acasa-uploads/1000", dir+"/Photos"))
	must(t, os.Symlink(".acasa-uploads/1000/part", dir+"/photo.jpg"))
	_, _, err := tr.List(t.Context(), "Photos")
	wants(t, "list", err, ErrBadName)
	_, _, err = tr.Read("photo.jpg")
	wants(t, "read", err, ErrBadName)
	wants(t, "make", tr.MakeFolder("Photos/new"), ErrBadName)
	wants(t, "move in", tr.Move("mine", "Photos/mine"), ErrBadName)
	wants(t, "move out", tr.Move("Photos/part", "part"), ErrBadName)
}

// Root owns /dev/shm, everybody may write in it, and nobody else is in its group.
func TestAGroupGetsNoRightsMeantForAnother(t *testing.T) {
	groups, err := os.Getgroups()
	must(t, err)
	if os.Geteuid() == 0 || os.Getegid() == 0 || slices.Contains(groups, 0) {
		t.Skip("this person is in the group root")
	}
	shm, err := os.Open("/dev/shm")
	if err != nil {
		t.Skip(err)
	}
	defer func() { _ = shm.Close() }()
	made, err := os.Open(t.TempDir())
	must(t, err)
	defer func() { _ = made.Close() }()
	must(t, like(made, shm))
	info, err := made.Stat()
	must(t, err)
	if info.Mode()&(0o070|fs.ModeSetgid) != 0 {
		t.Errorf("the own group got %v", info.Mode())
	}
}

// Another member may write in a shared folder. While a folder is made there,
// they can swap whatever they see for a private one of the same person, empty
// or not. That one must not get the rights of the shared folder.
func TestASwappedFolderKeepsItsRights(t *testing.T) {
	tr, dir := tree(t)
	shared := dir + "/shared"
	must(t, os.Mkdir(shared, 0o700))
	must(t, os.Chmod(shared, 0o777)) // whatever the umask is
	swap := func(stop *atomic.Bool) {
		for !stop.Load() {
			seen, _ := os.ReadDir(shared)
			for _, e := range seen {
				if e.Name() != "private" {
					_ = unix.Renameat2(unix.AT_FDCWD, shared+"/private", unix.AT_FDCWD, shared+"/"+e.Name(), unix.RENAME_EXCHANGE)
				}
			}
		}
	}
	for i := range 6000 {
		must(t, os.Mkdir(shared+"/private", 0o700))
		private, err := os.Open(shared + "/private")
		must(t, err)
		if i%2 == 0 {
			must(t, os.WriteFile(shared+"/private/letter", nil, 0o600))
		}
		var stop atomic.Bool
		var other sync.WaitGroup
		ready := make(chan struct{})
		other.Go(func() { close(ready); swap(&stop) })
		<-ready
		_ = tr.MakeFolder("shared/new") // made, or refused
		stop.Store(true)
		other.Wait()
		info, err := private.Stat()
		must(t, errors.Join(err, private.Close()))
		if info.Mode().Perm() != 0o700 {
			t.Fatalf("at try %d, the private folder got %v", i, info.Mode())
		}
		left, err := os.ReadDir(shared)
		must(t, err)
		for _, e := range left {
			must(t, os.RemoveAll(shared+"/"+e.Name()))
		}
	}
}

// The hidden folder can be swapped too, for one that others can enter. They could
// then swap what is made in it.
func TestAFolderIsOnlyMadeWhereNobodyElseCanEnter(t *testing.T) {
	_, dir := tree(t)
	parent, err := os.Open(dir)
	must(t, err)
	defer func() { _ = parent.Close() }()
	for mode, want := range map[fs.FileMode]error{0o700: nil, 0o710: ErrNotPossible, 0o701: ErrNotPossible, 0o770: ErrNotPossible} {
		hidden := fmt.Sprintf("%o", mode)
		must(t, os.Mkdir(dir+"/"+hidden, 0o700))
		must(t, os.Chmod(dir+"/"+hidden, mode))
		if err := makeInside(parent, hidden, "new"+hidden); !errors.Is(err, want) {
			t.Errorf("%o: got %v, want %v", mode, err, want)
		}
		if _, err := os.Stat(dir + "/new" + hidden); (err == nil) != (want == nil) {
			t.Errorf("%o: the new folder: %v", mode, err)
		}
	}
}

// With an access list, the group in the mode is the most that anybody on the
// list can have, and not what the group has.
func TestAnAccessListGivesTheGroupNothing(t *testing.T) {
	tr, dir := tree(t)
	list := binary.LittleEndian.AppendUint32(nil, 2) // the version
	for _, e := range []struct {
		tag, rights uint16
		id          uint32
	}{{0x01, 7, ^uint32(0)}, {0x02, 7, 1005}, {0x04, 5, ^uint32(0)}, {0x10, 7, ^uint32(0)}, {0x20, 5, ^uint32(0)}} {
		list = binary.LittleEndian.AppendUint16(list, e.tag)
		list = binary.LittleEndian.AppendUint16(list, e.rights)
		list = binary.LittleEndian.AppendUint32(list, e.id)
	}
	for _, name := range []string{"system.posix_acl_access", "system.posix_acl_default"} {
		folder := filepath.Ext(name)[1:]
		must(t, os.Mkdir(dir+"/"+folder, 0o755))
		if err := unix.Setxattr(dir+"/"+folder, name, list, 0); err != nil {
			t.Skip("no access lists here: ", err)
		}
		must(t, tr.MakeFolder(folder+"/new"))
		info, err := os.Stat(dir + "/" + folder + "/new")
		must(t, err)
		if info.Mode().Perm() != 0o700 {
			t.Errorf("%s: got %v", name, info.Mode())
		}
	}
}

// A lease is how Samba gets to know that somebody else wants a file.
func TestAFileThatIsHeld(t *testing.T) {
	tr, dir := tree(t)
	write(t, dir+"/a", "x")
	f, err := os.OpenFile(dir+"/a", os.O_RDWR, 0)
	must(t, err)
	defer func() { _ = f.Close() }()
	if _, err := unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_WRLCK); err != nil {
		t.Skip("no leases here: ", err)
	}
	_, _, err = tr.Read("a")
	wants(t, "read", err, ErrBusy)
}

// Somebody can put a pipe in the place of a file after the worker has looked.
func TestReadNeverWaitsForASwappedPipe(t *testing.T) {
	tr, dir := tree(t)
	write(t, dir+"/a", "x")
	must(t, unix.Mkfifo(dir+"/pipe", 0o644))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 20_000 {
			if f, _, err := tr.Read("a"); err == nil {
				_ = f.Close()
			}
		}
	}()
	late := time.After(20 * time.Second)
	for {
		select {
		case <-done:
			return
		case <-late:
			t.Fatal("it waits for the pipe")
		default:
			_ = unix.Renameat2(unix.AT_FDCWD, dir+"/a", unix.AT_FDCWD, dir+"/pipe", unix.RENAME_EXCHANGE)
		}
	}
}

func TestListHasLimits(t *testing.T) {
	tr, dir := tree(t)
	write(t, dir+"/file", "x")
	must(t, os.Symlink("file", dir+"/link"))

	gone, leave := context.WithCancel(t.Context())
	leave()
	if _, _, err := tr.List(gone, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("nobody waits for the answer: %v", err)
	}

	before := linkTime
	t.Cleanup(func() { linkTime = before })
	linkTime = 0
	entries, _, err := tr.List(t.Context(), "")
	must(t, err)
	for _, e := range entries {
		if e.Link != (e.Kind == Other) {
			t.Errorf("links took too long: %+v", e)
		}
	}

	most := maxEntries
	t.Cleanup(func() { maxEntries = most })
	for limit, want := range map[int]bool{1: true, 2: false} {
		maxEntries = limit
		entries, more, err := tr.List(t.Context(), "")
		if err != nil || len(entries) != limit || more != want {
			t.Errorf("at most %d: %d, %t, %v", limit, len(entries), more, err)
		}
	}

	// The others wait until one is done, or until nobody wants the answer.
	for range cap(tr.lists) {
		tr.lists <- struct{}{}
	}
	short, stop := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer stop()
	if _, _, err := tr.List(short, ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("too many at once: %v", err)
	}
}

// JSON turns what isn't valid text into this sign, so it would get another name than somebody chose.
func TestAReplacedLetterIsNoName(t *testing.T) {
	tr, dir := tree(t)
	h := Routes(tr)
	write(t, dir+"/a", "x")
	write(t, dir+"/b\uFFFD", "another file, which is really called that")
	write(t, dir+"/c\uFFFD/d", "x")
	for _, c := range [][2]string{
		{"/files/folders", "{\"path\":\"b\xff\"}"},
		{"/files/folders", "{\"path\":\"c\xff/e\"}"},
		{"/files/move", `{"from":"a","to":"b\ud800"}`},
		{"/files/move", "{\"from\":\"b\xff\",\"to\":\"e\"}"},
		{"/files/move", "{\"from\":\"c\xff/d\",\"to\":\"e\"}"},
	} {
		if w := ask(t, h, "POST", c[0], c[1]); w.Code != 422 {
			t.Errorf("%s %q: got %d", c[0], c[1], w.Code)
		}
	}
}
