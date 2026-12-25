// Command acasa-provider-pangolin serves the remote_access.v1alpha1 plugin
// contract for Pangolin + Newt.
package main

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"syscall"

	"github.com/acasaorg/acasa/providers/pangolin/provider"
	"github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

func main() {
	socket := flag.String("socket", "/run/acasa/provider-pangolin.sock", "Unix socket path to serve remote_access.v1alpha1 on")
	socketMode := flag.String("socket-mode", "0600", "socket permission mode (0600 or 0660)")
	fake := flag.Bool("fake", false, "run with the offline in-memory fake Pangolin API (for development/tests only)")
	flag.Parse()

	if *socket == "" {
		_, _ = fmt.Fprintln(os.Stderr, "acasa-provider-pangolin: --socket is required")
		os.Exit(2)
	}
	var mode fs.FileMode
	switch *socketMode {
	case "0600", "600":
		mode = 0o600
	case "0660", "660":
		mode = 0o660
	default:
		_, _ = fmt.Fprintln(os.Stderr, "acasa-provider-pangolin: --socket-mode must be 0600 or 0660")
		os.Exit(2)
	}
	if !*fake {
		_, _ = fmt.Fprintln(os.Stderr, "acasa-provider-pangolin: live Newt/Pangolin API client is not implemented yet; pass --fake for offline testing")
		os.Exit(2)
	}

	p, err := provider.New(provider.Config{
		Fake:                   true,
		AllowInsecureServerURL: true,
	})
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "acasa-provider-pangolin: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		_, _ = p.Disconnect(context.Background(), &v1alpha1.DisconnectRequest{})
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := remoteaccess.ServeWithOptions(ctx, *socket, p, remoteaccess.ServeConfig{SocketMode: mode}); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "acasa-provider-pangolin: %v\n", err)
		os.Exit(1)
	}
}
