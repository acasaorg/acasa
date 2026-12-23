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
	"github.com/acasaorg/acasa/internal/hostd"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/service"
)

func main() {
	socket := flag.String("socket", "", "Unix socket to listen on")
	fake := flag.Bool("fake", false, "development mode: needs no root and never touches this computer")
	state := flag.String("state", "", "folder for the credentials")
	audit := flag.String("audit", "", "folder for the audit log, which must not be inside --state")
	newCode := flag.Bool("new-setup-code", false, "print the code that claims a fresh server, and stop")
	flag.Parse()

	ctx, stop := service.Context()
	defer stop()
	var err error
	if *newCode {
		err = printSetupCode(os.Stdout, *state, *audit)
	} else {
		err = run(ctx, options{socket: *socket, state: *state, audit: *audit, fake: *fake, uid: os.Geteuid()})
	}
	if err != nil {
		slog.Error("acasa-hostd stopped", "error", err)
		os.Exit(1)
	}
}

type options struct {
	socket, state, audit string
	fake                 bool
	uid                  int
}

func run(ctx context.Context, o options) error {
	if o.socket == "" || o.state == "" || o.audit == "" {
		return errors.New("--socket, --state and --audit are required")
	}
	if !o.fake && o.uid != 0 {
		return errors.New("acasa-hostd needs root. For development, use --fake")
	}
	if o.fake {
		if err := prepareFake(o.state, o.audit); err != nil {
			return err
		}
	}
	host, err := hostd.New(o.state, o.audit, brand.Version())
	if err != nil {
		return err
	}
	ln, err := service.ListenUnix(ctx, o.socket)
	if err != nil {
		return err
	}

	srv := grpc.NewServer(grpc.Creds(hostd.SocketCredentials()))
	hostdv1.RegisterHostServiceServer(srv, host)
	checks := health.NewServer()
	grpc_health_v1.RegisterHealthServer(srv, checks)

	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()
	slog.Info("acasa-hostd is ready", "socket", o.socket, "fake", o.fake)

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	checks.Shutdown()
	force := time.AfterFunc(service.StopTimeout, srv.Stop)
	defer force.Stop()
	srv.GracefulStop()
	return nil
}

// printSetupCode is for the installer, which has made the folders.
func printSetupCode(w io.Writer, state, audit string) error {
	if state == "" || audit == "" {
		return errors.New("--state and --audit are required")
	}
	code, err := hostd.CreateSetupCode(state, audit)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, code)
	return err
}

// prepareFake does what the installer does on a real server.
func prepareFake(state, audit string) error {
	if _, err := os.Stat(state); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, dir := range []string{state, audit} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	return printSetupCode(os.Stderr, state, audit)
}
