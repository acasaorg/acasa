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

// PackFolder writes everything in a folder into a new tar file, which only root can
// read, with the owners as numbers, rights, times, attributes, links and holes. The
// files must not change meanwhile. The result is on the disk afterwards.
func PackFolder(ctx context.Context, from, to string) (err error) {
	if !filepath.IsAbs(from) || !filepath.IsAbs(to) {
		return errors.New("a folder to pack needs its whole path")
	}
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY|unix.O_NOFOLLOW, 0o600) //nolint:gosec // our own path
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, out.Close())
		if err != nil {
			err = errors.Join(err, os.Remove(to))
		}
	}()
	// In the order of their names, so that restic finds the same pieces again.
	cmd := exec.CommandContext(ctx, "tar", "--create", "--file=-", "--directory="+from, "--format=pax", "--pax-option=delete=atime,delete=ctime", "--sort=name", //nolint:gosec // never a shell, and our own path
		"--numeric-owner", "--acls", "--xattrs", "--sparse", "--one-file-system", "--warning=no-file-ignored", ".")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	cmd.WaitDelay = waitForChildren
	var said bytes.Buffer
	cmd.Stdout, cmd.Stderr = out, &said
	if err := cmd.Run(); err != nil { // also 1: a file has changed
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if bytes.Contains(said.Bytes(), []byte("No space left on device")) || bytes.Contains(said.Bytes(), []byte("Disk quota exceeded")) {
			return ErrNoSpace
		}
		return fmt.Errorf("tar: %w", err) // without names of files, which are private
	}
	if err := out.Sync(); errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT) {
		return ErrNoSpace
	} else if err != nil {
		return err
	}
	return nil
}
