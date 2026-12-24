package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

const (
	stagingParentDir = ".acasa-uploads"
	trashParentDir   = ".acasa-trash"
	// Keep a safety cushion of free bytes when accepting uploads.
	freeSpaceBufferBytes = 64 << 20 // 64 MiB
	maxFileNameBytes     = 255
)

var uploadIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ConflictMode decides what UploadManager.Finish does when dstName already exists.
type ConflictMode int

const (
	// ConflictFail refuses to move the file if the destination name is taken.
	ConflictFail ConflictMode = iota
	// ConflictKeepBoth picks a unique "<stem> (N)<ext>" name when taken.
	ConflictKeepBoth
	// ConflictReplace atomically replaces the existing file when explicitly confirmed.
	ConflictReplace
)

// StagingPolicy controls how OpenStagingDir validates the staging directory
// chain before trusting it for an upload.
type StagingPolicy struct {
	ParentOwnerUID int // 0 (root) in production
	UserUID        int // os.Getuid()
}

// DefaultStagingPolicy returns the production staging ownership policy.
func DefaultStagingPolicy() StagingPolicy {
	return StagingPolicy{ParentOwnerUID: 0, UserUID: os.Getuid()}
}

// OpenStagingDir opens <root>/.acasa-uploads/<uid> without following symlinks,
// verifying that both directories are real directories on the same filesystem
// device as root, with the expected owner and permissions (strict mode 0700 on
// <uid> with no special bits). The caller keeps the returned handle open for
// the duration of the upload.
func OpenStagingDir(root *os.Root, policy StagingPolicy) (*os.File, error) {
	rootDir, err := openDirRoot(root, ".")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rootDir.Close() }()

	rootStat, err := fstatFile(rootDir)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrStagingUntrusted, err)
	}

	parentFD, err := openDirAtNoFollow(rootDir, stagingParentDir)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrStagingUntrusted, err)
	}
	defer func() { _ = unix.Close(parentFD) }()

	var parentStat unix.Stat_t
	if err := unix.Fstat(parentFD, &parentStat); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrStagingUntrusted, err)
	}
	if parentStat.Mode&unix.S_IFMT != unix.S_IFDIR {
		return nil, fmt.Errorf("%w: %s is not a directory", ErrStagingUntrusted, stagingParentDir)
	}
	if parentStat.Dev != rootStat.Dev {
		return nil, fmt.Errorf("%w: %s is on a different device", ErrStagingUntrusted, stagingParentDir)
	}
	if int(parentStat.Uid) != policy.ParentOwnerUID {
		return nil, fmt.Errorf("%w: %s uid=%d want %d", ErrStagingUntrusted, stagingParentDir, parentStat.Uid, policy.ParentOwnerUID)
	}
	if parentStat.Mode&0o6022 != 0 {
		return nil, fmt.Errorf("%w: %s must not be group/world-writable or setuid/setgid", ErrStagingUntrusted, stagingParentDir)
	}

	userDirName := strconv.Itoa(policy.UserUID)
	userFD, err := unix.Openat(parentFD, userDirName, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrStagingUntrusted, err)
	}
	var userStat unix.Stat_t
	if err := unix.Fstat(userFD, &userStat); err != nil {
		_ = unix.Close(userFD)
		return nil, fmt.Errorf("%w: %w", ErrStagingUntrusted, err)
	}
	if userStat.Mode&unix.S_IFMT != unix.S_IFDIR {
		_ = unix.Close(userFD)
		return nil, fmt.Errorf("%w: %s/%s is not a directory", ErrStagingUntrusted, stagingParentDir, userDirName)
	}
	if userStat.Dev != rootStat.Dev {
		_ = unix.Close(userFD)
		return nil, fmt.Errorf("%w: user staging dir is on a different device", ErrStagingUntrusted)
	}
	if int(userStat.Uid) != policy.UserUID {
		_ = unix.Close(userFD)
		return nil, fmt.Errorf("%w: user staging dir uid=%d want %d", ErrStagingUntrusted, userStat.Uid, policy.UserUID)
	}
	if userStat.Mode&0o7777 != 0o700 {
		_ = unix.Close(userFD)
		return nil, fmt.Errorf("%w: user staging dir mode=%#o want 0700", ErrStagingUntrusted, userStat.Mode&0o7777)
	}
	return os.NewFile(uintptr(userFD), path.Join(stagingParentDir, userDirName)), nil
}

func openDirAtNoFollow(parent *os.File, name string) (int, error) {
	conn, err := parent.SyscallConn()
	if err != nil {
		return -1, err
	}
	var (
		fd      int
		openErr error
	)
	err = conn.Control(func(parentFD uintptr) {
		fd, openErr = unix.Openat(int(parentFD), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0) //nolint:gosec // kernel FD fits in int
	})
	if err != nil {
		return -1, err
	}
	if openErr != nil {
		return -1, openErr
	}
	return fd, nil
}

// UploadInfo describes one in-progress resumable upload.
type UploadInfo struct {
	ID           string `json:"id"`
	DestDir      string `json:"dest_dir"`
	DestName     string `json:"dest_name"`
	DeclaredSize int64  `json:"declared_size"`
	Offset       int64  `json:"offset"`
}

// UploadManager coordinates resumable uploads staged inside a verified
// per-user staging directory on the same subvolume as the destination.
type UploadManager struct {
	root     *os.Root
	metaRoot *os.Root // confined 0700 directory for upload metadata index
	policy   StagingPolicy

	// Overridable seam for ENOSPC tests.
	freeBytes func(fd int) (uint64, error)

	mu      sync.Mutex
	locks   map[string]*uploadLock
	handles map[string]*pinnedHandle // pinned verified staging dir FD per active upload
}

type uploadLock struct {
	busy   bool
	cancel context.CancelFunc
	done   chan struct{}
	refs   int
}

type pinnedHandle struct {
	file   *os.File
	refs   int
	closed bool
}

// NewUploadManager creates an UploadManager scoped to root with upload index
// metadata stored in metaDir (a private 0700 directory owned by policy.UserUID).
func NewUploadManager(root *os.Root, metaDir string, policy StagingPolicy) (*UploadManager, error) {
	if err := os.MkdirAll(metaDir, 0o700); err != nil {
		return nil, err
	}
	metaFD, err := unix.Open(metaDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: meta dir: %w", ErrStagingUntrusted, err)
	}
	var st unix.Stat_t
	err = unix.Fstat(metaFD, &st)
	_ = unix.Close(metaFD)
	if err != nil {
		return nil, fmt.Errorf("%w: meta dir: %w", ErrStagingUntrusted, err)
	}
	if int(st.Uid) != policy.UserUID || st.Mode&0o7777 != 0o700 {
		return nil, fmt.Errorf("%w: meta dir uid=%d mode=%#o", ErrStagingUntrusted, st.Uid, st.Mode&0o7777)
	}
	metaRoot, err := os.OpenRoot(metaDir)
	if err != nil {
		return nil, err
	}
	return &UploadManager{
		root:      root,
		metaRoot:  metaRoot,
		policy:    policy,
		freeBytes: statfsFreeBytesFD,
		locks:     map[string]*uploadLock{},
		handles:   map[string]*pinnedHandle{},
	}, nil
}

// Close releases pinned staging directory file handles and the metadata root.
func (m *UploadManager) Close() error {
	m.mu.Lock()
	var toClose []*os.File
	for id, h := range m.handles {
		h.closed = true
		delete(m.handles, id)
		if h.refs == 0 {
			toClose = append(toClose, h.file)
		}
	}
	m.mu.Unlock()

	var err error
	for _, f := range toClose {
		err = errors.Join(err, f.Close())
	}
	if m.metaRoot != nil {
		err = errors.Join(err, m.metaRoot.Close())
	}
	return err
}

// Create validates the staging directory and free space, creates an empty
// staged file under a fresh random ID, and persists upload metadata.
func (m *UploadManager) Create(destRel string, declaredSize int64) (UploadInfo, error) {
	if declaredSize < 0 {
		return UploadInfo{}, fmt.Errorf("%w: negative size", ErrSizeMismatch)
	}
	destDir, destName, err := splitParentAndName(destRel)
	if err != nil {
		return UploadInfo{}, err
	}
	destClean := destName
	if destDir != "." {
		destClean = path.Join(destDir, destName)
	}
	if isInternalRootPath(destClean) {
		return UploadInfo{}, ErrInvalidPath
	}
	// Verify destination directory exists inside root.
	df, err := openDirRoot(m.root, destDir)
	if err != nil {
		return UploadInfo{}, err
	}
	_ = df.Close()

	stageDir, err := OpenStagingDir(m.root, m.policy)
	if err != nil {
		return UploadInfo{}, err
	}

	if err := m.checkFreeSpace(stageDir, declaredSize); err != nil {
		_ = stageDir.Close()
		return UploadInfo{}, err
	}

	id := randomHex(16) // 32 lowercase hex chars
	fd, err := openAtFile(stageDir, id, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		_ = stageDir.Close()
		if isNoSpace(err) {
			return UploadInfo{}, ErrNoSpace
		}
		return UploadInfo{}, err
	}
	_ = unix.Close(fd)
	if err := stageDir.Sync(); err != nil {
		_ = unlinkAt(stageDir, id)
		_ = stageDir.Close()
		if isNoSpace(err) {
			return UploadInfo{}, ErrNoSpace
		}
		return UploadInfo{}, err
	}

	info := UploadInfo{
		ID:           id,
		DestDir:      destDir,
		DestName:     destName,
		DeclaredSize: declaredSize,
		Offset:       0,
	}
	if err := m.saveMeta(info); err != nil {
		_ = unlinkAt(stageDir, id)
		_ = stageDir.Close()
		return UploadInfo{}, err
	}

	m.mu.Lock()
	m.handles[id] = &pinnedHandle{file: stageDir}
	m.mu.Unlock()
	return info, nil
}

// Get returns the current state of upload id, reading the true size on disk.
func (m *UploadManager) Get(id string) (UploadInfo, error) {
	if !uploadIDRe.MatchString(id) {
		return UploadInfo{}, ErrUploadNotFound
	}
	info, err := m.loadMeta(id)
	if err != nil {
		return UploadInfo{}, err
	}
	stageDir, done, err := m.acquireStageHandle(id)
	if err != nil {
		return UploadInfo{}, err
	}
	defer done()
	size, err := statAtSize(stageDir, id)
	if err != nil {
		return UploadInfo{}, err
	}
	info.Offset = size
	return info, nil
}

// WriteChunk acquires the per-upload writer lock (cancelling any stale prior
// writer connection first), verifies offset, and appends bytes from r to the
// staged file. On ENOSPC or EDQUOT (during write or sync), it deletes the
// unfinished staged file so a full disk does not stay full.
func (m *UploadManager) WriteChunk(ctx context.Context, id string, offset int64, r io.Reader) (int64, error) {
	if !uploadIDRe.MatchString(id) {
		return 0, ErrUploadNotFound
	}
	writeCtx, unlock, err := m.acquireWriter(ctx, id)
	if err != nil {
		return 0, err
	}
	defer unlock()

	info, err := m.loadMeta(id)
	if err != nil {
		return 0, err
	}
	stageDir, doneHandle, err := m.acquireStageHandle(id)
	if err != nil {
		return 0, err
	}
	defer doneHandle()

	fd, err := openAtFile(stageDir, id, unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, err
	}
	f := os.NewFile(uintptr(fd), id)
	defer func() { _ = f.Close() }()

	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if !st.Mode().IsRegular() {
		return 0, ErrStagingUntrusted
	}
	if st.Size() != offset {
		return st.Size(), fmt.Errorf("upload offset mismatch: got %d, want %d", offset, st.Size())
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return st.Size(), err
	}

	buf := make([]byte, 64*1024)
	written := offset
	for {
		if err := writeCtx.Err(); err != nil {
			return written, err
		}
		n, rerr := r.Read(buf)
		// Re-check cancellation immediately after Read so a superseded writer
		// never writes stale bytes or reports success after takeover.
		if err := writeCtx.Err(); err != nil {
			return written, err
		}
		if n > 0 {
			if int64(n) > info.DeclaredSize-written {
				return written, ErrSizeMismatch
			}
			nw, werr := f.Write(buf[:n])
			written += int64(nw)
			if werr != nil {
				if isNoSpace(werr) {
					_ = f.Close()
					m.abortAndDelete(id, stageDir)
					return written, ErrNoSpace
				}
				return written, werr
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return written, rerr
		}
	}
	if err := f.Sync(); err != nil {
		if isNoSpace(err) {
			_ = f.Close()
			m.abortAndDelete(id, stageDir)
			return written, ErrNoSpace
		}
		return written, err
	}
	return written, nil
}

// Finish verifies the staged file's size matches DeclaredSize (even for
// ConflictKeepBoth), copies destination group/permissions, flushes the staged
// file, atomically moves it into place without overwriting unless ConflictReplace
// was requested, and flushes the destination folder.
func (m *UploadManager) Finish(ctx context.Context, id string, mode ConflictMode) (string, error) {
	if !uploadIDRe.MatchString(id) {
		return "", ErrUploadNotFound
	}
	_, unlock, err := m.acquireWriter(ctx, id)
	if err != nil {
		return "", err
	}
	defer unlock()

	info, err := m.loadMeta(id)
	if err != nil {
		return "", err
	}
	stageDir, doneHandle, err := m.acquireStageHandle(id)
	if err != nil {
		return "", err
	}
	defer doneHandle()

	fd, err := openAtFile(stageDir, id, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	stagedFile := os.NewFile(uintptr(fd), id)
	st, err := stagedFile.Stat()
	if err != nil {
		_ = stagedFile.Close()
		return "", err
	}
	if !st.Mode().IsRegular() {
		_ = stagedFile.Close()
		return "", ErrStagingUntrusted
	}
	// Rule: nothing is moved into place before its size is right, also for "keep both".
	if st.Size() != info.DeclaredSize {
		_ = stagedFile.Close()
		return "", fmt.Errorf("%w: staged %d bytes, declared %d", ErrSizeMismatch, st.Size(), info.DeclaredSize)
	}

	dstDir, err := openDirRoot(m.root, info.DestDir)
	if err != nil {
		_ = stagedFile.Close()
		return "", err
	}
	defer func() { _ = dstDir.Close() }()

	if err := copyFileModeAndGroup(stagedFile, dstDir); err != nil {
		_ = stagedFile.Close()
		return "", err
	}
	if err := stagedFile.Sync(); err != nil {
		_ = stagedFile.Close()
		if isNoSpace(err) {
			return "", ErrNoSpace
		}
		return "", err
	}
	if err := stagedFile.Close(); err != nil {
		return "", err
	}

	finalName, err := m.commitMove(stageDir, id, dstDir, info.DestName, mode)
	if err != nil {
		return "", err
	}
	if err := dstDir.Sync(); err != nil {
		return "", err
	}
	_ = stageDir.Sync()
	m.releaseHandle(id)
	_ = m.removeMeta(id)

	if info.DestDir == "." {
		return finalName, nil
	}
	return path.Join(info.DestDir, finalName), nil
}

func (m *UploadManager) commitMove(stageDir *os.File, id string, dstDir *os.File, destName string, mode ConflictMode) (string, error) {
	switch mode {
	case ConflictReplace:
		return destName, renameAt2FDs(stageDir, id, dstDir, destName, 0)
	case ConflictFail:
		return destName, renameAt2FDs(stageDir, id, dstDir, destName, unix.RENAME_NOREPLACE)
	case ConflictKeepBoth:
		if err := renameAt2FDs(stageDir, id, dstDir, destName, unix.RENAME_NOREPLACE); err == nil {
			return destName, nil
		} else if !errors.Is(err, ErrExists) {
			return "", err
		}
		stem, ext := splitStemAndExt(destName)
		for n := 1; n <= 1000; n++ {
			candidate := keepBothCandidate(stem, ext, n)
			err := renameAt2FDs(stageDir, id, dstDir, candidate, unix.RENAME_NOREPLACE)
			if err == nil {
				return candidate, nil
			}
			if !errors.Is(err, ErrExists) {
				return "", err
			}
		}
		return "", ErrExists
	default:
		return "", fmt.Errorf("unknown conflict mode %d", mode)
	}
}

// splitStemAndExt splits a filename into stem and extension while keeping
// leading dotfiles intact (e.g. ".bashrc" -> (".bashrc", "")).
func splitStemAndExt(name string) (stem, ext string) {
	ext = path.Ext(name)
	if ext == name {
		return name, ""
	}
	return strings.TrimSuffix(name, ext), ext
}

func keepBothCandidate(stem, ext string, n int) string {
	suffix := fmt.Sprintf(" (%d)%s", n, ext)
	if len(stem)+len(suffix) <= maxFileNameBytes {
		return stem + suffix
	}
	avail := maxFileNameBytes - len(suffix)
	if avail <= 0 {
		return fmt.Sprintf("file (%d)", n)
	}
	// Trim on UTF-8 rune boundaries.
	trimmed := stem
	for len(trimmed) > avail {
		r := []rune(trimmed)
		trimmed = string(r[:len(r)-1])
	}
	return trimmed + suffix
}

func (m *UploadManager) acquireWriter(ctx context.Context, id string) (context.Context, func(), error) {
	m.mu.Lock()
	lk, ok := m.locks[id]
	if !ok {
		lk = &uploadLock{}
		m.locks[id] = lk
	}
	lk.refs++
	for lk.busy {
		if lk.cancel != nil {
			lk.cancel()
		}
		done := lk.done
		m.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			m.mu.Lock()
			lk.refs--
			if lk.refs == 0 && !lk.busy {
				delete(m.locks, id)
			}
			m.mu.Unlock()
			return nil, nil, ctx.Err()
		}
		m.mu.Lock()
	}
	wCtx, cancel := context.WithCancel(ctx)
	lk.busy = true
	lk.cancel = cancel
	lk.done = make(chan struct{})
	m.mu.Unlock()

	unlock := func() {
		cancel()
		m.mu.Lock()
		lk.busy = false
		lk.cancel = nil
		close(lk.done)
		lk.done = nil
		lk.refs--
		if lk.refs == 0 {
			delete(m.locks, id)
		}
		m.mu.Unlock()
	}
	return wCtx, unlock, nil
}

func (m *UploadManager) acquireStageHandle(id string) (*os.File, func(), error) {
	m.mu.Lock()
	if h := m.handles[id]; h != nil {
		h.refs++
		m.mu.Unlock()
		return h.file, func() { m.putStageHandle(h) }, nil
	}
	m.mu.Unlock()

	// After a worker restart, re-verify and pin the staging directory.
	opened, err := OpenStagingDir(m.root, m.policy)
	if err != nil {
		return nil, nil, err
	}
	m.mu.Lock()
	if existing := m.handles[id]; existing != nil {
		existing.refs++
		m.mu.Unlock()
		_ = opened.Close()
		return existing.file, func() { m.putStageHandle(existing) }, nil
	}
	h := &pinnedHandle{file: opened, refs: 1}
	m.handles[id] = h
	m.mu.Unlock()
	return h.file, func() { m.putStageHandle(h) }, nil
}

func (m *UploadManager) putStageHandle(h *pinnedHandle) {
	var toClose *os.File
	m.mu.Lock()
	h.refs--
	if h.refs == 0 && h.closed {
		toClose = h.file
	}
	m.mu.Unlock()
	if toClose != nil {
		_ = toClose.Close()
	}
}

func (m *UploadManager) releaseHandle(id string) {
	var toClose *os.File
	m.mu.Lock()
	if h := m.handles[id]; h != nil {
		h.closed = true
		delete(m.handles, id)
		if h.refs == 0 {
			toClose = h.file
		}
	}
	m.mu.Unlock()
	if toClose != nil {
		_ = toClose.Close()
	}
}

func (m *UploadManager) abortAndDelete(id string, stageDir *os.File) {
	_ = unlinkAt(stageDir, id)
	_ = stageDir.Sync()
	m.releaseHandle(id)
	_ = m.removeMeta(id)
}

func (m *UploadManager) checkFreeSpace(stageDir *os.File, needed int64) error {
	conn, err := stageDir.SyscallConn()
	if err != nil {
		return err
	}
	var (
		free    uint64
		statErr error
	)
	err = conn.Control(func(fd uintptr) {
		free, statErr = m.freeBytes(int(fd)) //nolint:gosec // kernel FD fits in int
	})
	if err != nil {
		return err
	}
	if statErr != nil {
		return statErr
	}
	if needed < 0 {
		return ErrSizeMismatch
	}
	neededU := uint64(needed)
	if neededU > math.MaxUint64-freeSpaceBufferBytes {
		return ErrNoSpace
	}
	if free < neededU+freeSpaceBufferBytes {
		return ErrNoSpace
	}
	return nil
}

func statfsFreeBytesFD(fd int) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Fstatfs(fd, &st); err != nil {
		return 0, err
	}
	if st.Bsize <= 0 {
		return 0, errors.New("invalid block size")
	}
	bsize := uint64(st.Bsize)
	if st.Bavail > math.MaxUint64/bsize {
		return math.MaxUint64, nil
	}
	return st.Bavail * bsize, nil
}

func (m *UploadManager) metaFileName(id string) string {
	return id + ".json"
}

func (m *UploadManager) saveMeta(info UploadInfo) error {
	data, err := json.Marshal(info)
	if err != nil {
		return err
	}
	name := m.metaFileName(info.ID)
	f, err := m.metaRoot.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = m.metaRoot.Remove(name)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = m.metaRoot.Remove(name)
		return err
	}
	if err := f.Close(); err != nil {
		_ = m.metaRoot.Remove(name)
		return err
	}
	return syncRootDir(m.metaRoot, ".")
}

func (m *UploadManager) loadMeta(id string) (UploadInfo, error) {
	data, err := m.metaRoot.ReadFile(m.metaFileName(id))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return UploadInfo{}, ErrUploadNotFound
		}
		return UploadInfo{}, err
	}
	var info UploadInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return UploadInfo{}, err
	}
	return info, nil
}

func (m *UploadManager) removeMeta(id string) error {
	if err := m.metaRoot.Remove(m.metaFileName(id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return syncRootDir(m.metaRoot, ".")
}

func openAtFile(dir *os.File, name string, flags int, mode uint32) (int, error) {
	conn, err := dir.SyscallConn()
	if err != nil {
		return -1, err
	}
	var (
		fd      int
		openErr error
	)
	err = conn.Control(func(dirFD uintptr) {
		fd, openErr = unix.Openat(int(dirFD), name, flags, mode) //nolint:gosec // kernel FD fits in int
	})
	if err != nil {
		return -1, err
	}
	if openErr != nil {
		return -1, openErr
	}
	return fd, nil
}

func fstatAtNoFollow(dir *os.File, name string) (unix.Stat_t, error) {
	conn, err := dir.SyscallConn()
	if err != nil {
		return unix.Stat_t{}, err
	}
	var (
		st      unix.Stat_t
		statErr error
	)
	err = conn.Control(func(dirFD uintptr) {
		statErr = unix.Fstatat(int(dirFD), name, &st, unix.AT_SYMLINK_NOFOLLOW) //nolint:gosec // kernel FD fits in int
	})
	if err != nil {
		return unix.Stat_t{}, err
	}
	return st, statErr
}

func statAtSize(dir *os.File, name string) (int64, error) {
	st, err := fstatAtNoFollow(dir, name)
	if err != nil {
		return 0, err
	}
	return st.Size, nil
}

func unlinkAt(dir *os.File, name string) error {
	return unlinkAtFlags(dir, name, 0)
}

func unlinkAtFlags(dir *os.File, name string, flags int) error {
	conn, err := dir.SyscallConn()
	if err != nil {
		return err
	}
	var unlinkErr error
	err = conn.Control(func(dirFD uintptr) {
		unlinkErr = unix.Unlinkat(int(dirFD), name, flags) //nolint:gosec // kernel FD fits in int
	})
	if err != nil {
		return err
	}
	return unlinkErr
}
