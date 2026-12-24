// Package files provides user-scoped file operations through Go's os.Root,
// Linux renameat2(RENAME_NOREPLACE), zero-trust upload staging, 30-day trash
// and checksummed cross-subvolume moves. docs/architecture/files.md explains
// the rules.
package files

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"
)

// Sentinel errors returned by package files.
var (
	ErrExists           = errors.New("destination already exists")
	ErrCrossDevice      = errors.New("cannot rename across subvolumes or filesystems")
	ErrInvalidName      = errors.New("invalid file or folder name")
	ErrInvalidPath      = errors.New("invalid relative path")
	ErrNotRegular       = errors.New("not a regular file")
	ErrNotDir           = errors.New("not a directory")
	ErrNoSpace          = errors.New("not enough free disk space")
	ErrSizeMismatch     = errors.New("staged file size does not match declared upload size")
	ErrStagingUntrusted = errors.New("staging folder failed ownership, mode or symlink check")
	ErrUploadNotFound   = errors.New("upload not found")
	ErrTrashNotFound    = errors.New("trash entry not found")
)

func isNoSpace(err error) bool {
	return errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT)
}

// ValidateName verifies that name is a single safe path segment.
func ValidateName(name string) error {
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("%w: %q", ErrInvalidName, name)
	}
	if strings.ContainsAny(name, "/\x00") {
		return fmt.Errorf("%w: %q", ErrInvalidName, name)
	}
	return nil
}

// cleanRel normalizes a user-supplied relative path for os.Root.
// Empty or "." returns ".". Rejects absolute paths, "..", NUL bytes, and backslashes.
func cleanRel(rel string) (string, error) {
	if strings.ContainsAny(rel, "\x00\\") {
		return "", fmt.Errorf("%w: %q", ErrInvalidPath, rel)
	}
	if strings.HasPrefix(rel, "/") {
		return "", fmt.Errorf("%w: absolute path %q", ErrInvalidPath, rel)
	}
	if rel == "" || rel == "." {
		return ".", nil
	}
	for seg := range strings.SplitSeq(rel, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: traversal in %q", ErrInvalidPath, rel)
		}
	}
	cleaned := path.Clean(rel)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("%w: %q", ErrInvalidPath, rel)
	}
	return cleaned, nil
}

func splitParentAndName(rel string) (dir, name string, err error) {
	cleaned, err := cleanRel(rel)
	if err != nil {
		return "", "", err
	}
	if cleaned == "." {
		return "", "", fmt.Errorf("%w: root directory cannot be named", ErrInvalidPath)
	}
	dir = path.Dir(cleaned)
	name = path.Base(cleaned)
	if err := ValidateName(name); err != nil {
		return "", "", err
	}
	return dir, name, nil
}

// MoveNoReplace atomically moves srcName in srcDir (under srcRoot) to dstName
// in dstDir (under dstRoot) using Linux renameat2 with RENAME_NOREPLACE.
// It never overwrites an existing file: if dstName exists, it returns ErrExists.
// If the move crosses a Btrfs subvolume or filesystem boundary, it returns
// ErrCrossDevice. Both parent directories are flushed to disk before returning.
func MoveNoReplace(srcRoot *os.Root, srcDir, srcName string, dstRoot *os.Root, dstDir, dstName string) error {
	return moveAt(srcRoot, srcDir, srcName, dstRoot, dstDir, dstName, unix.RENAME_NOREPLACE)
}

// MoveReplace atomically moves srcName to dstName, replacing an existing
// destination only when explicitly confirmed by the user.
func MoveReplace(srcRoot *os.Root, srcDir, srcName string, dstRoot *os.Root, dstDir, dstName string) error {
	return moveAt(srcRoot, srcDir, srcName, dstRoot, dstDir, dstName, 0)
}

func moveAt(srcRoot *os.Root, srcDir, srcName string, dstRoot *os.Root, dstDir, dstName string, flags uint) error {
	if err := ValidateName(srcName); err != nil {
		return err
	}
	if err := ValidateName(dstName); err != nil {
		return err
	}
	sDir, err := cleanRel(srcDir)
	if err != nil {
		return err
	}
	dDir, err := cleanRel(dstDir)
	if err != nil {
		return err
	}
	sf, err := openDirRoot(srcRoot, sDir)
	if err != nil {
		return err
	}
	defer func() { _ = sf.Close() }()
	df, err := openDirRoot(dstRoot, dDir)
	if err != nil {
		return err
	}
	defer func() { _ = df.Close() }()

	if err := renameAt2FDs(sf, srcName, df, dstName, flags); err != nil {
		return err
	}
	if err := df.Sync(); err != nil {
		return err
	}
	if srcRoot != dstRoot || sDir != dDir {
		return sf.Sync()
	}
	return nil
}

func renameAt2FDs(srcDir *os.File, srcName string, dstDir *os.File, dstName string, flags uint) error {
	if err := ValidateName(srcName); err != nil {
		return err
	}
	if err := ValidateName(dstName); err != nil {
		return err
	}
	srcConn, err := srcDir.SyscallConn()
	if err != nil {
		return err
	}
	dstConn, err := dstDir.SyscallConn()
	if err != nil {
		return err
	}
	var renameErr error
	err = srcConn.Control(func(srcFD uintptr) {
		err2 := dstConn.Control(func(dstFD uintptr) {
			renameErr = unix.Renameat2(int(srcFD), srcName, int(dstFD), dstName, flags) //nolint:gosec // kernel file descriptor fits in int
		})
		if err2 != nil && renameErr == nil {
			renameErr = err2
		}
	})
	if err != nil {
		return err
	}
	if renameErr != nil {
		if errors.Is(renameErr, unix.EEXIST) || errors.Is(renameErr, unix.ENOTEMPTY) {
			return ErrExists
		}
		if errors.Is(renameErr, unix.EXDEV) {
			return ErrCrossDevice
		}
		return renameErr
	}
	return nil
}

func openDirRoot(root *os.Root, relDir string) (*os.File, error) {
	f, err := root.OpenFile(relDir, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, unix.ENOTDIR) {
			return nil, fmt.Errorf("%s: %w", relDir, ErrNotDir)
		}
		return nil, err
	}
	return f, nil
}

func fstatFile(f *os.File) (unix.Stat_t, error) {
	conn, err := f.SyscallConn()
	if err != nil {
		return unix.Stat_t{}, err
	}
	var (
		st      unix.Stat_t
		statErr error
	)
	if err := conn.Control(func(fd uintptr) {
		statErr = unix.Fstat(int(fd), &st) //nolint:gosec // kernel FD fits in int
	}); err != nil {
		return unix.Stat_t{}, err
	}
	return st, statErr
}

// CopyVerifyMove copies a regular file across subvolumes or disks, verifies
// the on-disk SHA-256 digest matches the source, applies destination folder
// group and permissions, flushes file and destination folder, moves it into
// place without replacing an existing file, and removes the source only after
// verifying the source inode has not been replaced.
func CopyVerifyMove(ctx context.Context, srcRoot *os.Root, srcRel string, dstRoot *os.Root, dstRel string, onProgress func(copied, total int64)) (err error) {
	srcClean, err := cleanRel(srcRel)
	if err != nil {
		return err
	}
	if srcClean == "." || isInternalRootPath(srcClean) {
		return ErrInvalidPath
	}
	dstDir, dstName, err := splitParentAndName(dstRel)
	if err != nil {
		return err
	}
	dstClean := dstName
	if dstDir != "." {
		dstClean = path.Join(dstDir, dstName)
	}
	if isInternalRootPath(dstClean) {
		return ErrInvalidPath
	}

	// Fast-fail if destination already exists (MoveNoReplace enforces atomicity later).
	if _, lerr := dstRoot.Lstat(dstClean); lerr == nil {
		return ErrExists
	} else if !errors.Is(lerr, fs.ErrNotExist) {
		return lerr
	}

	srcFile, err := srcRoot.OpenFile(srcClean, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { _ = srcFile.Close() }()
	srcStat, err := fstatFile(srcFile)
	if err != nil {
		return err
	}
	if srcStat.Mode&unix.S_IFMT != unix.S_IFREG {
		return fmt.Errorf("%s: %w", srcClean, ErrNotRegular)
	}

	dstDirFile, err := openDirRoot(dstRoot, dstDir)
	if err != nil {
		return err
	}
	defer func() { _ = dstDirFile.Close() }()

	tmpName := ".acasa-move-" + randomHex(12)
	tmpRel := tmpName
	if dstDir != "." {
		tmpRel = path.Join(dstDir, tmpName)
	}
	dstFile, err := dstRoot.OpenFile(tmpRel, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	cleaned := false
	cleanup := func() {
		if !cleaned {
			cleaned = true
			_ = dstRoot.Remove(tmpRel)
		}
	}
	defer func() {
		if err != nil {
			cleanup()
		}
	}()

	srcHash := sha256.New()
	buf := make([]byte, 128*1024)
	var copied int64
	for {
		if err = ctx.Err(); err != nil {
			_ = dstFile.Close()
			return err
		}
		n, rerr := srcFile.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if _, werr := dstFile.Write(chunk); werr != nil {
				_ = dstFile.Close()
				if isNoSpace(werr) {
					return ErrNoSpace
				}
				return werr
			}
			_, _ = srcHash.Write(chunk)
			copied += int64(n)
			if onProgress != nil {
				onProgress(copied, srcStat.Size)
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			_ = dstFile.Close()
			return rerr
		}
	}
	if err = copyFileModeAndGroup(dstFile, dstDirFile); err != nil {
		_ = dstFile.Close()
		return err
	}
	if err = dstFile.Sync(); err != nil {
		_ = dstFile.Close()
		if isNoSpace(err) {
			return ErrNoSpace
		}
		return err
	}

	// Re-read the flushed destination file to verify checksum integrity on disk.
	if _, err = dstFile.Seek(0, io.SeekStart); err != nil {
		_ = dstFile.Close()
		return err
	}
	dstHash := sha256.New()
	for {
		if err = ctx.Err(); err != nil {
			_ = dstFile.Close()
			return err
		}
		n, rerr := dstFile.Read(buf)
		if n > 0 {
			_, _ = dstHash.Write(buf[:n])
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			_ = dstFile.Close()
			return rerr
		}
	}
	if err = dstFile.Close(); err != nil {
		return err
	}
	if !bytes.Equal(srcHash.Sum(nil), dstHash.Sum(nil)) {
		return errors.New("checksum mismatch after cross-subvolume copy; original kept")
	}

	if err = renameAt2FDs(dstDirFile, tmpName, dstDirFile, dstName, unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	cleaned = true
	if err = dstDirFile.Sync(); err != nil {
		return err
	}

	// Only unlink the source if its path still refers to the same inode we copied.
	srcParent, srcName, err := splitParentAndName(srcClean)
	if err != nil {
		return err
	}
	sf, err := openDirRoot(srcRoot, srcParent)
	if err != nil {
		return err
	}
	defer func() { _ = sf.Close() }()

	curStat, err := fstatAtNoFollow(sf, srcName)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return err
	}
	if curStat.Dev == srcStat.Dev && curStat.Ino == srcStat.Ino {
		if err = unlinkAt(sf, srcName); err != nil && !errors.Is(err, unix.ENOENT) {
			return err
		}
		_ = sf.Sync()
	}
	return nil
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func syncRootDir(root *os.Root, relDir string) error {
	f, err := openDirRoot(root, relDir)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// isInternalName reports whether a top-level entry is acasa's hidden staging or trash folder.
func isInternalName(name string) bool {
	return name == stagingParentDir || name == trashParentDir
}

// copyFileModeAndGroup applies the destination folder's group and appropriate
// file permissions to stagedFile before moving it into place. Group bits are
// only granted when the file's group actually matches the destination folder's
// group (either already matching or after Chown succeeds).
func copyFileModeAndGroup(stagedFile *os.File, dstDir *os.File) error {
	dstStat, err := fstatFile(dstDir)
	if err != nil {
		return err
	}
	stagedStat, err := fstatFile(stagedFile)
	if err != nil {
		return err
	}

	groupMatched := stagedStat.Gid == dstStat.Gid
	if !groupMatched {
		if err := stagedFile.Chown(-1, int(dstStat.Gid)); err == nil {
			groupMatched = true
		} else if !errors.Is(err, unix.EPERM) && !errors.Is(err, fs.ErrPermission) {
			return err
		}
	}

	mode := fs.FileMode(0o600)
	dstPerm := fs.FileMode(dstStat.Mode).Perm()
	if groupMatched && dstPerm&0o070 != 0 {
		mode |= 0o060 & dstPerm
	}
	if dstPerm&0o007 != 0 {
		mode |= 0o004 & dstPerm
	}
	return stagedFile.Chmod(mode)
}
