// Package installer puts acasa on a server and takes it away again. Every path
// and the reasons are in docs/design/2026-12-24-installation.md.
package installer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/semver"
	"golang.org/x/sys/unix"

	"github.com/acasaorg/acasa/internal/hostd"
	"github.com/acasaorg/acasa/internal/platform"
)

const (
	home      = "/var/lib/acasa"
	releases  = home + "/releases"
	current   = releases + "/current"
	core      = home + "/core"
	hostdDir  = home + "/hostd"
	stateFile = home + "/installation.json"
	journal   = home + "/updater/journal.json" // exists while an update is open
	config    = "/etc/acasa"
	unitsDir  = "/etc/systemd/system"
	portFile  = unitsDir + "/acasad.socket.d/port.conf"
	usersFile = "/etc/sysusers.d/acasa.conf"
	command   = "/usr/local/bin/acasa"
	program   = current + "/bin/acasa" // where the command leads
	lockFile  = "/run/acasa-install.lock"

	account     = "acasa" // the Linux user of acasad
	defaultPort = 80
	needed      = 1 << 30 // bytes of free space
	startTime   = 30 * time.Second
)

// The parts of a release. The last units start first, and stop last.
var (
	programs = []string{"acasa", "acasa-filed", "acasa-hostd", "acasa-updater", "acasad"}
	units    = []string{"acasad.service", "acasad.socket", "acasa-hostd.service"}
)

// Options says what to install.
type Options struct {
	Release string // the unpacked folder with bin and units
	Version string
	Port    int // 0 keeps the port of before, or takes 80
	Out     io.Writer
}

// Install looks first and changes nothing until everything fits. Every step can
// run again, so after a power cut the same command finishes the work.
func Install(ctx context.Context, o Options) error {
	unix.Umask(0o022) // acasad reads most of these files, whatever the caller's umask is
	if os.Geteuid() != 0 {
		return errors.New("this needs root. Use: sudo acasa install")
	}
	unlock, err := lockInstall()
	if err != nil {
		return err
	}
	defer unlock()
	if err := look(ctx, &o); err != nil {
		return err
	}
	say := func(text string) { _, _ = fmt.Fprintln(o.Out, text) }

	if s, err := loadState(); err != nil {
		return err
	} else if s.Version != "" && s.Version != o.Version {
		say(fmt.Sprintf("This server has data of acasa %s. After this, only %s or newer can read it", s.Version, o.Version))
	}
	if err := removeNewFiles(); err != nil {
		return err
	}
	say("Creating the user and the folders")
	uid, gid, err := addUser(ctx)
	if err != nil {
		return err
	}
	for _, f := range []struct {
		path     string
		mode     os.FileMode
		uid, gid int
	}{
		{home, 0o755, 0, 0},
		{releases, 0o755, 0, 0},
		{core, 0o700, uid, gid},
		{hostdDir, 0o700, 0, 0},
		{config, 0o755, 0, 0},
	} {
		if err := makeFolder(f.path, f.mode, f.uid, f.gid); err != nil {
			return err
		}
	}

	say("Copying acasa " + o.Version)
	target := filepath.Join(releases, o.Version)
	if err := stageRelease(o.Release, target); err != nil {
		return err
	}
	// From here on, nobody can become the owner with the old setup code.
	if err := eachUnit(ctx, "stop"); err != nil {
		return err
	}
	// Until the end this isn't finished, so a newer version may continue it.
	if err := saveState(state{Version: o.Version}); err != nil {
		return err
	}
	if err := placeRelease(target); err != nil {
		return err
	}
	if err := link(o.Version, current); err != nil {
		return err
	}
	if err := link(program, command); err != nil {
		return err
	}
	for _, unit := range units {
		if err := copyFile(filepath.Join(target, "units", unit), filepath.Join(unitsDir, unit), 0o644); err != nil {
			return err
		}
	}
	if err := savePort(o.Port); err != nil {
		return err
	}
	code, err := hostd.CreateSetupCode(hostdDir)
	if err != nil && !errors.Is(err, hostd.ErrHasOwner) {
		return err
	}
	if err := flush(home, "/etc", "/usr/local/bin"); err != nil {
		return err
	}

	say("Starting acasa")
	if err := platform.Systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	if err := platform.Systemctl(ctx, append([]string{"enable", "--now"}, units...)...); err != nil {
		return err
	}
	if err := waitForAnswer(ctx, o.Port); err != nil {
		return err
	}
	// "Finished" must not be there before the links that start acasa at boot.
	if err := flush("/etc"); err != nil {
		return err
	}
	if err := saveState(state{Version: o.Version, Finished: true}); err != nil {
		return err
	}

	say("\nacasa is running. Open this address on a device in your home:\n\n  " + address(ctx, o.Port))
	if code != "" {
		say("\nIt asks for this setup code, so that nobody else can take your server:\n\n  " + code)
	}
	return nil
}

// look finds every reason not to install, so that nobody fixes them one by one.
func look(ctx context.Context, o *Options) error {
	if os.Geteuid() != 0 {
		return errors.New("this needs root. Use: sudo acasa install")
	}
	var problems []error
	problem := func(format string, args ...any) { problems = append(problems, fmt.Errorf(format, args...)) }

	system, err := platform.Current()
	switch {
	case err != nil:
		problem("can't tell which system this is: %w", err)
	case !system.Supported():
		problem("%s isn't supported. acasa runs on Debian 13 and Ubuntu 24.04 or 26.04", system.Name)
	}
	if !platform.HasSystemd() {
		problem("systemd isn't running this server")
	}
	if err := complete(o.Release); err != nil {
		problem("this download isn't complete: %w", err)
	}
	if err := checkVersion(o.Version); err != nil {
		problems = append(problems, err)
	}
	if err := noOpenUpdate(); err != nil {
		problems = append(problems, err)
	}
	u, err := user.Lookup(account)
	if err == nil && u.HomeDir != core {
		problem("somebody on this server is called %s, and acasa needs that name for itself", account)
	}
	groups, groupErr := os.ReadFile("/etc/group")
	users, userErr := os.ReadFile("/etc/passwd")
	if readErr := errors.Join(groupErr, userErr); readErr != nil {
		problem("can't read the groups of this server: %w", readErr)
	} else if others, found := groupMembers(string(groups), string(users), account); len(others) > 0 {
		// They could talk to acasa-hostd, which runs as root.
		problem("the group %s must be for acasa alone. Take these out of it: %s", account, strings.Join(others, ", "))
	} else if found && err != nil {
		problem("this server has a group %s already without a user. If a previous install was interrupted, remove it with: groupdel %s", account, account)
	}
	if ours, err := isOurs(command); err != nil {
		problem("can't read %s: %w", command, err)
	} else if !ours {
		problem("%s belongs to another program. Move it away first", command)
	}
	for _, unit := range units {
		path := filepath.Join(unitsDir, unit)
		if ours, err := isOurUnit(path); err != nil {
			problem("can't read %s: %w", path, err)
		} else if !ours {
			problem("%s belongs to another service. Move it away first", path)
		}
	}
	if ours, err := isOurUnit(portFile); err != nil {
		problem("can't read %s: %w", portFile, err)
	} else if !ours {
		problem("%s belongs to another service. Move it away first", portFile)
	}
	for _, folder := range []string{home, releases, core, hostdDir, config} {
		if info, err := os.Lstat(folder); err == nil && !info.IsDir() {
			problem("%s must be a folder, not a link or file", folder)
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			problem("can't read %s: %w", folder, err)
		}
	}
	spacePath := filepath.Dir(home)
	if info, err := os.Lstat(home); err == nil && info.IsDir() {
		spacePath = home
	}
	var disk unix.Statfs_t
	if err := unix.Statfs(spacePath, &disk); err != nil {
		problem("can't read how much space is free: %w", err)
	} else if free := disk.Bavail * uint64(disk.Bsize); free < needed { //nolint:gosec // a block size is never negative
		problem("%s has only %d MB of free space, and acasa needs 1 GB", spacePath, free>>20)
	} else if disk.Flags&unix.ST_NOEXEC != 0 {
		problem("no program may run from %s, because it is mounted with noexec", spacePath)
	}
	before, err := readPort()
	if o.Port == 0 {
		o.Port = before
	}
	if o.Port == 0 && err != nil {
		problem("can't read the port of before. Choose one, for example: --port 80. %w", err)
	} else if o.Port < 1 || o.Port > 65535 {
		problem("%d is not a port", o.Port)
	} else if o.Port != before || platform.Systemctl(ctx, "is-active", "--quiet", "acasad.socket") != nil {
		var lc net.ListenConfig
		ln, err := lc.Listen(ctx, "tcp", ":"+strconv.Itoa(o.Port))
		if err != nil {
			problem("another program uses port %d. Stop it, or choose another port, for example: --port 8080", o.Port)
		} else {
			_ = ln.Close()
		}
	}
	return errors.Join(problems...)
}

// checkVersion leaves another version to the update, which can go back. One that
// never finished doesn't count. An old one can't read what a newer one wrote.
func checkVersion(version string) error {
	s, err := loadState()
	if err != nil {
		return err
	}
	switch {
	case s.Finished && s.Version != version:
		return fmt.Errorf("acasa %s is installed already, and this is %s", s.Version, version)
	case semver.Compare(version, s.Version) < 0:
		return fmt.Errorf("this server has data of acasa %s, which %s can't read. Install %s or newer", s.Version, version, s.Version)
	}
	return nil
}

func noOpenUpdate() error {
	if _, err := os.Lstat(journal); !errors.Is(err, fs.ErrNotExist) {
		return errors.New("an update is running or was interrupted. Restart the server, and it finishes or goes back")
	}
	return nil
}

func complete(release string) error {
	for folder, names := range map[string][]string{"bin": programs, "units": units} {
		for _, name := range names {
			info, err := os.Lstat(filepath.Join(release, folder, name))
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("%s is not a file", name)
			}
		}
	}
	return nil
}

// groupMembers reads /etc/group (name, password, number, members), and
// /etc/passwd (name, password, number, number of the main group). It leaves out
// the user with the same name.
func groupMembers(groups, users, name string) (others []string, found bool) {
	number := ""
	for line := range strings.Lines(groups) {
		if parts := strings.Split(strings.TrimSpace(line), ":"); len(parts) == 4 && parts[0] == name {
			number, found = parts[2], true
			others = strings.FieldsFunc(parts[3], func(r rune) bool { return r == ',' })
		}
	}
	for line := range strings.Lines(users) {
		if parts := strings.Split(line, ":"); found && len(parts) > 3 && parts[3] == number {
			others = append(others, parts[0])
		}
	}
	slices.Sort(others)
	return slices.DeleteFunc(slices.Compact(others), func(other string) bool { return other == name }), found
}

func addUser(ctx context.Context) (uid, gid int, err error) {
	line := fmt.Sprintf("# The user of acasad. It can't sign in.\nu %s - \"acasa\" %s\n", account, core)
	if err := os.MkdirAll(filepath.Dir(usersFile), 0o755); err != nil { //nolint:gosec // everybody may read it
		return 0, 0, err
	}
	if err := writeFile(usersFile, []byte(line), 0o644); err != nil {
		return 0, 0, err
	}
	if err := platform.AddUsers(ctx, usersFile); err != nil {
		return 0, 0, err
	}
	u, err := user.Lookup(account)
	if err != nil {
		return 0, 0, err
	}
	uid, err = strconv.Atoi(u.Uid)
	if err != nil {
		return 0, 0, err
	}
	gid, err = strconv.Atoi(u.Gid)
	if err == nil && (uid == 0 || gid == 0) {
		err = errors.New("the user acasa has root rights")
	}
	return uid, gid, err
}

func waitForAnswer(ctx context.Context, port int) error {
	ctx, stop := context.WithTimeout(ctx, startTime)
	defer stop()
	url := "http://127.0.0.1:" + strconv.Itoa(port) + "/api/v1/health"
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		if res, err := http.DefaultClient.Do(req); err == nil {
			_ = res.Body.Close()
			if res.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return errors.New("acasa is installed but doesn't answer. This command shows why: journalctl -u acasad -u acasa-hostd")
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// address is how other devices at home reach this server.
func address(ctx context.Context, port int) string {
	host := "127.0.0.1"
	var d net.Dialer
	// UDP sends nothing yet. The system only picks the network card it would use.
	if conn, err := d.DialContext(ctx, "udp", "192.0.2.1:9"); err == nil {
		if a, ok := conn.LocalAddr().(*net.UDPAddr); ok {
			host = a.IP.String()
		}
		_ = conn.Close()
	}
	if port == defaultPort {
		return "http://" + host
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(port))
}

// eachUnit asks systemd to do something with every acasa unit that is there.
// The port goes first, or the next visitor would start acasad again.
func eachUnit(ctx context.Context, action ...string) error {
	for _, unit := range []string{"acasad.socket", "acasad.service", "acasa-hostd.service"} {
		path := filepath.Join(unitsDir, unit)
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		ours, err := isOurUnit(path)
		if err != nil {
			return err
		}
		if !ours {
			continue
		}
		if err := platform.Systemctl(ctx, append(action, unit)...); err != nil {
			return err
		}
	}
	return nil
}

func lockInstall() (func(), error) {
	f, err := os.OpenFile(lockFile, os.O_CREATE|os.O_RDWR|unix.O_CLOEXEC, 0o600) //nolint:gosec // fixed lock path
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil { //nolint:gosec // a file number always fits
		_ = f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errors.New("another acasa install or uninstall is already running")
		}
		return nil, err
	}
	return func() {
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN) //nolint:gosec // a file number always fits
		_ = f.Close()
	}, nil
}

// Uninstall removes the programs and keeps every piece of data. The command
// itself goes last, so after a power cut it can run again.
func Uninstall(ctx context.Context, out io.Writer) error {
	if os.Geteuid() != 0 {
		return errors.New("this needs root. Use: sudo acasa uninstall")
	}
	unlock, err := lockInstall()
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := os.Lstat(home); errors.Is(err, fs.ErrNotExist) {
		return errors.New("acasa isn't installed on this server")
	}
	if err := noOpenUpdate(); err != nil {
		return err
	}
	if err := eachUnit(ctx, "disable", "--now"); err != nil {
		return err
	}
	for _, unit := range units {
		path := filepath.Join(unitsDir, unit)
		if ours, err := isOurUnit(path); err != nil {
			return err
		} else if !ours {
			_, _ = fmt.Fprintf(out, "leaving %s alone because it doesn't belong to acasa\n", path)
			continue
		}
		if err := remove(path); err != nil {
			return err
		}
	}
	if ours, err := isOurUnit(portFile); err != nil {
		return err
	} else if ours {
		if err := remove(portFile); err != nil {
			return err
		}
	} else {
		_, _ = fmt.Fprintf(out, "leaving %s alone because it doesn't belong to acasa\n", portFile)
	}
	if err := removeEmptyDir(filepath.Dir(portFile)); err != nil {
		return err
	}
	if err := platform.Systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	// Persist unit removal on /etc before deleting programs under /var.
	if err := flush("/etc"); err != nil {
		return err
	}
	s, err := loadState()
	if err != nil {
		return err
	}
	if s.Version != "" {
		if err := saveState(state{Version: s.Version}); err != nil {
			return err
		}
	}
	if err := removeReleases(); err != nil {
		return err
	}
	if ours, err := isOurs(command); err != nil {
		return err
	} else if ours {
		if err := remove(command); err != nil {
			return err
		}
	} else {
		_, _ = fmt.Fprintf(out, "leaving %s alone because it belongs to another program\n", command)
	}
	if err := removeNewFiles(); err != nil {
		return err
	}
	if err := flush(home, "/etc", filepath.Dir(command)); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, `acasa is removed. These are still here, and installing acasa again continues with them:

  %s    accounts and settings
  %s   admin passwords and the audit log
  %s          configuration

Delete them only if you never want them back.
`, core, hostdDir, config)
	return nil
}
