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
	"os/user"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// supported are the systems on which every version is tested. acasa installs on
// any other one too, if Missing finds nothing.
var supported = map[string][]string{
	"debian": {"13"},
	"ubuntu": {"26.04"},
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

// oldestSystemd is the first that knows every protection in install/units. An
// older one ignores those that it doesn't know, and acasad would have more rights.
const oldestSystemd = 247

// Missing says what acasa needs and this server doesn't have, on any distribution.
func Missing(ctx context.Context) []error {
	if !HasSystemd() {
		return []error{errors.New("systemd isn't running this server, and acasa can't start without it")}
	}
	var problems []error
	out, err := exec.CommandContext(ctx, "systemctl", "--version").Output()
	if version, readErr := systemdVersion(string(out)); err != nil || readErr != nil {
		problems = append(problems, fmt.Errorf("can't tell the version of systemd: %w", errors.Join(err, readErr)))
	} else if version < oldestSystemd {
		problems = append(problems, fmt.Errorf("this server has systemd %d, and acasa needs %d or newer. A newer version of your system has it", version, oldestSystemd))
	}
	if _, err := exec.LookPath("systemd-sysusers"); err != nil {
		problems = append(problems, errors.New("the program systemd-sysusers is missing. It belongs to systemd, and some systems have it in a package of its own"))
	}
	return problems
}

// systemdVersion reads "systemd 257 (257.9-1~deb13u1)".
func systemdVersion(text string) (int, error) {
	fields := strings.Fields(text)
	if len(fields) < 2 {
		return 0, fmt.Errorf("systemctl says %q", text)
	}
	number, _, _ := strings.Cut(fields[1], ".")
	number, _, _ = strings.Cut(number, "~")
	return strconv.Atoi(number)
}

// Systemctl asks systemd to do something with units.
func Systemctl(ctx context.Context, args ...string) error {
	return run(ctx, "systemctl", args...)
}

// Until systemd 254, a login prompt that is about to start keeps a copy of every
// open port, for up to 5 seconds after the server has started.
const (
	portTime = 10 * time.Second
	portWait = time.Second
)

// Start is Systemctl for a command that also starts the socket unit. When the
// port is still in use, it tries again for a while, and at least once, because the
// other units can take longer than that. Any other failure counts at once.
func Start(ctx context.Context, socket string, args ...string) error {
	return start(ctx, portTime, portWait, socket, args...)
}

func start(ctx context.Context, limit, wait time.Duration, socket string, args ...string) error {
	end := time.Now().Add(limit)
	for again := false; ; again = true {
		err := Systemctl(ctx, args...)
		if err == nil || again && time.Now().After(end) {
			return err
		}
		if state, stateErr := UnitActiveState(ctx, socket); stateErr != nil || state != "failed" {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
	}
}

// UnitActiveState returns systemd's active state for unit (e.g. "active",
// "inactive", "failed", "activating"). systemctl exits non-zero for inactive
// or failed units while still printing the state to stdout.
func UnitActiveState(ctx context.Context, unit string) (string, error) {
	cmd := exec.CommandContext(ctx, "systemctl", "is-active", "--", unit) //nolint:gosec // argument list, never a shell
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	state := strings.TrimSpace(string(out))
	if err == nil {
		return state, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && state != "" {
		return state, nil
	}
	return "", err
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

// Running returns the ID of the current start of a unit, or an error when it
// doesn't run.
func Running(ctx context.Context, unit string) (string, error) {
	values, err := show(ctx, unit)
	if err != nil {
		return "", err
	}
	if values["ActiveState"] != "active" {
		return "", fmt.Errorf("%s is %s", unit, values["ActiveState"])
	}
	return values["InvocationID"], nil
}

// Fails returns an error when a unit has failed, or crashes again and again. One
// that has ended, or had nothing to do, is fine.
func Fails(ctx context.Context, unit string) error {
	values, err := show(ctx, unit)
	if err != nil {
		return err
	}
	return fails(unit, values)
}

func fails(unit string, values map[string]string) error {
	if values["ActiveState"] == "failed" {
		return fmt.Errorf("%s has failed", unit)
	}
	if restarts, _ := strconv.Atoi(values["NRestarts"]); restarts > 1 { // only a service has this number
		return fmt.Errorf("%s has started again %d times", unit, restarts)
	}
	return nil
}

func show(ctx context.Context, unit string) (map[string]string, error) {
	out, err := exec.CommandContext(ctx, "systemctl", "show", "--property=ActiveState,InvocationID,NRestarts", unit).Output() //nolint:gosec // never a shell
	if err != nil {
		return nil, err
	}
	values := map[string]string{}
	for line := range strings.Lines(string(out)) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		values[key] = value
	}
	return values, nil
}

// RunAs runs one of acasa's own programs as another user, without any other
// rights and without this program's environment.
func RunAs(ctx context.Context, name, program string, args ...string) error {
	who, err := withoutRoot(name)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, program, args...) //nolint:gosec // our own program, and never a shell
	cmd.Env, cmd.Dir = []string{}, "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: who}
	return output(cmd)
}

// withoutRoot looks a user up, and refuses one with root rights.
func withoutRoot(name string) (*syscall.Credential, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return nil, err
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return nil, err
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return nil, err
	}
	if uid == 0 || gid == 0 {
		return nil, fmt.Errorf("%s has root rights", name)
	}
	return &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}, nil
}

// Version asks one of acasa's own programs for its name and version.
func Version(ctx context.Context, program string) (string, error) {
	ctx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	out, err := exec.CommandContext(ctx, program, "version").Output() //nolint:gosec // our own program, and never a shell
	if err != nil {
		return "", fmt.Errorf("%s version: %w", program, err)
	}
	return strings.TrimSpace(string(out)), nil
}

func run(ctx context.Context, program string, args ...string) error {
	return output(exec.CommandContext(ctx, program, args...)) //nolint:gosec // only the programs above, and never a shell
}

// A child that a program left behind can hold its output open for ever.
var waitForChildren = 10 * time.Second

func output(cmd *exec.Cmd) error {
	cmd.WaitDelay = waitForChildren
	out, err := cmd.CombinedOutput()
	if err != nil {
		program, args := cmd.Args[0], cmd.Args[1:]
		return errors.Join(fmt.Errorf("%s %s: %w", program, strings.Join(args, " "), err), errors.New(strings.TrimSpace(string(out))))
	}
	return nil
}
