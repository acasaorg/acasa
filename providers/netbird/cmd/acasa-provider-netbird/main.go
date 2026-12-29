// Command acasa-provider-netbird serves the remote_access.v1alpha1 plugin
// contract for NetBird using embedded userspace peers (no root required).
package main

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"syscall"

	"github.com/acasaorg/acasa/providers/netbird/provider"
	"github.com/acasaorg/acasa/sdk/remoteaccess"
)

func main() {
	socket := flag.String("socket", "/run/acasa/provider-netbird.sock", "Unix socket path to serve remote_access.v1alpha1 on")
	socketMode := flag.String("socket-mode", "0600", "socket permission mode (0600 or 0660)")
	stateDir := flag.String("state-dir", "/var/lib/acasa/providers/netbird", "directory for NetBird peer config and state (0700)")
	flag.Parse()

	if *socket == "" {
		_, _ = fmt.Fprintln(os.Stderr, "acasa-provider-netbird: --socket is required")
		os.Exit(2)
	}
	var mode fs.FileMode
	switch *socketMode {
	case "0600", "600":
		mode = 0o600
	case "0660", "660":
		mode = 0o660
	default:
		_, _ = fmt.Fprintln(os.Stderr, "acasa-provider-netbird: --socket-mode must be 0600 or 0660")
		os.Exit(2)
	}

	backend, err := provider.NewEmbedBackend(*stateDir)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "acasa-provider-netbird: %v\n", err)
		os.Exit(1)
	}
	p, err := provider.New(provider.Config{
		Backend: backend,
	})
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "acasa-provider-netbird: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = p.Close() }()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := remoteaccess.ServeWithOptions(ctx, *socket, p, remoteaccess.ServeConfig{SocketMode: mode}); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "acasa-provider-netbird: %v\n", err)
		os.Exit(1)
	}
}
