// Command acasa-provider-wireguard runs the rootless WireGuard remote access
// provider plugin over a Unix socket using remote_access.v1alpha1.
package main

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/acasaorg/acasa/sdk/remoteaccess"

	"github.com/acasaorg/acasa/providers/wireguard/provider"
)

func main() {
	socket := flag.String("socket", "/run/acasa/provider-wireguard.sock", "Unix socket path to serve remote_access.v1alpha1")
	stateDir := flag.String("state-dir", "/var/lib/acasa/providers/wireguard", "directory storing server.key")
	modeStr := flag.String("socket-mode", "0600", "socket permission mode (0600 or 0660)")
	flag.Parse()

	modeVal, err := strconv.ParseUint(*modeStr, 8, 32)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "invalid --socket-mode %q: %v\n", *modeStr, err)
		os.Exit(2)
	}
	mode := fs.FileMode(modeVal)
	if mode != 0o600 && mode != 0o660 {
		_, _ = fmt.Fprintln(os.Stderr, "--socket-mode must be 0600 or 0660")
		os.Exit(2)
	}

	p, err := provider.New(provider.Config{StateDir: *stateDir})
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "start wireguard provider: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = p.Close() }()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := remoteaccess.ServeWithOptions(ctx, *socket, p, remoteaccess.ServeConfig{SocketMode: mode}); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "serve wireguard provider: %v\n", err)
		os.Exit(1)
	}
}
