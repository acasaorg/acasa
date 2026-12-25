// Package platform is the only place that knows which distribution is running,
// and the only one that starts the system's own programs.
package platform

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// supported are the systems on which every version is tested.
var supported = map[string][]string{
	"debian": {"13"},
	"ubuntu": {"24.04", "26.04"},
}

// System is the distribution of a server.
type System struct{ ID, Version, Name string }

// Supported says whether acasa is tested on it.
func (s System) Supported() bool { return slices.Contains(supported[s.ID], s.Version) }

// Current reads which system is running.
func Current() (System, error) {
	f, err := os.Open("/etc/os-release")
	if err != nil {
		return System{}, err
	}
	defer func() { _ = f.Close() }()
	return parse(f)
}

func parse(r io.Reader) (System, error) {
	values := map[string]string{}
	lines := bufio.NewScanner(r)
	for lines.Scan() {
		key, value, _ := strings.Cut(lines.Text(), "=")
		values[key] = strings.Trim(value, `"'`)
	}
	s := System{ID: values["ID"], Version: values["VERSION_ID"], Name: values["PRETTY_NAME"]}
	if s.Name == "" {
		s.Name = strings.TrimSpace(s.ID + " " + s.Version)
	}
	return s, lines.Err()
}

// HasSystemd says whether systemd runs the server.
func HasSystemd() bool {
	_, err := os.Stat("/run/systemd/system")
	return err == nil
}

// Systemctl asks systemd to do something with units.
func Systemctl(ctx context.Context, args ...string) error {
	return run(ctx, "systemctl", args...)
}

// AddUsers creates the system users that a file in /etc/sysusers.d describes.
func AddUsers(ctx context.Context, file string) error {
	return run(ctx, "systemd-sysusers", file)
}

// Lsblk describes every disk and what is built on it, as JSON with sizes in bytes.
// It only reads /sys, /proc and what udev knows, and opens no disk without root.
func Lsblk(ctx context.Context, columns ...string) ([]byte, error) {
	var problems bytes.Buffer
	cmd := exec.CommandContext(ctx, "lsblk", "--json", "--bytes", "--output", strings.Join(columns, ",")) //nolint:gosec // never a shell, and internal/storage names the columns
	cmd.Stderr = &problems
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("lsblk: %w", err), errors.New(strings.TrimSpace(problems.String())))
	}
	return out, nil
}

func run(ctx context.Context, program string, args ...string) error {
	out, err := exec.CommandContext(ctx, program, args...).CombinedOutput() //nolint:gosec // only the two programs above, and never a shell
	if err != nil {
		return errors.Join(fmt.Errorf("%s %s: %w", program, strings.Join(args, " "), err), errors.New(strings.TrimSpace(string(out))))
	}
	return nil
}
