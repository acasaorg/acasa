package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// CopyFolder makes a copy with the same owners, rights, times, attributes, hard links
// and holes, and never follows a link. It is on the disk afterwards. Where the disk can
// share blocks, it takes no space at first.
func CopyFolder(ctx context.Context, from, to string) error {
	if !filepath.IsAbs(from) || !filepath.IsAbs(to) {
		return errors.New("a folder to copy needs its whole path")
	}
	cmd := exec.CommandContext(ctx, "cp", "--archive", "--reflink=auto", "--no-target-directory", "--", from, to) //nolint:gosec // never a shell, and both are our own paths
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	cmd.WaitDelay = waitForChildren
	if out, err := cmd.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if bytes.Contains(out, []byte("No space left on device")) || bytes.Contains(out, []byte("Disk quota exceeded")) {
			return ErrNoSpace
		}
		return fmt.Errorf("cp: %w", err) // without names of files, which are private
	}
	f, err := os.Open(to) //nolint:gosec // our own path
	if err != nil {
		return err
	}
	err = errors.Join(unix.Syncfs(int(f.Fd())), f.Close()) //nolint:gosec // a file descriptor
	if errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT) {
		return ErrNoSpace // some disks notice it only now
	}
	return err
}

// SharesBlocks says whether a copy takes no space at first on this disk.
func SharesBlocks(path string) bool {
	var fs unix.Statfs_t
	return unix.Statfs(path, &fs) == nil && uint32(fs.Type) == unix.BTRFS_SUPER_MAGIC //nolint:gosec // a magic number of 32 bits
}
