package files

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/bits"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/acasaorg/acasa/internal/thumbs"
)

const (
	uploadsDirName     = ours + "uploads"
	tusVersion         = "1.0.0"
	tusExtensions      = "creation,creation-with-upload,termination"
	maxUploadMetaSize  = 8 << 10
	maxActiveUploads   = 256
	uploadCopyBufBytes = 64 << 10
)

// uploadFreeReserve is the minimum free space left on disk after an upload.
// Smaller in tests.
var uploadFreeReserve uint64 = 16 << 20

// Upload-specific refusal errors.
var (
	ErrOffsetMismatch   = &Error{"offset_mismatch"}
	ErrIncompleteUpload = &Error{"incomplete_upload"}
	ErrUploadTooLarge   = &Error{"upload_too_large"}
	ErrUploadPreempted  = &Error{"upload_preempted"}
	ErrTooManyUploads   = &Error{"too_many_uploads"}
)

type uploadMeta struct {
	ID        string `json:"id"`
	DestPath  string `json:"dest_path"`
	Subvolume string `json:"subvolume"`
	Size      int64  `json:"size"`
}

// UploadInfo describes the state of one resumable upload.
type UploadInfo struct {
	ID        string
	DestPath  string
	Subvolume string
	Size      int64
	Offset    int64
	Finished  bool
}

type uploadLockEntry struct {
	cancel context.CancelFunc
	abort  func() // unblocks stalled r.Body.Read on HTTP conn (C1)
	done   chan struct{}
}

// uploadManager tracks single-writer locks for active uploads belonging to one
// Tree (one Linux user). Persistent upload index metadata lives on disk in the
// user's own verified top-level .acasa-uploads/<uid> directory (C2).
type uploadManager struct {
	mu    sync.Mutex
	locks map[string]*uploadLockEntry
}

func newUploadManager() *uploadManager {
	return &uploadManager{
		locks: make(map[string]*uploadLockEntry),
	}
}

// acquire ends any previous connection writing id (invoking both cancel and
// abort so a stalled HTTP reader unblocks immediately), waits for it to exit,
// and installs the new writer's lock.
func (m *uploadManager) acquire(ctx context.Context, id string, abort func()) (context.Context, func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		m.mu.Lock()
		prev := m.locks[id]
		if prev == nil {
			wctx, cancel := context.WithCancel(ctx)
			entry := &uploadLockEntry{cancel: cancel, abort: abort, done: make(chan struct{})}
			m.locks[id] = entry
			m.mu.Unlock()
			release := func() {
				cancel()
				m.mu.Lock()
				if m.locks[id] == entry {
					delete(m.locks, id)
				}
				m.mu.Unlock()
				close(entry.done)
			}
			return wctx, release, nil
		}
		// Preempt the stale writer immediately (e.g. phone switched networks).
		prev.cancel()
		prevAbort := prev.abort
		waitCh := prev.done
		m.mu.Unlock()

		if prevAbort != nil {
			prevAbort()
		}
		select {
		case <-waitCh:
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
}

func (t *Tree) uploads() *uploadManager {
	t.uploadOnce.Do(func() {
		t.uploadMgr = newUploadManager()
	})
	return t.uploadMgr
}

// CreateUpload validates destination path, write access, active upload cap, and
// free space; creates a staged .part in the destination subvolume's verified
// .acasa-uploads/<uid> folder and persists metadata in the user's top-level
// verified .acasa-uploads/<uid> index so restarts never lose shared-subvolume uploads.
func (t *Tree) CreateUpload(destPath string, size int64) (UploadInfo, error) {
	if size < 0 {
		return UploadInfo{}, ErrBadName
	}
	destParent, destName, err := t.parent(destPath)
	if err != nil {
		return UploadInfo{}, err
	}
	defer func() { _ = destParent.Close() }()
	if err := newName(destName); err != nil {
		return UploadInfo{}, err
	}
	// I4: Fail fast if this person cannot write to destParent.
	if err := unix.Faccessat(int(destParent.Fd()), ".", unix.W_OK, unix.AT_EACCESS); err != nil {
		return UploadInfo{}, translate(err)
	}
	parentRel, err := t.where(destParent)
	if err != nil {
		return UploadInfo{}, err
	}

	subvolRel, subvolDir, subvolDev, err := t.uploadSubvolumeRoot(destParent)
	if err != nil {
		return UploadInfo{}, err
	}
	defer func() { _ = subvolDir.Close() }()

	stageDir, err := openUploadsDir(subvolDir, subvolDev, true)
	if err != nil {
		return UploadInfo{}, err
	}
	defer func() { _ = stageDir.Close() }()

	if err := checkFreeSpace(stageDir, size); err != nil {
		return UploadInfo{}, err
	}

	// Open the person's top-level upload index dir (same as stageDir when subvolRel == ".").
	indexDir, closeIndex, err := t.openUploadIndexDir(subvolRel, stageDir, true)
	if err != nil {
		return UploadInfo{}, err
	}
	defer closeIndex()

	if err := enforceActiveUploadCap(indexDir); err != nil {
		return UploadInfo{}, err
	}

	canonDest := destName
	if parentRel != "." {
		canonDest = parentRel + "/" + destName
	}
	id := rand.Text()
	meta := uploadMeta{
		ID:        id,
		DestPath:  canonDest,
		Subvolume: subvolRel,
		Size:      size,
	}

	partName := id + ".part"
	metaName := id + ".json"
	partFD, err := unix.Openat(int(stageDir.Fd()), partName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return UploadInfo{}, translate(err)
	}
	partFile := os.NewFile(uintptr(partFD), partName)
	if err := errors.Join(partFile.Sync(), partFile.Close()); err != nil {
		_ = unix.Unlinkat(int(stageDir.Fd()), partName, 0)
		return UploadInfo{}, translate(err)
	}
	if err := writeUploadMeta(indexDir, metaName, meta); err != nil {
		_ = unix.Unlinkat(int(stageDir.Fd()), partName, 0)
		return UploadInfo{}, translate(err)
	}
	if err := errors.Join(flush(stageDir), flush(indexDir)); err != nil {
		_ = unix.Unlinkat(int(stageDir.Fd()), partName, 0)
		_ = unix.Unlinkat(int(indexDir.Fd()), metaName, 0)
		return UploadInfo{}, translate(err)
	}

	return UploadInfo{
		ID:        id,
		DestPath:  canonDest,
		Subvolume: subvolRel,
		Size:      size,
		Offset:    0,
	}, nil
}

// UploadStatus returns the current offset and size of upload id.
func (t *Tree) UploadStatus(id string) (UploadInfo, error) {
	if !validUploadID(id) {
		return UploadInfo{}, ErrBadName
	}
	indexDir, stageDir, meta, closeDirs, err := t.openUploadDirs(id)
	if err != nil {
		return UploadInfo{}, err
	}
	_ = indexDir
	defer closeDirs()

	var st unix.Stat_t
	if err := unix.Fstatat(int(stageDir.Fd()), id+".part", &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return UploadInfo{}, translate(err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return UploadInfo{}, ErrNotPossible
	}
	return UploadInfo{
		ID:        meta.ID,
		DestPath:  meta.DestPath,
		Subvolume: meta.Subvolume,
		Size:      meta.Size,
		Offset:    st.Size,
	}, nil
}

// WriteUploadChunk appends bytes from body at expectedOffset under the
// single-writer per-upload lock.
func (t *Tree) WriteUploadChunk(ctx context.Context, id string, expectedOffset int64, body io.Reader) (UploadInfo, error) {
	return t.writeUploadChunk(ctx, id, expectedOffset, -1, body, nil)
}

func (t *Tree) writeUploadChunk(ctx context.Context, id string, expectedOffset, contentLen int64, body io.Reader, abort func()) (UploadInfo, error) {
	if !validUploadID(id) || expectedOffset < 0 {
		return UploadInfo{}, ErrBadName
	}
	wctx, release, err := t.uploads().acquire(ctx, id, abort)
	if err != nil {
		return UploadInfo{}, err
	}
	defer release()

	indexDir, stageDir, meta, closeDirs, err := t.openUploadDirs(id)
	if err != nil {
		return UploadInfo{}, err
	}
	defer closeDirs()

	partName := id + ".part"
	partFile, st, err := openPartFile(stageDir, partName)
	if err != nil {
		return UploadInfo{}, err
	}
	defer func() { _ = partFile.Close() }()

	if st.Size != expectedOffset {
		return UploadInfo{ID: id, DestPath: meta.DestPath, Subvolume: meta.Subvolume, Size: meta.Size, Offset: st.Size}, ErrOffsetMismatch
	}

	remaining := meta.Size - st.Size
	if remaining < 0 {
		return UploadInfo{}, ErrNotPossible
	}
	// C4: Upfront Content-Length rejection leaves disk completely untouched.
	if contentLen > remaining {
		return UploadInfo{ID: id, DestPath: meta.DestPath, Subvolume: meta.Subvolume, Size: meta.Size, Offset: st.Size}, ErrUploadTooLarge
	}
	if _, err := partFile.Seek(st.Size, io.SeekStart); err != nil {
		return UploadInfo{}, translate(err)
	}

	written, copyErr := copyChunk(wctx, partFile, body, remaining)
	if copyErr != nil {
		if errors.Is(copyErr, ErrDiskFull) {
			// Rule: delete the unfinished part when the disk fills up anyway.
			_ = partFile.Close()
			_ = unix.Unlinkat(int(stageDir.Fd()), partName, 0)
			_ = unix.Unlinkat(int(indexDir.Fd()), id+".json", 0)
			_ = flush(stageDir)
			_ = flush(indexDir)
			return UploadInfo{}, ErrDiskFull
		}
		if errors.Is(copyErr, ErrUploadTooLarge) {
			// C4: Truncate back to expectedOffset so refused oversized request mutates nothing.
			_ = partFile.Truncate(expectedOffset)
			_ = partFile.Sync()
			return UploadInfo{ID: id, DestPath: meta.DestPath, Subvolume: meta.Subvolume, Size: meta.Size, Offset: expectedOffset}, ErrUploadTooLarge
		}
		// I5: Flush any bytes written before disconnect/preemption.
		if written > 0 {
			_ = partFile.Sync()
		}
		if wctx.Err() != nil && ctx.Err() == nil {
			return UploadInfo{ID: id, DestPath: meta.DestPath, Subvolume: meta.Subvolume, Size: meta.Size, Offset: st.Size + written}, ErrUploadPreempted
		}
		if ctx.Err() != nil {
			return UploadInfo{}, ctx.Err()
		}
		return UploadInfo{}, copyErr
	}

	if err := partFile.Sync(); err != nil {
		if errors.Is(translate(err), ErrDiskFull) {
			_ = partFile.Close()
			_ = unix.Unlinkat(int(stageDir.Fd()), partName, 0)
			_ = unix.Unlinkat(int(indexDir.Fd()), id+".json", 0)
			_ = flush(stageDir)
			_ = flush(indexDir)
			return UploadInfo{}, ErrDiskFull
		}
		return UploadInfo{}, translate(err)
	}

	newOffset := st.Size + written
	info := UploadInfo{
		ID:        meta.ID,
		DestPath:  meta.DestPath,
		Subvolume: meta.Subvolume,
		Size:      meta.Size,
		Offset:    newOffset,
	}
	if newOffset == meta.Size {
		if _, err := t.finalizeLocked(indexDir, stageDir, partFile, meta, "", false); err != nil {
			return info, err
		}
		info.Finished = true
	}
	return info, nil
}

// FinishUpload moves an already-complete staged upload into place at
// overrideDest (or its original DestPath if empty), re-checking exact staged
// size against the announced Upload-Length before moving. overrideDest and
// replace cannot be combined (I2). Unless replace is true, it uses
// RENAME_NOREPLACE and never overwrites an existing file.
func (t *Tree) FinishUpload(ctx context.Context, id, overrideDest string, replace bool) (UploadInfo, error) {
	if !validUploadID(id) {
		return UploadInfo{}, ErrBadName
	}
	if overrideDest != "" && replace {
		return UploadInfo{}, ErrBadName
	}
	_, release, err := t.uploads().acquire(ctx, id, nil)
	if err != nil {
		return UploadInfo{}, err
	}
	defer release()

	indexDir, stageDir, meta, closeDirs, err := t.openUploadDirs(id)
	if err != nil {
		return UploadInfo{}, err
	}
	defer closeDirs()

	partFile, st, err := openPartFile(stageDir, id+".part")
	if err != nil {
		return UploadInfo{}, err
	}
	defer func() { _ = partFile.Close() }()

	canonDest, err := t.finalizeLocked(indexDir, stageDir, partFile, meta, overrideDest, replace)
	if err != nil {
		return UploadInfo{ID: meta.ID, DestPath: meta.DestPath, Subvolume: meta.Subvolume, Size: meta.Size, Offset: st.Size}, err
	}
	return UploadInfo{
		ID:        meta.ID,
		DestPath:  canonDest,
		Subvolume: meta.Subvolume,
		Size:      meta.Size,
		Offset:    meta.Size,
		Finished:  true,
	}, nil
}

// CancelUpload stops any in-flight writer for id and removes its staged files.
func (t *Tree) CancelUpload(ctx context.Context, id string) error {
	if !validUploadID(id) {
		return ErrBadName
	}
	_, release, err := t.uploads().acquire(ctx, id, nil)
	if err != nil {
		return err
	}
	defer release()

	indexDir, stageDir, _, closeDirs, err := t.openUploadDirs(id)
	if err != nil {
		return err
	}
	defer closeDirs()

	_ = unix.Unlinkat(int(stageDir.Fd()), id+".part", 0)
	_ = unix.Unlinkat(int(indexDir.Fd()), id+".json", 0)
	return errors.Join(flush(stageDir), flush(indexDir))
}

// finalizeLocked verifies exact staged size and matching st_dev, rejects
// non-regular replace targets, applies destination group/rights before moving,
// flushes file + folders, and removes index metadata.
func (t *Tree) finalizeLocked(indexDir, stageDir, partFile *os.File, meta uploadMeta, overrideDest string, replace bool) (string, error) {
	// Rule: nothing is moved into place before its size matches the announced one.
	var st unix.Stat_t
	if err := unix.Fstat(int(partFile.Fd()), &st); err != nil {
		return "", translate(err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return "", ErrNotPossible
	}
	if st.Size != meta.Size {
		return "", ErrIncompleteUpload
	}

	destPath := meta.DestPath
	if overrideDest != "" {
		destPath = overrideDest
	}
	destParent, destName, err := t.parent(destPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = destParent.Close() }()
	if err := newName(destName); err != nil {
		return "", err
	}
	parentRel, err := t.where(destParent)
	if err != nil {
		return "", err
	}

	// I2: Check same st_dev BEFORE mutating partFile permissions/group!
	var stageSt, destSt unix.Stat_t
	if err := unix.Fstat(int(stageDir.Fd()), &stageSt); err != nil {
		return "", translate(err)
	}
	if err := unix.Fstat(int(destParent.Fd()), &destSt); err != nil {
		return "", translate(err)
	}
	if stageSt.Dev != destSt.Dev {
		return "", ErrOtherDisk
	}

	// I2: When replace=true, refuse replacing symlinks, directories, FIFOs, or devices.
	if replace {
		var cur unix.Stat_t
		if err := unix.Fstatat(int(destParent.Fd()), destName, &cur, unix.AT_SYMLINK_NOFOLLOW); err == nil {
			if cur.Mode&unix.S_IFMT != unix.S_IFREG {
				return "", ErrNotAFile
			}
		} else if !errors.Is(err, unix.ENOENT) {
			return "", translate(err)
		}
	}

	// Rule: a finished upload takes group and rights from its destination, set
	// before the move.
	if err := likeFile(partFile, destParent); err != nil {
		return "", translate(err)
	}
	if err := partFile.Sync(); err != nil {
		revertPartRights(partFile)
		return "", translate(err)
	}

	flags := uint(unix.RENAME_NOREPLACE)
	if replace {
		flags = 0
	}
	if err := unix.Renameat2(int(stageDir.Fd()), meta.ID+".part", int(destParent.Fd()), destName, flags); err != nil {
		revertPartRights(partFile)
		return "", translate(err)
	}
	// Post-mutation: remove metadata and flush (returning raw error on flush failure).
	_ = unix.Unlinkat(int(indexDir.Fd()), meta.ID+".json", 0)
	if err := errors.Join(flush(destParent), flush(stageDir), flush(indexDir)); err != nil {
		return "", err
	}

	canonDest := destName
	if parentRel != "." {
		canonDest = parentRel + "/" + destName
	}
	// Warm the thumbnail cache in the background so opening a folder never waits.
	t.EnqueueThumbnail(canonDest, thumbs.DefaultWidth)
	return canonDest, nil
}

func revertPartRights(file *os.File) {
	_ = unix.Fchown(int(file.Fd()), -1, os.Getegid())
	_ = file.Chmod(0o600)
}

// likeFile gives an uploaded regular file the group and read/write rights of
// its destination folder (without execute or special bits). Checks POSIX ACLs
// on BOTH destParent and file (C3).
func likeFile(file, destParent *os.File) error {
	for _, f := range []*os.File{destParent, file} {
		if listed, err := hasList(f); err != nil {
			return err
		} else if listed {
			_ = unix.Fchown(int(file.Fd()), -1, os.Getegid())
			return file.Chmod(0o600)
		}
	}
	info, err := destParent.Stat()
	if err != nil {
		return err
	}
	// Map parent directory r/w bits (never execute/setuid/setgid/sticky) onto file.
	mode := info.Mode() & 0o0666
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		err := unix.Fchown(int(file.Fd()), -1, int(st.Gid))
		if errors.Is(err, unix.EPERM) {
			mode &^= (0o006 &^ (mode >> 3)) | 0o060
		} else if err != nil {
			return err
		}
	}
	return file.Chmod(mode | 0o600)
}

func openPartFile(stageDir *os.File, partName string) (*os.File, unix.Stat_t, error) {
	// M2: Check regular file before opening, and use O_NONBLOCK so a FIFO can never block.
	var st unix.Stat_t
	if err := unix.Fstatat(int(stageDir.Fd()), partName, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, unix.Stat_t{}, translate(err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, unix.Stat_t{}, ErrNotPossible
	}
	fd, err := unix.Openat(int(stageDir.Fd()), partName, unix.O_RDWR|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, unix.Stat_t{}, translate(err)
	}
	f := os.NewFile(uintptr(fd), partName)
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		_ = f.Close()
		return nil, unix.Stat_t{}, translate(err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		_ = f.Close()
		return nil, unix.Stat_t{}, ErrNotPossible
	}
	return f, st, nil
}

func copyChunk(ctx context.Context, dst *os.File, src io.Reader, remaining int64) (int64, error) {
	if src == nil {
		return 0, nil
	}
	buf := make([]byte, uploadCopyBufBytes)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		readCap := int64(len(buf))
		if remaining-total+1 < readCap {
			readCap = remaining - total + 1
		}
		if readCap <= 0 {
			return total, ErrUploadTooLarge
		}
		n, readErr := src.Read(buf[:readCap])
		if n > 0 {
			if total+int64(n) > remaining {
				return total, ErrUploadTooLarge
			}
			if err := ctx.Err(); err != nil {
				return total, err
			}
			wn, writeErr := dst.Write(buf[:n])
			total += int64(wn)
			if writeErr != nil {
				return total, translate(writeErr)
			}
			if wn != n {
				return total, io.ErrShortWrite
			}
		}
		if errors.Is(readErr, io.EOF) {
			return total, nil
		}
		if readErr != nil {
			return total, readErr
		}
	}
}

func (t *Tree) openUploadIndexDir(subvolRel string, stageDir *os.File, create bool) (*os.File, func(), error) {
	if subvolRel == "." && stageDir != nil {
		return stageDir, func() {}, nil
	}
	topDir, err := t.folder(".")
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = topDir.Close() }()
	var topSt unix.Stat_t
	if err := unix.Fstat(int(topDir.Fd()), &topSt); err != nil {
		return nil, nil, translate(err)
	}
	indexDir, err := openUploadsDir(topDir, topSt.Dev, create)
	if err != nil {
		return nil, nil, err
	}
	return indexDir, func() { _ = indexDir.Close() }, nil
}

// openUploadDirs resolves id solely from the persistent top-level upload index
// (surviving worker restarts for any subvolume, C2) and opens the verified
// staging directory for meta.Subvolume.
func (t *Tree) openUploadDirs(id string) (indexDir, stageDir *os.File, meta uploadMeta, closeAll func(), err error) {
	indexDir, closeIdx, err := t.openUploadIndexDir("", nil, false)
	if err != nil {
		return nil, nil, uploadMeta{}, nil, err
	}
	meta, err = readUploadMeta(indexDir, id)
	if err != nil {
		closeIdx()
		return nil, nil, uploadMeta{}, nil, err
	}
	if meta.Subvolume == "." || meta.Subvolume == "" {
		return indexDir, indexDir, meta, closeIdx, nil
	}
	cleanedSub, err := clean(meta.Subvolume)
	if err != nil {
		closeIdx()
		return nil, nil, uploadMeta{}, nil, ErrNotPossible
	}
	subvolDir, err := t.folder(cleanedSub)
	if err != nil {
		closeIdx()
		return nil, nil, uploadMeta{}, nil, err
	}
	defer func() { _ = subvolDir.Close() }()
	var subSt unix.Stat_t
	if err := unix.Fstat(int(subvolDir.Fd()), &subSt); err != nil {
		closeIdx()
		return nil, nil, uploadMeta{}, nil, translate(err)
	}
	stageDir, err = openUploadsDir(subvolDir, subSt.Dev, false)
	if err != nil {
		closeIdx()
		return nil, nil, uploadMeta{}, nil, err
	}
	return indexDir, stageDir, meta, func() {
		_ = stageDir.Close()
		closeIdx()
	}, nil
}

func enforceActiveUploadCap(indexDir *os.File) error {
	// Duplicate fd so ReadDir starts at offset 0 cleanly without disturbing caller.
	dupFD, err := unix.FcntlInt(indexDir.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return translate(err)
	}
	d := os.NewFile(uintptr(dupFD), "index")
	defer func() { _ = d.Close() }()
	_, _ = unix.Seek(int(d.Fd()), 0, io.SeekStart)

	count := 0
	for {
		entries, err := d.ReadDir(512)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return translate(err)
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".json") {
				count++
				if count >= maxActiveUploads {
					return ErrTooManyUploads
				}
			}
		}
	}
}

// uploadSubvolumeRoot walks up from dir via fd-relative openat("..") (zero
// path TOCTOU, M1) while st_dev matches dir's st_dev and stops at t.root.
func (t *Tree) uploadSubvolumeRoot(dir *os.File) (string, *os.File, uint64, error) {
	top, err := t.root.Open(".")
	if err != nil {
		return "", nil, 0, translate(err)
	}
	defer func() { _ = top.Close() }()

	var topSt, curSt unix.Stat_t
	if err := unix.Fstat(int(top.Fd()), &topSt); err != nil {
		return "", nil, 0, translate(err)
	}
	if err := unix.Fstat(int(dir.Fd()), &curSt); err != nil {
		return "", nil, 0, translate(err)
	}
	targetDev := curSt.Dev

	dupFD, err := unix.FcntlInt(dir.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return "", nil, 0, translate(err)
	}
	bestDir := os.NewFile(uintptr(dupFD), "subvol")
	bestIno := curSt.Ino

	for targetDev != topSt.Dev || bestIno != topSt.Ino {
		candFD, openErr := unix.Openat(int(bestDir.Fd()), "..", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if openErr != nil {
			break
		}
		cand := os.NewFile(uintptr(candFD), "parent")
		var candSt unix.Stat_t
		if statErr := unix.Fstat(int(cand.Fd()), &candSt); statErr != nil || candSt.Dev != targetDev || candSt.Ino == bestIno {
			_ = cand.Close()
			break
		}
		if _, whereErr := t.where(cand); whereErr != nil {
			_ = cand.Close()
			break
		}
		_ = bestDir.Close()
		bestDir = cand
		bestIno = candSt.Ino
	}

	bestRel, err := t.where(bestDir)
	if err != nil {
		_ = bestDir.Close()
		return "", nil, 0, err
	}
	return bestRel, bestDir, targetDev, nil
}

// openUploadsDir verifies .acasa-uploads/<uid> with O_NOFOLLOW, matching st_dev,
// root-or-self non-writable parent (no setuid/setgid/sticky/ACL), and strictly
// 0700 owner-only <uid> (no special bits, no ACL, C3). Only self-creates
// .acasa-uploads when this person owns subvolDir without setgid (I1).
func openUploadsDir(subvolDir *os.File, subvolDev uint64, create bool) (*os.File, error) {
	euid := os.Geteuid()
	var subvolSt unix.Stat_t
	if err := unix.Fstat(int(subvolDir.Fd()), &subvolSt); err != nil {
		return nil, translate(err)
	}
	canCreateBase := create && int(subvolSt.Uid) == euid && subvolSt.Mode&unix.S_ISGID == 0

	base, err := openFolder(subvolDir, uploadsDirName)
	if errors.Is(err, unix.ENOENT) && canCreateBase {
		if mkErr := unix.Mkdirat(int(subvolDir.Fd()), uploadsDirName, 0o700); mkErr != nil && !errors.Is(mkErr, unix.EEXIST) {
			return nil, translate(mkErr)
		}
		if err := flush(subvolDir); err != nil {
			return nil, translate(err)
		}
		base, err = openFolder(subvolDir, uploadsDirName)
	}
	if err != nil {
		if errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
			return nil, ErrNotPossible
		}
		return nil, translate(err)
	}
	defer func() { _ = base.Close() }()

	var baseSt unix.Stat_t
	if err := unix.Fstat(int(base.Fd()), &baseSt); err != nil {
		return nil, translate(err)
	}
	if baseSt.Dev != subvolDev || (baseSt.Uid != 0 && int(baseSt.Uid) != euid) || baseSt.Mode&(unix.S_ISUID|unix.S_ISGID|unix.S_ISVTX|0o022) != 0 {
		return nil, ErrNotPossible
	}
	if listed, err := hasList(base); err != nil || listed {
		return nil, ErrNotPossible
	}

	uidStr := strconv.Itoa(euid)
	uidDir, err := openFolder(base, uidStr)
	if errors.Is(err, unix.ENOENT) && create && int(baseSt.Uid) == euid {
		if mkErr := unix.Mkdirat(int(base.Fd()), uidStr, 0o700); mkErr != nil && !errors.Is(mkErr, unix.EEXIST) {
			return nil, translate(mkErr)
		}
		if err := flush(base); err != nil {
			return nil, translate(err)
		}
		uidDir, err = openFolder(base, uidStr)
	}
	if err != nil {
		if errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
			return nil, ErrNotPossible
		}
		return nil, translate(err)
	}
	if err := private(uidDir); err != nil {
		_ = uidDir.Close()
		return nil, translate(err)
	}
	var uidSt unix.Stat_t
	if err := unix.Fstat(int(uidDir.Fd()), &uidSt); err != nil {
		_ = uidDir.Close()
		return nil, translate(err)
	}
	if uidSt.Dev != subvolDev || uidSt.Mode&(unix.S_ISUID|unix.S_ISGID|unix.S_ISVTX) != 0 {
		_ = uidDir.Close()
		return nil, ErrNotPossible
	}
	if listed, err := hasList(uidDir); err != nil || listed {
		_ = uidDir.Close()
		return nil, ErrNotPossible
	}
	return uidDir, nil
}

func checkFreeSpace(dir *os.File, size int64) error {
	var fsSt unix.Statfs_t
	if err := unix.Fstatfs(int(dir.Fd()), &fsSt); err != nil {
		return translate(err)
	}
	unit := fsSt.Frsize
	if unit <= 0 {
		unit = fsSt.Bsize
	}
	if unit <= 0 {
		return ErrNotPossible
	}
	hi, avail := bits.Mul64(fsSt.Bavail, uint64(unit))
	if hi > 0 {
		return nil // > 16 EiB available
	}
	need := uint64(size) //nolint:gosec // size >= 0 verified by caller
	if avail < uploadFreeReserve || need > avail-uploadFreeReserve {
		return ErrDiskFull
	}
	return nil
}

func writeUploadMeta(indexDir *os.File, name string, meta uploadMeta) error {
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	if len(raw) > maxUploadMetaSize {
		return ErrBadName
	}
	fd, err := unix.Openat(int(indexDir.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), name)
	_, writeErr := f.Write(raw)
	syncErr := f.Sync()
	closeErr := f.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		_ = unix.Unlinkat(int(indexDir.Fd()), name, 0)
		return err
	}
	return nil
}

func readUploadMeta(indexDir *os.File, id string) (uploadMeta, error) {
	name := id + ".json"
	fd, err := unix.Openat(int(indexDir.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return uploadMeta{}, translate(err)
	}
	f := os.NewFile(uintptr(fd), name)
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return uploadMeta{}, translate(err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxUploadMetaSize {
		return uploadMeta{}, ErrNotPossible
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxUploadMetaSize+1))
	if err != nil || len(raw) > maxUploadMetaSize {
		return uploadMeta{}, ErrNotPossible
	}
	var meta uploadMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return uploadMeta{}, ErrNotPossible
	}
	if meta.ID != id || meta.DestPath == "" || meta.Size < 0 {
		return uploadMeta{}, ErrNotPossible
	}
	return meta, nil
}

func validUploadID(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		isUpper := c >= 'A' && c <= 'Z'
		isDigit := c >= '0' && c <= '9'
		if !isUpper && !isDigit {
			return false
		}
	}
	return true
}

// parseTusMetadata strictly decodes one or more tus Upload-Metadata headers:
// unique non-empty ASCII keys (no spaces/commas), no empty pairs, valid base64 values (I6).
func parseTusMetadata(headers []string) (map[string]string, error) {
	out := make(map[string]string)
	var nonEmpty []string
	for _, h := range headers {
		if strings.TrimSpace(h) != "" {
			nonEmpty = append(nonEmpty, h)
		}
	}
	if len(nonEmpty) == 0 {
		return out, nil
	}
	joined := strings.Join(nonEmpty, ",")
	for pair := range strings.SplitSeq(joined, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			return nil, ErrBadName
		}
		key, encoded, hasVal := strings.Cut(pair, " ")
		if !validTusMetaKey(key) {
			return nil, ErrBadName
		}
		if _, dup := out[key]; dup {
			return nil, ErrBadName
		}
		if !hasVal {
			out[key] = ""
			continue
		}
		if strings.ContainsAny(encoded, " \t") {
			return nil, ErrBadName
		}
		dec, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || !utf8.Valid(dec) {
			return nil, ErrBadName
		}
		out[key] = string(dec)
	}
	return out, nil
}

func validTusMetaKey(key string) bool {
	if key == "" {
		return false
	}
	for i := range len(key) {
		c := key[i]
		if c <= 0x20 || c >= 0x7f || c == ',' {
			return false
		}
	}
	return true
}

func isTusPatchMediaType(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	mt, params, err := mime.ParseMediaType(raw)
	return err == nil && mt == "application/offset+octet-stream" && len(params) == 0
}

func setTusHeaders(w http.ResponseWriter) {
	w.Header().Set("Tus-Resumable", tusVersion)
	w.Header().Set("Tus-Version", tusVersion)
	w.Header().Set("Tus-Extension", tusExtensions)
	w.Header().Set("Cache-Control", "no-store")
}

func requireTusResumable(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Tus-Resumable") != tusVersion {
		setTusHeaders(w)
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusPreconditionFailed)
			return false
		}
		answer(w, http.StatusPreconditionFailed, map[string]string{"code": "unsupported_tus_version"})
		return false
	}
	return true
}
