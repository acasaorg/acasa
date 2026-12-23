// Command acasa-filed does file work for one person, as that person's own
// Linux user. It listens only on a Unix socket.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"

	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/service"
)

func main() {
	socket := flag.String("socket", "", "Unix socket to listen on")
	flag.Parse()

	ctx, stop := service.Context()
	defer stop()
	if err := run(ctx, *socket, os.Geteuid()); err != nil {
		slog.Error("acasa-filed stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, socket string, uid int) error {
	if socket == "" {
		return errors.New("--socket is required")
	}
	if uid == 0 {
		return errors.New("acasa-filed must run as the person it works for, never as root")
	}
	ln, err := service.ListenUnix(ctx, socket)
	if err != nil {
		return err
	}
	slog.Info("acasa-filed is ready", "socket", socket)
	return service.ServeHTTP(ctx, ln, routes())
}

func routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "version": brand.Version()})
	})
	return mux
}
