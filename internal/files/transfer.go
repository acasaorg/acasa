package files

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"os"
	"path"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	maxTransferDepth    = 64
	maxTransferEntries  = 100_000
	transferCopyBufSize = 64 << 10
)

// transferFreeReserve is the minimum free space left on the destination disk.
// Smaller in tests.
var transferFreeReserve uint64 = 16 << 20

// TransferProgress reports progress during a Copy or CrossMove operation.
type TransferProgress struct {
	BytesCopied int64
	TotalBytes  int64
	FilesCopied int
	TotalFiles  int
}

type copiedNode struct {
	name     string
	kind     Kind
	dev      uint64
	ino      uint64
	size     int64
	ctim     unix.Timespec
	mtim     unix.Timespec
	children []*copiedNode
}

// Copy copies a regular file, symlink, or directory tree from from to to
// without replacing any existing destination, verifying SHA-256 checksums of
// every copied regular file (after FADV_DONTNEED) and flushing before reporting
// success.
func (t *Tree) Copy(ctx context.Context, from, to string, onProgress func(TransferProgress)) error {
	return t.transfer(ctx, from, to, false, onProgress)
}

// CrossMove moves a file, symlink, or directory tree from from to to. If both
// live on the same filesystem/subvolume it performs an atomic RENAME_NOREPLACE
// (falling through to copy on bind-mount EXDEV). Otherwise it stages inside an
// empty private 0700 hidden directory, copies with SHA-256 verification and
// mtime preservation, moves into place with RENAME_NOREPLACE, flushes, and only
// then removes each verified-unchanged entry from the manifest (never deleting
// newly created or mutated files).
func (t *Tree) CrossMove(ctx context.Context, from, to string, onProgress func(TransferProgress)) error {
	return t.transfer(ctx, from, to, true, onProgress)
}

func (t *Tree) transfer(ctx context.Context, from, to string, deleteSource bool, onProgress func(TransferProgress)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case t.transfers <- struct{}{}:
		defer func() { <-t.transfers }()
	case <-ctx.Done():
		return ctx.Err()
	}

	srcParent, oldName, err := t.parent(from)
	if err != nil {
		return err
	}
	defer func() { _ = srcParent.Close() }()

	dstParent, destName, err := t.parent(to)
	if err != nil {
		return err
	}
	defer func() { _ = dstParent.Close() }()
	if err := newName(destName); err != nil {
		return err
	}

	srcParentRel, err := t.where(srcParent)
	if err != nil {
		return err
	}
	dstParentRel, err := t.where(dstParent)
	if err != nil {
		return err
	}
	canonFrom := joinRel(srcParentRel, oldName)
	canonTo := joinRel(dstParentRel, destName)

	var srcSt unix.Stat_t
	if err := unix.Fstatat(int(srcParent.Fd()), oldName, &srcSt, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return translate(err)
	}
	switch srcSt.Mode & unix.S_IFMT {
	case unix.S_IFREG, unix.S_IFDIR, unix.S_IFLNK:
	default:
		// Refuse FIFOs, sockets, and devices without ever opening them.
		return ErrNotPossible
	}

	// M4: Copying/moving a regular file onto itself is ErrNameTaken; into a dir is ErrIntoItself.
	if canonTo == canonFrom {
		if srcSt.Mode&unix.S_IFMT == unix.S_IFDIR {
			return ErrIntoItself
		}
		return ErrNameTaken
	}
	if strings.HasPrefix(canonTo+"/", canonFrom+"/") {
		return ErrIntoItself
	}

	// Fail fast if destination already exists (RENAME_NOREPLACE also enforces atomically).
	var dstExist unix.Stat_t
	if err := unix.Fstatat(int(dstParent.Fd()), destName, &dstExist, unix.AT_SYMLINK_NOFOLLOW); err == nil {
		return ErrNameTaken
	} else if !errors.Is(err, unix.ENOENT) {
		return translate(err)
	}

	var srcParentSt, dstParentSt unix.Stat_t
	if err := unix.Fstat(int(srcParent.Fd()), &srcParentSt); err != nil {
		return translate(err)
	}
	if err := unix.Fstat(int(dstParent.Fd()), &dstParentSt); err != nil {
		return translate(err)
	}

	// Same subvolume move: use instant atomic RENAME_NOREPLACE (I6: fall through on bind-mount EXDEV).
	if deleteSource && srcParentSt.Dev == dstParentSt.Dev && !forceCrossCopy {
		err := unix.Renameat2(int(srcParent.Fd()), oldName, int(dstParent.Fd()), destName, unix.RENAME_NOREPLACE)
		if err == nil {
			// I1: Post-mutation flush returns raw error (not translate).
			if flushErr := errors.Join(flush(dstParent), flush(srcParent)); flushErr != nil {
				return flushErr
			}
			if onProgress != nil {
				var sz int64
				if srcSt.Mode&unix.S_IFMT == unix.S_IFREG {
					sz = srcSt.Size
				}
				onProgress(TransferProgress{BytesCopied: sz, TotalBytes: sz, FilesCopied: 1, TotalFiles: 1})
			}
			return nil
		}
		if !errors.Is(err, unix.EXDEV) {
			return translate(err)
		}
	}

	// I2: For CrossMove, verify write permission on srcParent upfront before copying.
	if deleteSource {
		if err := unix.Faccessat(int(srcParent.Fd()), ".", unix.W_OK|unix.X_OK, unix.AT_EACCESS); err != nil {
			return translate(err)
		}
	}

	// Measure total bytes & entries (including directories, I4) and check C4 (.acasa-*) & I2 (writable dirs).
	var m measureState
	m.ctx = ctx
	m.deleteSource = deleteSource
	if err := m.walk(srcParent, oldName, srcParentSt.Dev, 0); err != nil {
		return translate(err)
	}
	if err := checkTransferFreeSpace(dstParent, m.totalBytes); err != nil {
		return err
	}

	// Stage inside a private 0700 hidden directory in dstParent so no other member
	// of a shared folder can tamper with staged bytes before checksum & move.
	hidden := ours + "new-" + rand.Text()
	if err := unix.Mkdirat(int(dstParent.Fd()), hidden, 0o700); err != nil {
		return translate(err)
	}
	hiddenRemoved := false
	var stageDir *os.File
	const stagedName = "item"
	cleanupHidden := func() {
		if hiddenRemoved {
			return
		}
		hiddenRemoved = true
		// C1: NEVER recursively remove `hidden` by name in `dstParent`!
		// Remove ONLY `stagedName` via the already-open verified `stageDir` FD,
		// then remove `hidden` itself strictly as an empty directory (AT_REMOVEDIR).
		if stageDir != nil {
			_ = removeStagedAt(stageDir, stagedName, dstParentSt.Dev)
			_ = stageDir.Close()
			stageDir = nil
		}
		_ = unix.Unlinkat(int(dstParent.Fd()), hidden, unix.AT_REMOVEDIR)
	}
	defer cleanupHidden()

	var openErr error
	stageDir, openErr = openFolder(dstParent, hidden)
	if openErr != nil {
		return translate(openErr)
	}
	if err := private(stageDir); err != nil {
		return translate(err)
	}
	// C1: Verify stageDir is empty (defends against swapping a non-empty 0700 dir before openFolder).
	if entries, err := stageDir.ReadDir(1); !errors.Is(err, io.EOF) || len(entries) != 0 {
		return ErrNotPossible
	}

	state := &transferState{
		ctx:          ctx,
		deleteSource: deleteSource,
		totalBytes:   m.totalBytes,
		totalFiles:   m.totalFiles,
		onProgress:   onProgress,
		buf:          make([]byte, transferCopyBufSize),
	}

	manifest, err := state.copyNode(srcParent, oldName, stageDir, stagedName, dstParent, srcParentSt.Dev, 0)
	if err != nil {
		if errors.Is(err, errChecksumMismatch) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return translate(err)
	}
	if err := flush(stageDir); err != nil {
		return translate(err)
	}
	// I8: Check cancellation right before committing Renameat2!
	if err := ctx.Err(); err != nil {
		return err
	}

	// Atomically move verified staged item into destination without ever overwriting.
	if err := unix.Renameat2(int(stageDir.Fd()), stagedName, int(dstParent.Fd()), destName, unix.RENAME_NOREPLACE); err != nil {
		return translate(err)
	}
	// I1: Post-mutation flush returns raw error (not translate).
	if err := flush(dstParent); err != nil {
		return err
	}
	cleanupHidden()
	_ = flush(dstParent)

	if !deleteSource {
		return nil
	}

	// C2: Delete ONLY the verified-unchanged entries recorded in manifest!
	// Any newly added file or modified entry is preserved safely and returns an
	// untranslated post-commit error so the caller reloads both folders.
	if err := deleteVerifiedManifest(srcParent, manifest); err != nil {
		return fmt.Errorf("cross-move committed destination but source cleanup incomplete: %w", err)
	}
	return flush(srcParent)
}

var (
	// forceCrossCopy allows unit tests on a single tmpfs to exercise the full
	// cross-disk copy+checksum+delete path.
	forceCrossCopy      bool
	errChecksumMismatch = errors.New("copy checksum mismatch")
)

type measureState struct {
	ctx          context.Context
	deleteSource bool
	totalBytes   int64
	totalFiles   int
	totalEntries int
}

func (m *measureState) walk(parent *os.File, name string, expectedDev uint64, depth int) error {
	if err := m.ctx.Err(); err != nil {
		return err
	}
	if depth > maxTransferDepth {
		return ErrNotPossible
	}
	m.totalEntries++
	if m.totalEntries > maxTransferEntries {
		return ErrNotPossible
	}
	var st unix.Stat_t
	if err := unix.Fstatat(int(parent.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		if st.Size < 0 || m.totalBytes > math.MaxInt64-st.Size {
			return ErrDiskFull
		}
		m.totalBytes += st.Size
		m.totalFiles++
		return nil
	case unix.S_IFLNK:
		m.totalFiles++
		return nil
	case unix.S_IFDIR:
		if st.Dev != expectedDev {
			return ErrOtherDisk
		}
		dir, err := openFolder(parent, name)
		if err != nil {
			return err
		}
		defer func() { _ = dir.Close() }()
		// I7: Re-verify st_dev after openFolder (prevents mountpoint swap TOCTOU).
		var dirSt unix.Stat_t
		if err := unix.Fstat(int(dir.Fd()), &dirSt); err != nil {
			return err
		}
		if dirSt.Dev != expectedDev {
			return ErrOtherDisk
		}
		// I2: For CrossMove, refuse read-only source directories upfront before copying!
		if m.deleteSource {
			if err := unix.Faccessat(int(dir.Fd()), ".", unix.W_OK|unix.X_OK, unix.AT_EACCESS); err != nil {
				return err
			}
		}
		for {
			if err := m.ctx.Err(); err != nil {
				return err
			}
			entries, err := dir.ReadDir(512)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			for _, d := range entries {
				if strings.HasPrefix(d.Name(), ours) {
					// C4: Refuse CrossMove if any .acasa-* entry exists inside source!
					if m.deleteSource {
						return ErrBusy
					}
					continue
				}
				if err := m.walk(dir, d.Name(), expectedDev, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	default:
		return ErrNotPossible
	}
}

type transferState struct {
	ctx          context.Context
	deleteSource bool
	bytesCopied  int64
	totalBytes   int64
	filesCopied  int
	totalFiles   int
	entriesSeen  int
	onProgress   func(TransferProgress)
	buf          []byte
}

func (s *transferState) report() {
	if s.onProgress != nil {
		s.onProgress(TransferProgress{
			BytesCopied: s.bytesCopied,
			TotalBytes:  s.totalBytes,
			FilesCopied: s.filesCopied,
			TotalFiles:  s.totalFiles,
		})
	}
}

func (s *transferState) copyNode(srcParent *os.File, srcName string, dstParent *os.File, dstName string, rightsRef *os.File, srcDev uint64, depth int) (*copiedNode, error) {
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	if depth > maxTransferDepth {
		return nil, ErrNotPossible
	}
	s.entriesSeen++
	if s.entriesSeen > maxTransferEntries {
		return nil, ErrNotPossible
	}
	var st unix.Stat_t
	if err := unix.Fstatat(int(srcParent.Fd()), srcName, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, err
	}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		return s.copyFileVerified(srcParent, srcName, dstParent, dstName, rightsRef)
	case unix.S_IFLNK:
		target, err := readlinkAt(srcParent, srcName)
		if err != nil {
			return nil, err
		}
		if err := unix.Symlinkat(target, int(dstParent.Fd()), dstName); err != nil {
			return nil, err
		}
		s.filesCopied++
		s.report()
		return &copiedNode{name: srcName, kind: Other, dev: st.Dev, ino: st.Ino, ctim: st.Ctim, mtim: st.Mtim}, nil
	case unix.S_IFDIR:
		if st.Dev != srcDev {
			return nil, ErrOtherDisk
		}
		return s.copyDir(srcParent, srcName, dstParent, dstName, rightsRef, srcDev, depth)
	default:
		return nil, ErrNotPossible
	}
}

func (s *transferState) copyFileVerified(srcParent *os.File, srcName string, dstParent *os.File, dstName string, rightsRef *os.File) (*copiedNode, error) {
	srcFD, err := unix.Openat(int(srcParent.Fd()), srcName, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	srcFile := os.NewFile(uintptr(srcFD), srcName)
	defer func() { _ = srcFile.Close() }()

	var srcSt unix.Stat_t
	if err := unix.Fstat(int(srcFile.Fd()), &srcSt); err != nil {
		return nil, err
	}
	if srcSt.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, ErrNotAFile
	}
	// A second change within one step of the clock would have the same time, and nobody would
	// notice it. So a file that has just changed waits for the next step.
	if age := time.Since(time.Unix(srcSt.Ctim.Unix())); age >= 0 && age < settled {
		select {
		case <-time.After(settled):
		case <-s.ctx.Done():
			return nil, s.ctx.Err()
		}
		if err := unix.Fstat(int(srcFile.Fd()), &srcSt); err != nil {
			return nil, err
		}
	}

	dstFD, err := unix.Openat(int(dstParent.Fd()), dstName, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, err
	}
	dstFile := os.NewFile(uintptr(dstFD), dstName)
	defer func() { _ = dstFile.Close() }()

	srcHash := sha256.New()
	source := io.LimitReader(srcFile, srcSt.Size+1) // a file that keeps growing must not fill the disk
	var copied int64
	for {
		if err := s.ctx.Err(); err != nil {
			return nil, err
		}
		n, readErr := source.Read(s.buf)
		if n > 0 {
			if _, err := srcHash.Write(s.buf[:n]); err != nil {
				return nil, err
			}
			wn, writeErr := dstFile.Write(s.buf[:n])
			if writeErr != nil {
				return nil, writeErr
			}
			if wn != n {
				return nil, io.ErrShortWrite
			}
			copied += int64(wn)
			s.bytesCopied += int64(wn)
			s.report()
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}

	// C2: Re-stat open srcFile after reading to detect mid-copy modifications!
	var afterSrc unix.Stat_t
	if err := unix.Fstat(int(srcFile.Fd()), &afterSrc); err != nil {
		return nil, err
	}
	if copied != srcSt.Size || afterSrc.Size != srcSt.Size || afterSrc.Ctim != srcSt.Ctim || afterSrc.Mtim != srcSt.Mtim {
		return nil, ErrBusy
	}

	if err := fsync(dstFile); err != nil {
		return nil, err
	}
	// C5: Advise kernel to drop clean page-cache pages so re-read verifies storage!
	_ = unix.Fadvise(int(dstFile.Fd()), 0, 0, unix.FADV_DONTNEED)

	// Re-read the destination file and compare exact size + SHA-256.
	if _, err := dstFile.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	dstHash := sha256.New()
	var verified int64
	for {
		if err := s.ctx.Err(); err != nil {
			return nil, err
		}
		n, readErr := dstFile.Read(s.buf)
		if n > 0 {
			_, _ = dstHash.Write(s.buf[:n])
			verified += int64(n)
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}
	if verified != copied || subtle.ConstantTimeCompare(srcHash.Sum(nil), dstHash.Sum(nil)) != 1 {
		return nil, errChecksumMismatch
	}

	if err := likeTransferFile(dstFile, rightsRef); err != nil {
		return nil, err
	}
	// M1: Preserve original modification time.
	ts := []unix.Timespec{srcSt.Atim, srcSt.Mtim}
	_ = unix.UtimesNanoAt(int(dstParent.Fd()), dstName, ts, unix.AT_SYMLINK_NOFOLLOW)
	if err := fsync(dstFile); err != nil {
		return nil, err
	}
	s.filesCopied++
	s.report()
	return &copiedNode{
		name: srcName,
		kind: File,
		dev:  srcSt.Dev,
		ino:  srcSt.Ino,
		size: srcSt.Size,
		ctim: srcSt.Ctim,
		mtim: srcSt.Mtim,
	}, nil
}

func (s *transferState) copyDir(srcParent *os.File, srcName string, dstParent *os.File, dstName string, rightsRef *os.File, srcDev uint64, depth int) (*copiedNode, error) {
	srcDir, err := openFolder(srcParent, srcName)
	if err != nil {
		return nil, err
	}
	defer func() { _ = srcDir.Close() }()

	// I7: Verify st_dev after openFolder.
	var srcDirSt unix.Stat_t
	if err := unix.Fstat(int(srcDir.Fd()), &srcDirSt); err != nil {
		return nil, err
	}
	if srcDirSt.Dev != srcDev {
		return nil, ErrOtherDisk
	}

	if err := unix.Mkdirat(int(dstParent.Fd()), dstName, 0o700); err != nil {
		return nil, err
	}
	dstDir, err := openFolder(dstParent, dstName)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dstDir.Close() }()

	node := &copiedNode{
		name: srcName,
		kind: Folder,
		dev:  srcDirSt.Dev,
		ino:  srcDirSt.Ino,
		ctim: srcDirSt.Ctim,
		mtim: srcDirSt.Mtim,
	}

	for {
		if err := s.ctx.Err(); err != nil {
			return nil, err
		}
		entries, err := srcDir.ReadDir(512)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		for _, d := range entries {
			if strings.HasPrefix(d.Name(), ours) {
				if s.deleteSource {
					return nil, ErrBusy
				}
				continue
			}
			childNode, err := s.copyNode(srcDir, d.Name(), dstDir, d.Name(), rightsRef, srcDev, depth+1)
			if err != nil {
				return nil, err
			}
			node.children = append(node.children, childNode)
		}
	}

	if err := like(dstDir, rightsRef); err != nil {
		return nil, err
	}
	ts := []unix.Timespec{srcDirSt.Atim, srcDirSt.Mtim}
	_ = unix.UtimesNanoAt(int(dstParent.Fd()), dstName, ts, unix.AT_SYMLINK_NOFOLLOW)
	if err := flush(dstDir); err != nil {
		return nil, err
	}
	return node, nil
}

// deleteVerifiedManifest removes ONLY the exact files, symlinks, and empty
// directories recorded in node after verifying each entry's (dev, ino, size,
// ctim, mtim) is unchanged. Any newly created or modified file is preserved!
func deleteVerifiedManifest(parent *os.File, node *copiedNode) error {
	var st unix.Stat_t
	if err := unix.Fstatat(int(parent.Fd()), node.name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if st.Dev != node.dev || st.Ino != node.ino {
		return ErrBusy
	}
	switch node.kind {
	case File:
		if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Size != node.size || st.Ctim != node.ctim || st.Mtim != node.mtim {
			return ErrBusy
		}
		return unix.Unlinkat(int(parent.Fd()), node.name, 0)
	case Other:
		if st.Mode&unix.S_IFMT != unix.S_IFLNK {
			return ErrBusy
		}
		return unix.Unlinkat(int(parent.Fd()), node.name, 0)
	case Folder:
		if st.Mode&unix.S_IFMT != unix.S_IFDIR {
			return ErrBusy
		}
		dir, err := openFolder(parent, node.name)
		if err != nil {
			return err
		}
		var errs []error
		for _, ch := range node.children {
			if err := deleteVerifiedManifest(dir, ch); err != nil {
				errs = append(errs, err)
			}
		}
		_ = dir.Close()
		if len(errs) > 0 {
			return errors.Join(errs...)
		}
		// AT_REMOVEDIR fails safely with ENOTEMPTY if any new file was added mid-copy!
		return unix.Unlinkat(int(parent.Fd()), node.name, unix.AT_REMOVEDIR)
	default:
		return ErrNotPossible
	}
}

func likeTransferFile(file, destParent *os.File) error {
	// I5: Check POSIX ACLs on BOTH destParent and file.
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

func checkTransferFreeSpace(dir *os.File, needBytes int64) error {
	if needBytes < 0 {
		return ErrDiskFull
	}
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
		return nil
	}
	need := uint64(needBytes)
	if avail < transferFreeReserve || need > avail-transferFreeReserve {
		return ErrDiskFull
	}
	return nil
}

func readlinkAt(dir *os.File, name string) (string, error) {
	buf := make([]byte, 256)
	for {
		n, err := unix.Readlinkat(int(dir.Fd()), name, buf)
		if err != nil {
			return "", err
		}
		if n < len(buf) {
			return string(buf[:n]), nil
		}
		if len(buf) >= 64<<10 {
			return "", ErrBadName
		}
		buf = make([]byte, len(buf)*2)
	}
}

type stagedRemoveFrame struct {
	parent *os.File
	name   string
}

// removeStagedAt iteratively removes stagedName inside the private stageDir FD
// (reopening between batches so ext4/Btrfs never skips entries, C3).
func removeStagedAt(stageDir *os.File, name string, expectedDev uint64) error {
	var st unix.Stat_t
	if err := unix.Fstatat(int(stageDir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		if err := unix.Unlinkat(int(stageDir.Fd()), name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return err
		}
		return nil
	}
	if st.Dev != expectedDev {
		return ErrNotPossible
	}

	stack := []stagedRemoveFrame{{parent: stageDir, name: name}}
	openDirs := []*os.File{}
	defer func() {
		for i := len(openDirs) - 1; i >= 0; i-- {
			_ = openDirs[i].Close()
		}
	}()

	for len(stack) > 0 {
		top := stack[len(stack)-1]
		child, err := openFolder(top.parent, top.name)
		if errors.Is(err, unix.ENOENT) {
			stack = stack[:len(stack)-1]
			if len(openDirs) > 0 && len(openDirs) == len(stack) {
				_ = openDirs[len(openDirs)-1].Close()
				openDirs = openDirs[:len(openDirs)-1]
			}
			continue
		}
		if err != nil {
			return err
		}
		var childSt unix.Stat_t
		if err := unix.Fstat(int(child.Fd()), &childSt); err != nil || childSt.Dev != expectedDev {
			_ = child.Close()
			return ErrNotPossible
		}

		entries, readErr := child.ReadDir(128)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			_ = child.Close()
			return readErr
		}
		if len(entries) == 0 {
			_ = child.Close()
			if err := unix.Unlinkat(int(top.parent.Fd()), top.name, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOENT) {
				return err
			}
			stack = stack[:len(stack)-1]
			if len(openDirs) > 0 && len(openDirs) == len(stack) {
				_ = openDirs[len(openDirs)-1].Close()
				openDirs = openDirs[:len(openDirs)-1]
			}
			continue
		}

		var nextSubdir string
		unlinked := 0
		for _, d := range entries {
			ename := d.Name()
			var est unix.Stat_t
			if err := unix.Fstatat(int(child.Fd()), ename, &est, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				if errors.Is(err, unix.ENOENT) {
					continue
				}
				_ = child.Close()
				return err
			}
			if est.Mode&unix.S_IFMT == unix.S_IFDIR {
				if est.Dev != expectedDev {
					_ = child.Close()
					return ErrNotPossible
				}
				if nextSubdir == "" {
					nextSubdir = ename
				}
				continue
			}
			if err := unix.Unlinkat(int(child.Fd()), ename, 0); err != nil && !errors.Is(err, unix.ENOENT) {
				_ = child.Close()
				return err
			}
			unlinked++
		}
		if nextSubdir != "" {
			if len(stack) >= maxTransferDepth+2 {
				_ = child.Close()
				return ErrNotPossible
			}
			openDirs = append(openDirs, child)
			stack = append(stack, stagedRemoveFrame{parent: child, name: nextSubdir})
			continue
		}
		_ = child.Close()
		if unlinked == 0 {
			return ErrNotPossible
		}
	}
	return nil
}

func joinRel(parentRel, name string) string {
	if parentRel == "." {
		return name
	}
	return path.Join(parentRel, name)
}
