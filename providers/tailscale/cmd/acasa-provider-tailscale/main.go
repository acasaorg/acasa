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

	"tailscale.com/feature/buildfeatures"

	"github.com/acasaorg/acasa/providers/tailscale/provider"
	"github.com/acasaorg/acasa/sdk/remoteaccess"
)

func main() {
	// Defense in depth: acasa never uploads telemetry or debug logs to Tailscale.
	_ = os.Setenv("TS_NO_LOGS_NO_SUPPORT", "true")

	socket := flag.String("socket", "", "Unix socket path to serve remote_access.v1alpha1 on, or \"systemd\" for the one that systemd has opened")
	socketMode := flag.Uint("socket-mode", 0o600, "Unix socket permission mode (0600 or 0660)")
	mode := flag.String("mode", string(provider.ModeTailscale), "provider mode: tailscale or headscale")
	stateDir := flag.String("state-dir", os.Getenv("STATE_DIRECTORY"), "directory for tsnet state (0700 dirs, 0600 files)")
	approvalFile := flag.String("approval", "", "file from acasa-hostd with the network that an admin has approved; needed with --socket systemd")
	fake := flag.Bool("fake", false, "run with in-memory fake backend for local testing")
	flag.Parse()

	if *socket == "" {
		fmt.Fprintln(os.Stderr, "acasa-provider-tailscale: --socket is required")
		os.Exit(2)
	}

	var approval *provider.Approval
	if *approvalFile != "" || *socket == "systemd" {
		var err error
		if approval, err = provider.ReadApproval(*approvalFile); err != nil {
			fmt.Fprintf(os.Stderr, "acasa-provider-tailscale: %v\n", err)
			os.Exit(1)
		}
	}
	approvalID := ""
	if approval != nil {
		approvalID = approval.ID
	}

	m := provider.Mode(*mode)
	var backend provider.Backend
	if *fake {
		backend = provider.NewFakeBackend(m)
	} else {
		if buildfeatures.HasLogTail {
			fmt.Fprintln(os.Stderr, "acasa-provider-tailscale: build with -tags ts_omit_logtail to disable log uploads")
			os.Exit(1)
		}
		if *stateDir == "" {
			fmt.Fprintln(os.Stderr, "acasa-provider-tailscale: --state-dir (or STATE_DIRECTORY) is required")
			os.Exit(2)
		}
		var err error
		backend, err = provider.NewTSNetBackend(provider.TSNetConfig{
			Mode:     m,
			StateDir: *stateDir,
			Approval: approvalID,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "acasa-provider-tailscale: %v\n", err)
			os.Exit(1)
		}
	}

	p, err := provider.New(provider.Config{
		Approval: approval,
		Mode:     m,
		Backend:  backend,
		StateDir: *stateDir,
		Out:      os.Stderr,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "acasa-provider-tailscale: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = p.Close() }()

	if p.ExistingTailscaledDetected() {
		fmt.Fprintln(os.Stderr, "acasa-provider-tailscale: detected an existing host tailscaled; running an isolated acasa node beside it")
	}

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

	if *socket == "systemd" {
		ln, err := remoteaccess.ListenSystemd()
		if err == nil {
			err = remoteaccess.ServeListener(ctx, ln, p, remoteaccess.ServeConfig{})
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "acasa-provider-tailscale: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if err := remoteaccess.ServeWithOptions(ctx, *socket, p, remoteaccess.ServeConfig{
		SocketMode: modeBits,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "acasa-provider-tailscale: %v\n", err)
		os.Exit(1)
	}
}
