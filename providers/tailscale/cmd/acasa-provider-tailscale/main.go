// Command acasa-provider-tailscale serves the remote_access.v1alpha1 plugin
// contract for either Tailscale (--mode=tailscale) or Headscale (--mode=headscale).
package main

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"syscall"

	"github.com/acasaorg/acasa/providers/tailscale/provider"
	"github.com/acasaorg/acasa/sdk/remoteaccess"
)

func main() {
	socket := flag.String("socket", "", "Unix socket path to serve remote_access.v1alpha1 on")
	socketMode := flag.Uint("socket-mode", 0o600, "Unix socket permission mode (0600 or 0660)")
	mode := flag.String("mode", string(provider.ModeTailscale), "provider mode: tailscale or headscale")
	fake := flag.Bool("fake", false, "run with in-memory fake backend for local testing")
	flag.Parse()

	if *socket == "" {
		fmt.Fprintln(os.Stderr, "acasa-provider-tailscale: --socket is required")
		os.Exit(2)
	}
	if !*fake {
		fmt.Fprintln(os.Stderr, "acasa-provider-tailscale: live tsnet backend is not wired yet; pass --fake for local testing")
		os.Exit(2)
	}

	m := provider.Mode(*mode)
	p, err := provider.New(provider.Config{
		Mode:    m,
		Backend: provider.NewFakeBackend(m),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "acasa-provider-tailscale: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = p.Close() }()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var modeBits fs.FileMode
	switch *socketMode {
	case 0o600:
		modeBits = 0o600
	case 0o660:
		modeBits = 0o660
	default:
		fmt.Fprintf(os.Stderr, "acasa-provider-tailscale: --socket-mode must be 0600 or 0660\n")
		os.Exit(2)
	}

	if err := remoteaccess.ServeWithOptions(ctx, *socket, p, remoteaccess.ServeConfig{
		SocketMode: modeBits,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "acasa-provider-tailscale: %v\n", err)
		os.Exit(1)
	}
}
