// Command acasad faces the network: API and web interface. It has no root
// rights and no access to the Docker socket.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/api"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/service"
	"github.com/acasaorg/acasa/web"
)

func main() {
	var o options
	flag.StringVar(&o.listen, "listen", "127.0.0.1:8080", "address to listen on")
	flag.StringVar(&o.database, "database", "", "file with accounts and settings, created when missing")
	flag.StringVar(&o.hostSocket, "host-socket", "", "Unix socket of acasa-hostd")
	flag.Parse()

	ctx, stop := service.Context()
	defer stop()
	if err := run(ctx, o); err != nil {
		slog.Error("acasad stopped", "error", err)
		os.Exit(1)
	}
}

type options struct{ listen, database, hostSocket string }

func run(ctx context.Context, o options) (err error) {
	if o.database == "" || o.hostSocket == "" {
		return errors.New("--database and --host-socket are required")
	}
	store, err := database.Open(ctx, o.database, db.Migrations())
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, store.Close()) }()

	socket, err := filepath.Abs(o.hostSocket)
	if err != nil {
		return err
	}
	// This doesn't connect yet, so acasad also starts without acasa-hostd. The
	// socket's folder and group protect it, not a certificate.
	host, err := grpc.NewClient("unix:"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer func() { _ = host.Close() }()
	people := accounts.New(store, hostdv1.NewHostServiceClient(host))

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", o.listen)
	if err != nil {
		return err
	}

	ctx, stop := context.WithCancel(ctx)
	var background sync.WaitGroup
	defer background.Wait() // before the database closes
	defer stop()
	background.Go(func() { people.FollowAdmins(ctx) })

	slog.Info("acasad is ready", "address", "http://"+ln.Addr().String())
	return service.ServeHTTP(ctx, ln, routes(people))
}

func routes(people *accounts.Service) http.Handler {
	mux := http.NewServeMux()
	api.Register(mux, people)
	mux.Handle("/", web.Handler())
	return api.Protect(mux)
}
