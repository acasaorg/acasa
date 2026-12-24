// Command acasa-hostd is the root helper. It listens only on a Unix socket and
// accepts a fixed list of typed requests. It has no "run this command" request.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"

	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/hostd"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/platform"
	"github.com/acasaorg/acasa/internal/release"
	"github.com/acasaorg/acasa/internal/service"
)

func main() {
	socket := flag.String("socket", "", "Unix socket to listen on")
	fake := flag.Bool("fake", false, "development mode: needs no root and never touches this computer")
	dir := flag.String("dir", "", "folder for credentials and the audit log")
	newCode := flag.Bool("new-setup-code", false, "print the code that claims a fresh server, and stop")
	flag.Parse()

	ctx, stop := service.Context()
	defer stop()
	var err error
	if *newCode {
		err = printSetupCode(os.Stdout, *dir)
	} else {
		err = run(ctx, options{socket: *socket, dir: *dir, fake: *fake, uid: os.Geteuid()})
	}
	if err != nil {
		slog.Error("acasa-hostd stopped", "error", err)
		os.Exit(1)
	}
}

type options struct {
	socket, dir string
	fake        bool
	uid         int
}

func run(ctx context.Context, o options) error {
	if o.socket == "" || o.dir == "" {
		return errors.New("--socket and --dir are required")
	}
	if !o.fake && o.uid != 0 {
		return errors.New("acasa-hostd needs root. For development, use --fake")
	}
	if o.fake {
		if err := prepareFake(o.dir); err != nil {
			return err
		}
	}
	startUpdate := func(ctx context.Context) error {
		return platform.Systemctl(ctx, "start", "--no-block", release.DownloadUnit)
	}
	if o.fake {
		startUpdate = func(context.Context) error {
			slog.Info("a real server would now replace acasa")
			return nil
		}
	}
	host := hostd.New(o.dir, brand.Version(), channel.OfflineKey(), startUpdate)
	ln, err := service.ListenUnix(ctx, o.socket, 0o660) // the group is how acasad reaches it
	if err != nil {
		return err
	}

	srv := grpc.NewServer(hostd.ServerOptions()...)
	hostdv1.RegisterHostServiceServer(srv, host)
	checks := health.NewServer()
	grpc_health_v1.RegisterHealthServer(srv, checks)

	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()
	service.Ready()
	slog.Info("acasa-hostd is ready", "socket", o.socket, "fake", o.fake)

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	checks.Shutdown()
	host.Close()
	force := time.AfterFunc(service.StopTimeout, srv.Stop)
	defer force.Stop()
	srv.GracefulStop()
	return nil
}

// printSetupCode is for the installer, which has made the folder.
func printSetupCode(w io.Writer, dir string) error {
	if dir == "" {
		return errors.New("--dir is required")
	}
	code, err := hostd.CreateSetupCode(dir)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, code)
	return err
}

// prepareFake does what the installer does on a real server.
func prepareFake(dir string) error {
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return printSetupCode(os.Stderr, dir)
}
