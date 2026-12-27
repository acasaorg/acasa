package files

import (
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// A copy is made in the same folder as uploads: private, on the disk of the
// target, and in a place where a later worker finds what was cut off. First a
// description says on which disk it is.
const (
	copyEnd        = ".copy"
	descriptionEnd = ".copying"
)

// discardTime is how long a stopping worker cleans up. The next one does the rest.
const discardTime = 5 * time.Second

type stagedCopy struct {
	tree        *Tree
	id          string
	dir, index  *os.File
	description *os.File // locked, so that no other worker takes this copy for a leftover
	dev         uint64
	closeIndex  func()
}

func (c *stagedCopy) item() string { return c.id + copyEnd }

// newCopy prepares a copy that will go into dstParent.
func (t *Tree) newCopy(dstParent *os.File, to string, size int64) (made *stagedCopy, err error) {
	subvolRel, subvolDir, dev, err := t.subvolumeRoot(dstParent)
	if err != nil {
		return nil, err
	}
	defer func() { _ = subvolDir.Close() }()
	c := &stagedCopy{tree: t, id: rand.Text(), dev: dev, closeIndex: func() {}}
	if c.dir, err = ownFolder(subvolDir, dev, uploadsDirName, true); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			c.discard()
		}
	}()
	if err := checkFreeSpace(c.dir, size); err != nil {
		return nil, err
	}
	if c.index, c.closeIndex, err = t.openUploadIndexDir(subvolRel, c.dir, true); err != nil {
		c.closeIndex = func() {}
		return nil, err
	}
	name := c.id + descriptionEnd
	if err := writeUploadMeta(c.index, name, uploadMeta{ID: c.id, DestPath: to, Subvolume: subvolRel, Size: size}); err != nil {
		return nil, translate(err)
	}
	if c.description, err = lockFile(c.index, name); err != nil {
		return nil, translate(err)
	}
	return c, translate(flush(c.index))
}

// lockFile fails with EAGAIN when another worker, or another request of this one, holds the lock.
func lockFile(dir *os.File, name string) (*os.File, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

// discard removes the copy, unless it was moved into place, and then its
// description. If the first fails, the description stays for the next try.
func (c *stagedCopy) discard() {
	if c.description != nil {
		ctx, cancel := context.Background(), context.CancelFunc(func() {})
		if c.tree.ctx.Err() != nil {
			ctx, cancel = context.WithTimeout(ctx, discardTime)
		}
		err := removeAt(ctx, c.dir, c.item(), c.dev)
		cancel()
		if err == nil {
			err = removeFile(c.index, c.id+descriptionEnd)
		}
		if err != nil {
			slog.Warn("a copy could not be cleaned up yet", "error", err)
		}
		_ = c.description.Close()
	}
	c.closeIndex()
	_ = c.dir.Close()
}

// tidyCopy removes what a copy left behind when its worker was killed or lost its power.
func (t *Tree) tidyCopy(ctx context.Context, index *os.File, id string) error {
	description, err := lockFile(index, id+descriptionEnd)
	if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.ENOENT) {
		return nil // it goes on right now, or has just ended
	}
	if err != nil {
		return translate(err)
	}
	defer func() { _ = description.Close() }()
	_, dir, _, closeDirs, err := t.openUploadDirs(id, descriptionEnd)
	if err != nil {
		// Its disk may only be missing for now. After some days nothing will come back.
		if old, oldErr := unusedFor(index, id+descriptionEnd, uploadRetention); oldErr != nil || !old {
			return oldErr
		}
		return removeFile(index, id+descriptionEnd)
	}
	defer closeDirs()
	var st unix.Stat_t
	if err := unix.Fstat(int(dir.Fd()), &st); err != nil {
		return translate(err)
	}
	if err := removeAt(ctx, dir, id+copyEnd, st.Dev); err != nil {
		return translate(err)
	}
	return removeFile(index, id+descriptionEnd)
}

// begin starts work that Close waits for. Its context ends when Close is called.
func (t *Tree) begin(ctx context.Context) (context.Context, func(), error) {
	t.thumbMu.RLock() // Close holds it while it sets closed
	defer t.thumbMu.RUnlock()
	if t.closed {
		return nil, nil, fs.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	t.working.Add(1)
	ctx, cancel := context.WithCancel(ctx)
	forget := context.AfterFunc(t.ctx, cancel)
	return ctx, func() { forget(); cancel(); t.working.Done() }, nil
}
