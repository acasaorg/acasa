package platform

import (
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
)

// Restic is one run of the restic that belongs to acasa.
type Restic struct {
	Program    string
	Repository string    // the only folder that it may change, and only with Write
	Write      bool      // without it, restic can write nowhere
	Files      string    // what it backs up, by names inside this folder. Can be empty
	Root       string    // an empty folder of ours, which restic sees as "/"
	Key        string    // the password of the repository
	Args       []string  // the command and its options
	Out        io.Writer // what it prints
}

const (
	resticMemory = "512M"
	resticTime   = 6 * time.Hour
)

// Run starts restic. When this program has root rights, restic gets none of
// them: it runs in a unit of its own, where it sees nothing but these folders,
// and no network. The key goes through its input, because everybody on the
// server can read the arguments of a program.
func (r Restic) Run(ctx context.Context) error {
	if os.Geteuid() != 0 { // a test. There are no rights to take away
		cmd := exec.CommandContext(ctx, r.Program, r.arguments(r.Repository)...) //nolint:gosec // our own program, and never a shell
		cmd.Env, cmd.Dir = []string{"TMPDIR=" + os.TempDir()}, r.Files
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		return pipe(cmd, strings.NewReader(r.Key), r.Out)
	}
	program, err := filepath.EvalSymlinks(r.Program)
	if err != nil {
		return err
	}
	unit := "acasa-restic-" + strings.ToLower(rand.Text()) + ".service"
	args, err := r.limits(program)
	if err != nil {
		return err
	}
	args = append(args, "--unit="+unit, "--", program)
	err = pipe(exec.CommandContext(ctx, "systemd-run", append(args, r.arguments(inRepository)...)...), strings.NewReader(r.Key), r.Out) //nolint:gosec // never a shell
	if ctx.Err() != nil {
		// systemd-run is gone, but not the unit that it started.
		stopping, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer stop()
		return errors.Join(ctx.Err(), ignoreUnknown(Systemctl(stopping, "stop", unit)))
	}
	return err
}

func (r Restic) arguments(repository string) []string {
	// Without a cache, everything comes from the backup itself.
	return append([]string{"--repo", repository, "--password-file", "/dev/stdin", "--no-cache", "--json"}, r.Args...)
}

// Where restic finds its folders inside its unit.
const (
	inRepository = "/repository"
	inFiles      = "/files"
)

func (r Restic) limits(program string) ([]string, error) {
	for _, path := range []string{program, r.Repository, r.Files} {
		if !filepath.IsAbs(path) && path != "" || !Bindable(path) {
			return nil, fmt.Errorf("systemd can't use the path %q", path)
		}
	}
	bind := func(from, to string) string { return `"` + from + `":` + to }
	properties := []string{
		"RootDirectory=" + r.Root, "MountAPIVFS=yes", "ProtectSystem=strict",
		"ProtectHome=yes", // or it could write to /root, which systemd makes in our empty folder
		"BindReadOnlyPaths=" + bind(program, program),
		"TemporaryFileSystem=/tmp",
		"CapabilityBoundingSet=", "NoNewPrivileges=yes", "PrivateNetwork=yes", "RestrictAddressFamilies=AF_UNIX",
		"PrivateDevices=yes", "PrivateIPC=yes", "ProtectClock=yes", "ProtectControlGroups=yes", "ProtectHostname=yes",
		"ProtectKernelLogs=yes", "ProtectKernelModules=yes", "ProtectKernelTunables=yes", "ProtectProc=invisible",
		"RestrictNamespaces=yes", "RestrictRealtime=yes", "RestrictSUIDSGID=yes", "LockPersonality=yes",
		"MemoryDenyWriteExecute=yes", "SystemCallArchitectures=native", "SystemCallFilter=@system-service",
		"UMask=0077", "MemoryMax=" + resticMemory, "TasksMax=64",
		fmt.Sprintf("RuntimeMaxSec=%d", int(resticTime.Seconds())),
	}
	if r.Write {
		properties = append(properties, "BindPaths="+bind(r.Repository, inRepository))
	} else {
		properties = append(properties, "BindReadOnlyPaths="+bind(r.Repository, inRepository))
	}
	if r.Files != "" {
		properties = append(properties, "BindReadOnlyPaths="+bind(r.Files, inFiles), "WorkingDirectory="+inFiles)
	}
	args := []string{"--quiet", "--wait", "--pipe", "--collect", "--service-type=exec"}
	for _, p := range properties {
		args = append(args, "--property="+p)
	}
	return args, nil
}

// Bindable says whether systemd takes the path as it is. These characters mean
// something else to it.
func Bindable(path string) bool {
	return !strings.ContainsFunc(path, func(c rune) bool { return c < ' ' || c == 0x7f || strings.ContainsRune(`"'\:%$`, c) })
}

// ignoreUnknown is for a unit that ended by itself just before.
func ignoreUnknown(err error) error {
	if err != nil && strings.Contains(err.Error(), "not loaded") {
		return nil
	}
	return err
}
