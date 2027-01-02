// Command acasa is the command line for the person who runs the server.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/doctor"
	"github.com/acasaorg/acasa/internal/installer"
	"github.com/acasaorg/acasa/internal/service"
)

const usage = `usage:
  sudo acasa install [--port 8080]   put acasa on this server
  sudo acasa update                  find the newest version, and replace acasa with it
  sudo acasa update <archive>        the same with a version that you have downloaded
  sudo acasa uninstall               remove acasa and keep all data
  sudo acasa admin reset             reset all admin credentials and print a setup code
  sudo acasa plan show <plan-id>     show the real details of an open hostd plan
  sudo acasa backup setup --folder <folder>   make a backup there every night
  sudo acasa backup run|status|key   make one now, see how they go, show the recovery key
  sudo acasa restore [--folder <folder>]      go back to a backup, also of another server
  sudo acasa restore --undo                   bring back the data from before that
  acasa doctor [--json]              check server health
  acasa diag [--output path|-]       write a redacted diagnostic bundle
  acasa version
`

func main() {
	ctx, stop := service.Context()
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

var errUsage = errors.New("wrong command")

// run returns 0 when it worked, 1 when it didn't, and 2 for a wrong command.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}
	var err error
	switch args[0] {
	case "version":
		if len(args) != 1 {
			err = errUsage
			break
		}
		_, _ = fmt.Fprintln(stdout, "acasa", brand.Version())
	case "install":
		err = install(ctx, args[1:], stdout, stderr)
	case "restore":
		err = runRestore(ctx, args[1:], stdout, stderr)
	case "update":
		switch {
		case len(args) == 1:
			err = installer.UpdateNewest(ctx, stdout)
		case len(args) == 2 && args[1] == "--downloaded": // for acasa-get-update.service
			err = installer.UpdateDownloaded(ctx, stdout)
		case len(args) == 2 && !strings.HasPrefix(args[1], "-"):
			err = installer.Update(ctx, args[1], stdout)
		default:
			err = errUsage
		}
	case "fetch-lists": // for acasa-lists.service
		if len(args) != 1 {
			err = errUsage
			break
		}
		err = fetchLists(ctx)
	case "uninstall":
		if len(args) != 1 {
			err = errUsage
			break
		}
		err = installer.Uninstall(ctx, stdout)
	case "admin":
		return runAdmin(ctx, args[1:], stdout, stderr)
	case "backup":
		err = runBackup(ctx, args[1:], stdout, stderr)
	case "plan":
		return runPlan(ctx, args[1:], stdout, stderr)
	case "doctor":
		return runDoctor(ctx, args[1:], stdout, stderr)
	case "diag":
		return runDiag(ctx, args[1:], stdout, stderr)
	default:
		err = errUsage
	}
	switch {
	case errors.Is(err, errUsage):
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	case err != nil:
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func runDoctor(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var cfg doctor.Config
	var asJSON bool
	addCommonFlags(fs, &cfg)
	fs.BoolVar(&asJSON, "json", false, "write the report as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, "acasa doctor takes no positional arguments")
		return 2
	}

	report := doctor.Run(ctx, cfg)
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
	} else {
		needSudo := false
		for _, c := range report.Checks {
			_, _ = fmt.Fprintf(stdout, "[%-7s] %-14s %s\n", c.Status, c.Name, c.Summary)
			if c.Code == "permission_denied" {
				needSudo = true
			}
		}
		_, _ = fmt.Fprintf(stdout, "overall: %s\n", report.Status)
		if needSudo && os.Geteuid() != 0 {
			_, _ = fmt.Fprintln(stdout, "run with sudo to inspect root-only paths and acasa-hostd")
		}
	}

	if report.Status == doctor.StatusFail || report.Status == doctor.StatusUnknown {
		return 1
	}
	return 0
}

func install(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("install", flag.ContinueOnError)
	flags.SetOutput(stderr)
	port := flags.Int("port", 0, "port of the web interface. Without it, 80, or the one from before")
	if err := flags.Parse(args); err != nil || flags.NArg() > 0 {
		return errUsage
	}
	// The release is the folder around this program.
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return err
	}
	return installer.Install(ctx, installer.Options{
		Release: filepath.Dir(filepath.Dir(self)), Version: brand.Version(), Port: *port, Out: stdout,
	})
}

func runDiag(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("diag", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var cfg doctor.Config
	var output string
	addCommonFlags(fs, &cfg)
	fs.StringVar(&output, "output", "", "file to write the redacted .tar.gz bundle to, or - for stdout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, "acasa diag takes no positional arguments")
		return 2
	}

	if output == "-" {
		files, err := doctor.WriteBundle(ctx, cfg, stdout)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		printBundleNotice(stderr, "-", files)
		return 0
	}
	if output == "" {
		output = fmt.Sprintf("acasa-diag-%s.tar.gz", time.Now().UTC().Format("20060102-150405"))
	}
	files, err := writeBundleFile(ctx, cfg, output)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	printBundleNotice(stdout, output, files)
	return 0
}

func printBundleNotice(w io.Writer, target string, files []string) {
	if target == "-" {
		_, _ = fmt.Fprintln(w, "wrote diagnostic bundle to stdout")
	} else {
		_, _ = fmt.Fprintf(w, "wrote diagnostic bundle: %s\n", target)
	}
	for _, f := range files {
		_, _ = fmt.Fprintf(w, "  %s\n", f)
	}
	_, _ = fmt.Fprintln(w, "look at the files in the bundle before you publish it")
}

func writeBundleFile(ctx context.Context, cfg doctor.Config, path string) (files []string, err error) {
	// O_CREATE|O_EXCL refuses to overwrite an existing file silently.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // user-selected output path
	if err != nil {
		return nil, err
	}
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
			if err != nil {
				_ = os.Remove(path)
			}
		}
	}()
	files, err = doctor.WriteBundle(ctx, cfg, f)
	if err != nil {
		return nil, err
	}
	chownToSudoUser(f)
	if err = f.Sync(); err != nil {
		return nil, err
	}
	closed = true
	if err = f.Close(); err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	return files, syncDir(filepath.Dir(path))
}

// chownToSudoUser hands ownership of a root-written bundle back to the user who
// ran sudo so they can inspect and attach it without root rights.
func chownToSudoUser(f *os.File) {
	if os.Geteuid() != 0 {
		return
	}
	uid, err1 := strconv.Atoi(os.Getenv("SUDO_UID"))
	gid, err2 := strconv.Atoi(os.Getenv("SUDO_GID"))
	if err1 != nil || err2 != nil || uid <= 0 || gid < 0 {
		return
	}
	_ = f.Chown(uid, gid)
}

func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // parent of user-selected output path
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

func addCommonFlags(fs *flag.FlagSet, cfg *doctor.Config) {
	fs.StringVar(&cfg.DataDir, "data-dir", "", "acasa data folder (default /var/lib/acasa)")
	fs.StringVar(&cfg.ConfigDir, "config-dir", "", "acasa config folder (default /etc/acasa)")
	fs.StringVar(&cfg.HostSocket, "host-socket", "", "acasa-hostd Unix socket (default /run/acasa/hostd.sock)")
	fs.StringVar(&cfg.APIURL, "api", "", "acasad base URL (default from systemd socket or http://127.0.0.1:80)")
}
