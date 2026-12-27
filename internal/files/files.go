// Package files does the file work of one person, as that person's own Linux
// user. The kernel decides what they may read and change, and os.Root keeps
// every path inside the one folder that holds everybody's files.
package files

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/acasaorg/acasa/internal/thumbs"
)

// ours starts the names that acasa keeps for itself, such as the staging folder of uploads.
const ours = ".acasa-"

// What one listing may take. Somebody else can fill a shared folder with
// entries, and with links that each lead through hundreds of folders.
var ( // smaller in a test
	maxEntries = 100_000
	linkTime   = time.Second // for all links together
)

// maxLists is how many listings run at once. A full one takes some 90 MB.
const maxLists = 4

// maxSearches is how many tree searches run at once, separate from maxLists so
// slow searches never starve interactive folder browsing.
const maxSearches = 2

// maxTrashOps is how many deletes and purges run at once. Two could work on the same item.
const maxTrashOps = 1

// maxTransfers caps concurrent cross-disk copy/move operations to bound FDs and I/O.
const maxTransfers = 2

// Tree is the folder that holds everything a person can reach.
type Tree struct {
	rootDir    string
	root       *os.Root
	lists      chan struct{} // holds one for each listing that runs
	searches   chan struct{} // holds one for each search that runs
	trashOps   chan struct{} // holds one for each recursive delete/purge
	trashMu    sync.Mutex    // held for a moment, while something enters or leaves the trash
	transfers  chan struct{} // holds one for each cross-disk copy/move
	uploadOnce sync.Once
	uploadMgr  *uploadManager
	thumbMu    sync.RWMutex
	thumbGen   *thumbs.Generator
	closed     bool
	ctx        context.Context // ends with Close
	stop       context.CancelFunc
	working    sync.WaitGroup // copies, which clean up at their end
}

// Open opens the folder. It stays open, so its disk can't be unmounted until Close.
func Open(folder string) (*Tree, error) {
	if folder == "" {
		return nil, &fs.PathError{Op: "open", Path: "", Err: syscall.ENOENT}
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil, err
	}
	realDir, err := filepath.EvalSymlinks(folder)
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	realDir, err = filepath.Abs(realDir)
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	return &Tree{
		ctx:       ctx,
		stop:      stop,
		rootDir:   realDir,
		root:      root,
		lists:     make(chan struct{}, maxLists),
		searches:  make(chan struct{}, maxSearches),
		trashOps:  make(chan struct{}, maxTrashOps),
		transfers: make(chan struct{}, maxTransfers),
	}, nil
}

// Close ends all access. Copies that still run stop, and clean up first.
func (t *Tree) Close() error {
	t.thumbMu.Lock()
	t.closed = true
	gen := t.thumbGen
	t.thumbGen = nil
	t.thumbMu.Unlock()
	t.stop()
	t.working.Wait()

	var thumbErr error
	if gen != nil {
		thumbErr = gen.Close()
	}
	return errors.Join(thumbErr, t.root.Close())
}

// Kind says what an entry is, or what it leads to when it is a link.
type Kind string

// Every kind. Other is a pipe, a device, or a link that leads nowhere or outside.
const (
	Folder Kind = "folder"
	File   Kind = "file"
	Other  Kind = "other"
)

// Entry is one name in a folder.
type Entry struct {
	Name string
	// Damaged is set when the name isn't valid UTF-8, so that it can't be sent as text and used again.
	Damaged bool
	Kind    Kind
	Link    bool
	Size    int64 // of a file, in bytes
	Changed time.Time
}

// List returns what is in a folder, in no order. more says that the folder
// holds more than one answer can carry. Links that take too long to follow are
// Other. It ends early when ctx does.
func (t *Tree) List(ctx context.Context, folder string) (entries []Entry, more bool, err error) {
	name, err := clean(folder)
	if err != nil {
		return nil, false, err
	}
	select {
	case t.lists <- struct{}{}:
		defer func() { <-t.lists }()
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
	dir, err := t.folder(name)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = dir.Close() }()

	entries = []Entry{}
	left := linkTime
	for seen := 0; ; {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		found, err := dir.ReadDir(min(1000, maxEntries-seen+1))
		if errors.Is(err, io.EOF) {
			return entries, false, nil
		}
		if err != nil {
			return nil, false, translate(err)
		}
		for _, d := range found {
			if seen++; seen > maxEntries {
				return entries, true, nil
			}
			if strings.HasPrefix(d.Name(), ours) {
				continue
			}
			info, err := d.Info()
			if errors.Is(err, fs.ErrNotExist) {
				continue // deleted in the meantime
			}
			e := Entry{Name: d.Name(), Damaged: !utf8.ValidString(d.Name()), Kind: Other, Link: d.Type() == fs.ModeSymlink}
			if err == nil && e.Link {
				if err := ctx.Err(); err != nil {
					return nil, false, err
				}
				if left <= 0 {
					entries = append(entries, e)
					continue
				}
				start := time.Now()
				info, err = t.root.Stat(path.Join(name, d.Name()))
				left -= time.Since(start)
			}
			if err == nil {
				e.Kind, e.Changed = kind(info), info.ModTime()
				if e.Kind == File {
					e.Size = info.Size()
				}
			}
			entries = append(entries, e)
		}
	}
}

func kind(info fs.FileInfo) Kind {
	switch {
	case info.IsDir():
		return Folder
	case info.Mode().IsRegular():
		return File
	}
	return Other
}

// Read opens a file for reading. A pipe or a device is refused, and never waited for.
func (t *Tree) Read(file string) (*os.File, fs.FileInfo, error) {
	name, err := clean(file)
	if err != nil {
		return nil, nil, err
	}
	// Opening some devices already does something, so look first.
	info, err := t.root.Stat(name)
	if err != nil {
		return nil, nil, translate(err)
	}
	if kind(info) != File {
		return nil, nil, ErrNotAFile
	}
	// Somebody may have put a pipe in its place since. Without O_NONBLOCK, opening it waits forever.
	f, err := t.root.OpenFile(name, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, translate(err)
	}
	if info, err = f.Stat(); err == nil && kind(info) != File {
		err = ErrNotAFile
	}
	if err == nil {
		_, err = t.where(f)
	}
	if err != nil {
		_ = f.Close()
		return nil, nil, translate(err)
	}
	return f, info, nil
}

// MakeFolder makes one folder. It gets the group and the rights of the folder
// that it is in, so everybody who uses that one can use the new one too.
func (t *Tree) MakeFolder(folder string) error {
	parent, name, err := t.parent(folder)
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	if err := newName(name); err != nil {
		return err
	}
	// Whoever may write in the parent can swap everything in it at any moment. So the folder is
	// made and gets its rights inside another one, which only this person can enter.
	hidden := ours + "new-" + rand.Text()
	if err := unix.Mkdirat(int(parent.Fd()), hidden, 0o700); err != nil {
		return translate(err)
	}
	remove := func() { _ = unix.Unlinkat(int(parent.Fd()), hidden, unix.AT_REMOVEDIR) } // only an empty folder
	defer remove()
	if err := makeInside(parent, hidden, name); err != nil {
		return translate(err)
	}
	remove()
	return flush(parent)
}

// makeInside makes a folder in the hidden one, and moves it to its place in parent.
func makeInside(parent *os.File, hidden, name string) error {
	inner, err := openFolder(parent, hidden)
	if err != nil {
		return err
	}
	defer func() { _ = inner.Close() }()
	if err := private(inner); err != nil {
		return err
	}
	if err := unix.Mkdirat(int(inner.Fd()), "new", 0o700); err != nil {
		return err
	}
	if err := finish(inner, parent, name); err != nil {
		_ = unix.Unlinkat(int(inner.Fd()), "new", unix.AT_REMOVEDIR)
		return err
	}
	return nil
}

// finish gives the folder "new" in inner its rights, and moves it to its place.
func finish(inner, parent *os.File, name string) error {
	made, err := openFolder(inner, "new")
	if err != nil {
		return err
	}
	defer func() { _ = made.Close() }()
	if err := like(made, parent); err != nil {
		return err
	}
	if err := flush(made); err != nil {
		return err
	}
	return unix.Renameat2(int(inner.Fd()), "new", int(parent.Fd()), name, unix.RENAME_NOREPLACE)
}

func openFolder(in *os.File, name string) (*os.File, error) {
	fd, err := unix.Openat(int(in.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

// private refuses a folder that somebody else can enter: one that was put there
// by them, or on a disk without rights, such as most USB sticks.
func private(folder *os.File) error {
	var st unix.Stat_t
	if err := unix.Fstat(int(folder.Fd()), &st); err != nil {
		return err
	}
	if int(st.Uid) != os.Geteuid() || st.Mode&0o077 != 0 {
		return ErrNotPossible
	}
	return nil
}

// like gives a new folder the group and the rights of the folder that it goes into.
func like(made, parent *os.File) error {
	for _, f := range []*os.File{parent, made} {
		if listed, err := hasList(f); err != nil {
			return err
		} else if listed {
			// The group in the mode is then the most that anybody on the list can have. Copied,
			// it would give the group rights that it doesn't have. So it stays private.
			return made.Chmod(0o700)
		}
	}
	info, err := parent.Stat()
	if err != nil {
		return err
	}
	mode := info.Mode() & (fs.ModePerm | fs.ModeSetgid | fs.ModeSticky)
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		err := unix.Fchown(int(made.Fd()), -1, int(st.Gid))
		if errors.Is(err, unix.EPERM) {
			// Somebody who may write here isn't always in the group. It keeps their own
			// group then, and that one must not get rights that were meant for another.
			// The members of the other group are like everybody else now, and must not get more either.
			mode &^= fs.ModeSetgid | (0o007 &^ (mode >> 3)) | 0o070
		} else if err != nil {
			return err
		}
	}
	return made.Chmod(mode | 0o700) // the person can always use it
}

// hasList says whether a folder has an access list (ACL), for itself or for what is made in it.
func hasList(folder *os.File) (bool, error) {
	for _, name := range []string{"system.posix_acl_access", "system.posix_acl_default"} {
		_, err := unix.Fgetxattr(int(folder.Fd()), name, nil)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, unix.ENODATA) && !errors.Is(err, unix.ENOTSUP) {
			return false, err
		}
	}
	return false, nil
}

// Move renames a file or a folder, or puts it into another folder. It never
// replaces anything, and never copies: that takes time and needs progress.
func (t *Tree) Move(from, to string) error {
	source, old, err := t.parent(from)
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()
	dest, name, err := t.parent(to)
	if err != nil {
		return err
	}
	defer func() { _ = dest.Close() }()
	if err := newName(name); err != nil {
		return err
	}
	// Both folders were opened through os.Root, and both names are single names, so nothing leads outside.
	err = unix.Renameat2(int(source.Fd()), old, int(dest.Fd()), name, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EINVAL) && strings.HasPrefix(path.Clean(to)+"/", path.Clean(from)+"/") {
		return ErrIntoItself
	}
	if err != nil {
		return translate(err)
	}
	return errors.Join(flush(dest), flush(source))
}

// parent opens the folder that a path is in, and returns the last name of the
// path. Something is changed there, so it must be exactly what was asked for.
func (t *Tree) parent(p string) (*os.File, string, error) {
	// JSON replaces everything that isn't valid UTF-8 with RuneError. The path
	// can then lead to another file, which is really called that.
	if strings.ContainsRune(p, utf8.RuneError) {
		return nil, "", ErrBadName
	}
	p, err := clean(p)
	if err != nil {
		return nil, "", err
	}
	if p == "." {
		return nil, "", ErrBadName // the top folder itself
	}
	dir, err := t.folder(path.Dir(p))
	return dir, path.Base(p), err
}

func (t *Tree) folder(name string) (*os.File, error) {
	dir, _, err := t.folderWhere(name)
	return dir, err
}

func (t *Tree) folderWhere(name string) (*os.File, string, error) {
	dir, err := t.root.OpenFile(name, os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, "", translate(err)
	}
	canon, err := t.where(dir)
	if err != nil {
		_ = dir.Close()
		return nil, "", err
	}
	return dir, canon, nil
}

// where returns the path of something open, without any links in it. It
// refuses what belongs to acasa, also when a link led there.
func (t *Tree) where(f *os.File) (string, error) {
	top, err := t.root.Open(".")
	if err != nil {
		return "", err
	}
	defer func() { _ = top.Close() }()
	base, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", top.Fd()))
	if err != nil {
		return "", err
	}
	full, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", f.Fd()))
	if err != nil {
		return "", err
	}
	if full == base {
		return ".", nil
	}
	inside, ok := strings.CutPrefix(full, strings.TrimSuffix(base, "/")+"/")
	if !ok {
		return "", ErrOutside // moved away since it was opened
	}
	return clean(inside)
}

// clean checks a path that an app sent. "" is the top folder.
func clean(p string) (string, error) {
	if p == "" {
		return ".", nil
	}
	if !filepath.IsLocal(p) || strings.ContainsRune(p, 0) {
		return "", ErrBadName
	}
	for part := range strings.SplitSeq(p, "/") {
		if strings.HasPrefix(part, ours) {
			return "", ErrBadName
		}
	}
	return path.Clean(p), nil
}

// newName refuses names that no app could show.
func newName(name string) error {
	if strings.ContainsFunc(name, unicode.IsControl) {
		return ErrBadName
	}
	return nil
}

// fsync writes a file or a folder to the disk. A test looks at when that happens.
var fsync = (*os.File).Sync

// flush writes a folder to the disk, so that a change survives a power cut.
func flush(dir *os.File) error {
	err := fsync(dir)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOTSUP) {
		return nil // some file systems can't, and have no better way
	}
	return err
}
