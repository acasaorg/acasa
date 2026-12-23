// Command acasad faces the network: API and web interface. It has no root
// rights and no access to the Docker socket.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"

	"github.com/acasaorg/acasa/internal/api"
	"github.com/acasaorg/acasa/internal/service"
	"github.com/acasaorg/acasa/web"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8080", "address to listen on")
	flag.Parse()

	ctx, stop := service.Context()
	defer stop()
	if err := run(ctx, *listen); err != nil {
		slog.Error("acasad stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, listen string) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", listen)
	if err != nil {
		return err
	}
	slog.Info("acasad is ready", "address", "http://"+ln.Addr().String())
	return service.ServeHTTP(ctx, ln, routes())
}

func routes() http.Handler {
	mux := http.NewServeMux()
	api.Register(mux)
	mux.Handle("/api/", http.NotFoundHandler()) // never answer an API call with the web page
	mux.Handle("/", web.Handler())
	return mux
}
