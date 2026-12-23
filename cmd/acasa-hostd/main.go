// Command acasa-hostd is the root helper. It listens only on a Unix socket and
// accepts a fixed list of typed requests. It has no "run this command" request.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"

	"github.com/acasaorg/acasa/internal/service"
)

func main() {
	socket := flag.String("socket", "", "Unix socket to listen on")
	fake := flag.Bool("fake", false, "development mode: needs no root and never touches this computer")
	flag.Parse()

	ctx, stop := service.Context()
	defer stop()
	if err := run(ctx, *socket, *fake, os.Geteuid()); err != nil {
		slog.Error("acasa-hostd stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, socket string, fake bool, uid int) error {
	if socket == "" {
		return errors.New("--socket is required")
	}
	if !fake && uid != 0 {
		return errors.New("acasa-hostd needs root. For development, use --fake")
	}
	ln, err := service.ListenUnix(ctx, socket)
	if err != nil {
		return err
	}

	srv := grpc.NewServer()
	checks := health.NewServer()
	grpc_health_v1.RegisterHealthServer(srv, checks)

	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()
	slog.Info("acasa-hostd is ready", "socket", socket, "fake", fake)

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
