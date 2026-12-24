// Command acasa is the command line for the person who runs the server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/installer"
	"github.com/acasaorg/acasa/internal/service"
)

const usage = `usage:
  sudo acasa install [--port 8080]   put acasa on this server
  sudo acasa update                  find the newest version, and replace acasa with it
  sudo acasa update <archive>        the same with a version that you have downloaded
  sudo acasa uninstall               remove acasa and keep all data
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
	var err error
	switch {
	case len(args) == 1 && args[0] == "version":
		_, _ = fmt.Fprintln(stdout, "acasa", brand.Version())
	case len(args) > 0 && args[0] == "install":
		err = install(ctx, args[1:], stdout, stderr)
	case len(args) == 1 && args[0] == "update":
		err = installer.UpdateNewest(ctx, stdout)
	case len(args) == 2 && args[0] == "update" && args[1] == "--downloaded": // for acasa-get-update.service
		err = installer.UpdateDownloaded(ctx, stdout)
	case len(args) == 2 && args[0] == "update" && !strings.HasPrefix(args[1], "-"):
		err = installer.Update(ctx, args[1], stdout)
	case len(args) == 1 && args[0] == "uninstall":
		err = installer.Uninstall(ctx, stdout)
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
