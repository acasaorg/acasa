package platform

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// ErrNoSpace reports that Compose failed because a filesystem ran out of space.
var ErrNoSpace = errors.New("not enough disk space")

// Compose is one invocation of the bundled acasa-compose binary. It runs
// directly without a shell, with a minimal environment and --env-file /dev/null
// so nothing from the host environment or stray .env files leaks into the app.
type Compose struct {
	Program string   // path to acasa-compose
	Dir     string   // root-only working directory (e.g. /var/lib/acasa/apps/<id>/.acasa)
	Socket  string   // Docker socket path; defaults to /var/run/docker.sock
	Project string   // Compose project name, such as acasa-uptime-kuma
	File    string   // path to the checked, resolved compose YAML
	Args    []string // subcommand and flags (e.g. "pull", "up", "-d", "--pull", "never")
}

// knownProblems are what Docker says when a container can't start, for the log.
var knownProblems = []string{
	"port is already allocated", "address already in use", "no such image", "no such container", "network not found", "already in use by container",
	"input/output error", "cannot connect to the docker daemon", "oci runtime create failed", "failed to mount", "layer does not exist", "is unhealthy",
}

// Run executes Compose and returns a sanitized error without raw Compose output
// (which could repeat part of a Compose file or a secret).
func (c Compose) Run(ctx context.Context) error {
	if c.Program == "" || c.Dir == "" || c.Project == "" || c.File == "" || len(c.Args) == 0 {
		return errors.New("compose invocation is incomplete")
	}
	if !filepath.IsAbs(c.Dir) || !filepath.IsAbs(c.File) {
		return errors.New("compose paths must be absolute")
	}
	socket := c.Socket
	if socket == "" {
		socket = "/var/run/docker.sock"
	}
	args := make([]string, 0, 6+len(c.Args))
	args = append(args, "--env-file", "/dev/null", "-p", c.Project, "-f", c.File)
	args = append(args, c.Args...)

	cmd := exec.CommandContext(ctx, c.Program, args...) //nolint:gosec // bundled compose binary, never a shell
	cmd.Dir = c.Dir
	cmd.Env = []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + os.TempDir(),
		"DOCKER_CONFIG=/nonexistent",
		"DOCKER_HOST=unix://" + socket,
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	cmd.WaitDelay = waitForChildren

	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	lower := strings.ToLower(string(out))
	if strings.Contains(lower, "no space left on device") || strings.Contains(lower, "enospc") {
		return fmt.Errorf("compose %s: %w", c.Args[0], ErrNoSpace)
	}
	if ctx.Err() != nil {
		return fmt.Errorf("compose %s: %w", c.Args[0], ctx.Err())
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		// What Compose says can hold a secret of an app, so only words of ours get out.
		for _, known := range knownProblems {
			if strings.Contains(lower, known) {
				return fmt.Errorf("compose %s exited with status %d: %s", c.Args[0], exitErr.ExitCode(), known)
			}
		}
		return fmt.Errorf("compose %s exited with status %d", c.Args[0], exitErr.ExitCode())
	}
	return fmt.Errorf("compose %s: %w", c.Args[0], err)
}
