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
	"github.com/acasaorg/acasa/internal/release"
)

const (
	needed    = 1 << 30 // bytes of free space
	startTime = 30 * time.Second
)

var at = release.At("/")

// Options says what to install.
type Options struct {
	Release string // the unpacked folder with bin, units and version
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
	unlock, err := alone()
	if err != nil {
		return err
	}
	defer unlock()
	if err := look(ctx, &o); err != nil {
		return err
	}
	say := func(text string) { _, _ = fmt.Fprintln(o.Out, text) }

	if system, err := platform.Current(); err != nil || !system.Supported() {
		name := system.Name
		if name == "" {
			name = "this system"
		}
		say("acasa isn't tested on " + name + ", only on Debian 13 and Ubuntu 26.04. This server has what it needs, so it installs anyway")
	}
	if s, err := at.LoadState(); err != nil {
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
		{at.Home, 0o755, 0, 0},
		{at.Releases, 0o755, 0, 0},
		{at.Core, 0o700, uid, gid},
		{at.Hostd, 0o700, 0, 0},
		{at.Apps, 0o700, 0, 0},
		{at.Updater, 0o700, 0, 0},
		{at.Config, 0o755, 0, 0},
	} {
		if err := release.MakeFolder(f.path, f.mode, f.uid, f.gid); err != nil {
			return err
		}
	}

	say("Copying acasa " + o.Version)
	target := at.Release(o.Version)
	if err := release.Stage(o.Release, target); err != nil {
		return err
	}
	// From here on, nobody can become the owner with the old setup code.
	if err := eachUnit(ctx, "stop"); err != nil {
		return err
	}
	// Until the end this isn't finished, so a newer version may continue it.
	if err := at.SaveState(release.State{Version: o.Version}); err != nil {
		return err
	}
	before, _, err := at.InstalledUnits()
	if err != nil {
		return err
	}
	if err := release.Place(target); err != nil {
		return err
	}
	units, err := release.UnitsOf(target)
	if err != nil {
		return err
	}
	// An installation that never finished can be from a version with other units.
	for _, unit := range before {
		if slices.Contains(units.All(), unit) || unit == release.UpdateUnit || unit == release.RecoverUnit {
			continue
		}
		if err := errors.Join(platform.Systemctl(ctx, "disable", unit), release.Remove(filepath.Join(at.Units, unit))); err != nil {
			return err
		}
	}
	if err := release.Link(o.Version, at.Current); err != nil {
		return err
	}
	if err := release.Link(at.Program(), at.Command); err != nil {
		return err
	}
	for _, unit := range units.All() {
		if err := at.PlaceUnit(target, unit); err != nil {
			return err
		}
	}
	if err := at.PlaceUpdater(target); err != nil {
		return err
	}
	if err := at.SavePort(o.Port); err != nil {
		return err
	}
	if err := teachSELinux(ctx, say); err != nil {
		say(fmt.Sprintf("SELinux didn't take the rule for acasa, and acasa goes on without it: %v\nIf acasa ever stops working after an upgrade of this system, install it again", err))
	}
	code, err := hostd.CreateSetupCode(at.Hostd)
	if err != nil && !errors.Is(err, hostd.ErrHasOwner) {
		return err
	}
	if err := release.Flush(at.Home, "/etc", "/usr/local/bin"); err != nil {
		return err
	}

	say("Starting acasa")
	if err := platform.Systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	if err := platform.Systemctl(ctx, "enable", release.RecoverUnit); err != nil {
		return err
	}
	if err := platform.Start(ctx, release.SocketUnit, append([]string{"enable", "--now"}, units.Starting()...)...); err != nil {
		return err
	}
	if err := waitForAnswer(ctx, o.Port); err != nil {
		return err
	}
	// "Finished" must not be there before the links that start acasa at boot.
	if err := release.Flush("/etc"); err != nil {
		return err
	}
	if err := at.SaveState(release.State{Version: o.Version, Finished: true}); err != nil {
		return err
	}

	say("\nacasa is running. Open this address on a device in your home:\n\n  " + address(ctx, o.Port))
	if code != "" {
		say("\nIt asks for this setup code, so that nobody else can take your server:\n\n  " + code)
	}
	if command := platform.FirewallAdvice(ctx, o.Port); command != "" {
		say("\nThe firewall of this server may keep other devices out. This lets them in:\n\n  " + command)
	}
	// sudo looks for commands only in its own list of folders.
	if folder := filepath.Dir(at.Command); !slices.Contains(filepath.SplitList(os.Getenv("PATH")), folder) {
		say("\nsudo doesn't look into " + folder + " on this system. So write the whole path, for example: sudo " + at.Command + " update")
	}
	return nil
}

// teachSELinux keeps the programs of acasa startable. They have the right label
// already. But a system that labels all files again, as Fedora does after some
// upgrades, would take it away.
func teachSELinux(ctx context.Context, say func(string)) error {
	if !release.HasSELinux() {
		return nil
	}
	folder := filepath.Join(at.Updater, "selinux")
	if err := release.RemoveAll(folder); err != nil { // from before a power cut
		return err
	}
	if known, err := platform.KnowsLabels(ctx); err != nil || known {
		return err
	}
	say("Telling SELinux about acasa. This takes some seconds")
	if err := os.Mkdir(folder, 0o700); err != nil {
		return err
	}
	var rule strings.Builder
	for _, programs := range []string{at.Releases + "/[^/]+/bin/[^/]+", at.Updater + "/acasa-updater"} {
		_, _ = fmt.Fprintf(&rule, "(filecon %q file (system_u object_r bin_t ((s0) (s0))))\n", programs)
	}
	file := filepath.Join(folder, "acasa.cil") // the rule gets the name of the file
	err := os.WriteFile(file, []byte(rule.String()), 0o600)
	if err == nil {
		err = platform.TeachLabels(ctx, file)
	}
	return errors.Join(err, release.RemoveAll(folder))
}

// look finds every reason not to install, so that nobody fixes them one by one.
func look(ctx context.Context, o *Options) error {
	var problems []error
	problem := func(format string, args ...any) { problems = append(problems, fmt.Errorf(format, args...)) }

	problems = append(problems, platform.Missing(ctx)...)
	for _, folder := range []string{at.Units, filepath.Dir(at.Command), filepath.Dir(at.Home)} {
		if err := unix.Access(folder, unix.W_OK); err != nil {
			problem("acasa can't write to %s: %w. Some systems, such as NixOS, are set up in another way, and acasa doesn't work there yet", folder, err)
		}
	}
	if version, err := release.Version(o.Release); err != nil {
		problem("this download isn't complete: %w", err)
	} else if version != o.Version {
		problem("this download is a mix of %s and %s", version, o.Version)
	}
	if err := checkVersion(o.Version); err != nil {
		problems = append(problems, err)
	}
	if err := noOpenUpdate(); err != nil {
		problems = append(problems, err)
	}
	u, err := user.Lookup(release.Account)
	if err == nil && u.HomeDir != at.Core {
		problem("somebody on this server is called %s, and acasa needs that name for itself", release.Account)
	}
	groups, groupErr := os.ReadFile("/etc/group")
	users, userErr := os.ReadFile("/etc/passwd")
	if readErr := errors.Join(groupErr, userErr); readErr != nil {
		problem("can't read the groups of this server: %w", readErr)
	} else if others, found := groupMembers(string(groups), string(users), release.Account); len(others) > 0 {
		// They could talk to acasa-hostd, which runs as root.
		problem("the group %s must be for acasa alone. Take these out of it: %s", release.Account, strings.Join(others, ", "))
	} else if found && err != nil && !halfUser() {
		problem("this server has a group %s already, and acasa needs that name for itself. If nobody needs the group, remove it with: groupdel %s", release.Account, release.Account)
	}
	if ours, err := at.CommandIsOurs(); err != nil {
		problem("can't read %s: %w", at.Command, err)
	} else if !ours {
		problem("%s belongs to another program. Move it away first", at.Command)
	}
	if ours, err := at.UsersFileIsOurs(); err != nil {
		problem("can't read %s: %w", at.UsersFile, err)
	} else if !ours {
		problem("%s belongs to somebody else. Move it away first", at.UsersFile)
	}
	if ours, err := release.IsOurs(at.PortFile); err != nil {
		problem("can't read %s: %w", at.PortFile, err)
	} else if !ours {
		problem("%s belongs to another service. Move it away first", at.PortFile)
	}
	if err := noForeignUnits(o.Release); err != nil {
		problems = append(problems, err)
	}
	for _, folder := range []string{at.Home, at.Releases, at.Core, at.Hostd, at.Apps, at.Updater, at.Config} {
		if info, err := os.Lstat(folder); err == nil && !info.IsDir() {
			problem("%s must be a folder, not a link or file", folder)
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			problem("can't read %s: %w", folder, err)
		}
	}
	space := filepath.Dir(at.Home)
	if info, err := os.Lstat(at.Home); err == nil && info.IsDir() {
		space = at.Home // it can be a disk of its own
	}
	var disk unix.Statfs_t
	if err := unix.Statfs(space, &disk); err != nil {
		problem("can't read how much space is free: %w", err)
	} else if free := disk.Bavail * uint64(disk.Bsize); free < needed { //nolint:gosec // a block size is never negative
		problem("%s has only %d MB of free space, and acasa needs 1 GB", space, free>>20)
	} else if disk.Flags&unix.ST_NOEXEC != 0 {
		problem("no program may run from %s, because it is mounted with noexec", space)
	}
	before, err := at.Port()
	if o.Port == 0 {
		o.Port = before
	}
	if o.Port == 0 && err != nil {
		problem("can't read the port of before. Choose one, for example: --port 80. %w", err)
	} else if o.Port < 1 || o.Port > 65535 {
		problem("%d is not a port", o.Port)
	} else if o.Port != before || platform.Systemctl(ctx, "is-active", "--quiet", release.SocketUnit) != nil {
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
	s, err := at.LoadState()
	if err != nil {
		return err
	}
	switch {
	case s.Finished && s.Version != version:
		return fmt.Errorf("acasa %s is installed already, and this is %s. Use: sudo acasa update <archive>", s.Version, version)
	case semver.Compare(version, s.Version) < 0:
		return fmt.Errorf("this server has data of acasa %s, which %s can't read. Install %s or newer", s.Version, version, s.Version)
	}
	return nil
}

// alone keeps two commands from changing the same files at once.
func alone() (unlock func(), err error) {
	unlock, free, err := release.Lock(at.Alone)
	if err == nil && !free {
		err = errors.New("another command is installing, updating or removing acasa right now")
	}
	return unlock, err
}

// noForeignUnits refuses to replace or hide what somebody else has made.
func noForeignUnits(releases ...string) error {
	foreign, err := at.ForeignUnits(releases...)
	if err != nil {
		return fmt.Errorf("can't read the units of this server: %w", err)
	}
	var problems []error
	for _, path := range foreign {
		problems = append(problems, fmt.Errorf("%s belongs to another service. Move it away first", path))
	}
	return errors.Join(problems...)
}

// halfUser says whether an earlier run was interrupted while the system created
// the group and the user. Then the group is acasa's own.
func halfUser() bool {
	_, err := os.Lstat(at.UsersFile)
	ours, readErr := at.UsersFileIsOurs()
	return err == nil && readErr == nil && ours
}

func removeNewFiles() error {
	return release.RemoveNewFiles(at.Home, at.Releases, at.Updater, at.Units, filepath.Dir(at.PortFile), filepath.Dir(at.UsersFile), filepath.Dir(at.Command))
}

func noOpenUpdate() error {
	if j, err := release.OpenUpdate(at.Updater); err != nil || j != nil {
		return errors.Join(errors.New("an update is running or was interrupted. Restart the server, and it finishes or goes back"), err)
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
	if err := at.SaveUsersFile(); err != nil {
		return 0, 0, err
	}
	if err := platform.AddUsers(ctx, at.UsersFile); err != nil {
		return 0, 0, err
	}
	u, err := user.Lookup(release.Account)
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
	if port == release.DefaultPort {
		return "http://" + host
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(port))
}

// eachUnit asks systemd to do something with every unit of acasa. The port goes
// first, or the next visitor would start acasad again.
func eachUnit(ctx context.Context, action ...string) error {
	units, _, err := at.InstalledUnits()
	if err != nil {
		return err
	}
	if action[0] == "stop" {
		slices.Reverse(units) // ToStop turns them around again
		units = release.ToStop(units)
	}
	for _, unit := range units {
		if err := platform.Systemctl(ctx, append(action, unit)...); err != nil {
			return err
		}
	}
	return nil
}

// Uninstall removes the programs and keeps every piece of data. The command
// itself goes last, so after a power cut it can run again.
func Uninstall(ctx context.Context, out io.Writer) error {
	if os.Geteuid() != 0 {
		return errors.New("this needs root. Use: sudo acasa uninstall")
	}
	unlock, err := alone()
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := os.Lstat(at.Home); errors.Is(err, fs.ErrNotExist) {
		return errors.New("acasa isn't installed on this server")
	}
	if err := noOpenUpdate(); err != nil {
		return err
	}
	if err := errors.Join(eachUnit(ctx, "stop"), eachUnit(ctx, "disable")); err != nil {
		return err
	}
	units, others, err := at.InstalledUnits()
	if err != nil {
		return err
	}
	for _, unit := range units {
		if err := release.Remove(filepath.Join(at.Units, unit)); err != nil {
			return err
		}
	}
	stays := func(path string) { _, _ = fmt.Fprintf(out, "This stays, because it isn't acasa's: %s\n", path) }
	for _, unit := range others {
		stays(filepath.Join(at.Units, unit))
	}
	if ours, err := release.IsOurs(at.PortFile); err != nil {
		return err
	} else if ours {
		if err := release.Remove(at.PortFile); err != nil {
			return err
		}
	} else {
		stays(at.PortFile)
	}
	if err := release.RemoveEmpty(filepath.Dir(at.PortFile)); err != nil {
		return err
	}
	if _, err := os.Lstat(filepath.Dir(at.PortFile)); err == nil { // for example from "systemctl edit"
		stays(filepath.Dir(at.PortFile))
	}
	if err := platform.Systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	// The programs can be on another disk. If they were gone first, a power cut
	// could leave units that start nothing, for ever.
	if err := release.Flush("/etc"); err != nil {
		return err
	}
	if release.HasSELinux() {
		known, err := platform.KnowsLabels(ctx)
		if known {
			err = platform.ForgetLabels(ctx)
		}
		if err != nil { // the rule does no harm, so the rest goes on
			_, _ = fmt.Fprintf(out, "SELinux may keep the rule for acasa: %v\nThis removes it: sudo semodule --remove acasa\n", err)
		}
	}
	s, err := at.LoadState()
	if err != nil {
		return err
	}
	if s.Version != "" {
		if err := at.SaveState(release.State{Version: s.Version}); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(at.Updater); err != nil {
		return err
	}
	if err := release.RemoveAll(release.Downloads(at.Hostd)); err != nil {
		return err
	}
	if err := at.RemoveReleases(); err != nil {
		return err
	}
	if ours, err := at.CommandIsOurs(); err != nil {
		return err
	} else if ours {
		if err := release.Remove(at.Command); err != nil {
			return err
		}
	} else {
		stays(at.Command)
	}
	if err := removeNewFiles(); err != nil {
		return err
	}
	if err := release.Flush(at.Home, "/etc", filepath.Dir(at.Command)); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, `acasa is removed. These are still here, and installing acasa again continues with them:

  %s    accounts and settings
  %s   admin passwords and the audit log
  %s    installed app data
  %s          configuration

Delete them only if you never want them back.
`, at.Core, at.Hostd, at.Apps, at.Config)
	return nil
}
