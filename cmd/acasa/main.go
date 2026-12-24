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
	"time"

	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/doctor"
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}
	switch args[0] {
	case "version":
		if len(args) != 1 {
			printUsage(stderr)
			return 2
		}
		_, _ = fmt.Fprintln(stdout, "acasa", brand.Version())
		return 0
	case "doctor":
		return runDoctor(ctx, args[1:], stdout, stderr)
	case "diag":
		return runDiag(ctx, args[1:], stdout, stderr)
	default:
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "usage: acasa <version|doctor|diag> [flags]")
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
		for _, c := range report.Checks {
			_, _ = fmt.Fprintf(stdout, "[%-7s] %-14s %s\n", c.Status, c.Name, c.Summary)
		}
		_, _ = fmt.Fprintf(stdout, "overall: %s\n", report.Status)
	}

	if report.Status == doctor.StatusFail || report.Status == doctor.StatusUnknown {
		return 1
	}
	return 0
}

func runDiag(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("diag", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var cfg doctor.Config
	var output string
	var logs multiFlag
	addCommonFlags(fs, &cfg)
	fs.StringVar(&output, "output", "", "file to write the redacted .tar.gz bundle to, or - for stdout")
	fs.Var(&logs, "log", "extra log file to include (redacted); may be repeated")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, "acasa diag takes no positional arguments")
		return 2
	}
	cfg.LogFiles = logs

	if output == "-" {
		if err := doctor.WriteBundle(ctx, cfg, stdout); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	if output == "" {
		output = fmt.Sprintf("acasa-diag-%s.tar.gz", time.Now().UTC().Format("20060102-150405"))
	}
	if err := writeBundleFile(ctx, cfg, output); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "wrote redacted diagnostic bundle: %s\n", output)
	return 0
}

func writeBundleFile(ctx context.Context, cfg doctor.Config, path string) (err error) {
	// O_CREATE|O_EXCL refuses to overwrite an existing file silently.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // user-selected output path
	if err != nil {
		return err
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
	if err = doctor.WriteBundle(ctx, cfg, f); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	closed = true
	if err = f.Close(); err != nil {
		_ = os.Remove(path)
		return err
	}
	return syncDir(filepath.Dir(path))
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
	fs.StringVar(&cfg.APIURL, "api", "", "acasad base URL (default http://127.0.0.1:8080)")
}

type multiFlag []string

func (m *multiFlag) String() string { return fmt.Sprint([]string(*m)) }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}
