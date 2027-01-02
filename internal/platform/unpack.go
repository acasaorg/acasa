package platform

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const unpackTime = 6 * time.Hour

// UnpackFolder puts what PackFolder has written into an empty folder. The file may be
// from somebody else, so tar runs in a unit of its own: it can write only to this
// folder, sees no data of this server, has no network, and can make no setuid file
// and no device. The caller has to look at the names and at the result itself.
func UnpackFolder(ctx context.Context, tar io.Reader, to string) error {
	if !filepath.IsAbs(to) || !Bindable(to) {
		return fmt.Errorf("systemd can't use the path %q", to)
	}
	args := func(folder string) []string {
		// Of the attributes, tar takes only those of users without more options.
		return []string{"tar", "--extract", "--file=-", "--directory=" + folder, "--numeric-owner", "--same-permissions", "--acls", "--xattrs", "--delay-directory-restore"}
	}
	var said bytes.Buffer
	if os.Geteuid() != 0 { // a test. Nobody else's files can be made
		cmd := exec.CommandContext(ctx, "tar", append(args(to)[1:], "--no-same-owner")...) //nolint:gosec // never a shell, and our own path
		cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		return unpacked(ctx, pipe(cmd, tar, &said))
	}
	const inside = "/tmp/app"
	unit := "acasa-unpack-" + strings.ToLower(rand.Text()) + ".service"
	run := []string{"--quiet", "--wait", "--pipe", "--collect", "--service-type=exec", "--unit=" + unit}
	for _, p := range []string{
		"ProtectSystem=strict", "ProtectHome=yes",
		"TemporaryFileSystem=/tmp /var /run /mnt /media /srv", `BindPaths="` + to + `":` + inside,
		"CapabilityBoundingSet=CAP_CHOWN CAP_FOWNER CAP_DAC_OVERRIDE", "NoNewPrivileges=yes",
		"PrivateNetwork=yes", "RestrictAddressFamilies=AF_UNIX",
		"PrivateDevices=yes", "PrivateIPC=yes", "ProtectClock=yes", "ProtectControlGroups=yes", "ProtectHostname=yes",
		"ProtectKernelLogs=yes", "ProtectKernelModules=yes", "ProtectKernelTunables=yes", "ProtectProc=invisible",
		"RestrictNamespaces=yes", "RestrictRealtime=yes", "RestrictSUIDSGID=yes", "LockPersonality=yes",
		"MemoryDenyWriteExecute=yes", "SystemCallArchitectures=native", "SystemCallFilter=@system-service",
		"UMask=0077", "MemoryMax=256M", "TasksMax=16", "Environment=LC_ALL=C",
		fmt.Sprintf("RuntimeMaxSec=%d", int(unpackTime.Seconds())),
	} {
		run = append(run, "--property="+p)
	}
	err := pipe(exec.CommandContext(ctx, "systemd-run", append(append(run, "--"), args(inside)...)...), tar, &said) //nolint:gosec // never a shell
	if ctx.Err() != nil {
		// systemd-run is gone, but not the unit that it started.
		stopping, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer stop()
		return errors.Join(ctx.Err(), ignoreUnknown(Systemctl(stopping, "stop", unit)))
	}
	return unpacked(ctx, err)
}

func unpacked(ctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil {
		return errors.Join(err, ctx.Err())
	}
	return fmt.Errorf("unpack the files of an app: %w", err)
}

// SyncDisk has everything on the disk of this folder written down when it returns.
func SyncDisk(folder string) error {
	f, err := os.Open(folder) //nolint:gosec // our own path
	if err != nil {
		return err
	}
	return errors.Join(unix.Syncfs(int(f.Fd())), f.Close()) //nolint:gosec // a file descriptor
}
