// SPDX-License-Identifier: AGPL-3.0-or-later

package remoteaccess

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"strconv"
	"syscall"
	"time"

	"google.golang.org/grpc"

	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

const (
	defaultSocketMode  fs.FileMode = 0o600
	defaultStopTimeout             = 10 * time.Second
)

// ServeConfig changes how Serve listens and stops.
type ServeConfig struct {
	// SocketMode is 0600 by default. 0660 lets acasad's group connect.
	SocketMode fs.FileMode
	// StopTimeout is how long open calls may finish after ctx ends.
	StopTimeout time.Duration
	// ServerOptions are passed to grpc.NewServer.
	ServerOptions []grpc.ServerOption
}

// Serve listens on socketPath and serves the provider until ctx ends.
func Serve(ctx context.Context, socketPath string, provider Provider) error {
	return ServeWithOptions(ctx, socketPath, provider, ServeConfig{})
}

// ServeWithOptions is Serve with explicit socket and stop settings.
func ServeWithOptions(ctx context.Context, socketPath string, provider Provider, cfg ServeConfig) error {
	mode := cfg.SocketMode
	if mode == 0 {
		mode = defaultSocketMode
	}
	ln, err := ListenUnix(ctx, socketPath, mode)
	if err != nil {
		return err
	}
	return ServeListener(ctx, ln, provider, cfg)
}

// ServeListener is ServeWithOptions for a socket that is open already, such as the
// one from ListenSystemd.
func ServeListener(ctx context.Context, ln net.Listener, provider Provider, cfg ServeConfig) error {
	stopTimeout := cfg.StopTimeout
	if stopTimeout <= 0 {
		stopTimeout = defaultStopTimeout
	}
	srv := grpc.NewServer(cfg.ServerOptions...)
	adapter := newServer(provider)
	adapter.stopping = ctx.Done() // acasad always watches the status, so that has to end first
	v1alpha1.RegisterRemoteAccessProviderServer(srv, adapter)
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()

	select {
	case err := <-failed:
		if errors.Is(err, grpc.ErrServerStopped) {
			return nil
		}
		return err
	case <-ctx.Done():
	}
	force := time.AfterFunc(stopTimeout, srv.Stop)
	defer force.Stop()
	srv.GracefulStop()
	return nil
}

// ListenSystemd returns the one socket that systemd has opened for this program. So
// systemd decides who may connect, and the program needs no folder for it.
func ListenSystemd() (net.Listener, error) {
	pid, fds := os.Getenv("LISTEN_PID"), os.Getenv("LISTEN_FDS")
	if pid != strconv.Itoa(os.Getpid()) || fds != "1" {
		return nil, fmt.Errorf("systemd gave %q sockets to the program %q, and one is needed here", fds, pid)
	}
	const first = 3 // after stdin, stdout and stderr
	syscall.CloseOnExec(first)
	file := os.NewFile(first, "provider")
	defer func() { _ = file.Close() }() // the listener has a copy
	ln, err := net.FileListener(file)
	if err != nil {
		return nil, err
	}
	if _, ok := ln.(*net.UnixListener); !ok {
		_ = ln.Close()
		return nil, errors.New("the socket from systemd isn't a Unix socket")
	}
	return ln, nil
}

// ListenUnix listens on path for the owner and optionally the group only. It
// removes a stale socket left by a crash, but never a live listener, a regular
// file or a symlink.
func ListenUnix(ctx context.Context, path string, mode fs.FileMode) (net.Listener, error) {
	if mode != 0o600 && mode != 0o660 {
		return nil, fmt.Errorf("remoteaccess: socket mode must be 0600 or 0660, not %04o", mode)
	}
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	case info.Mode().Type() != fs.ModeSocket:
		return nil, fmt.Errorf("%s exists and is not a socket", path)
	default:
		var dialer net.Dialer
		conn, dialErr := dialer.DialContext(ctx, "unix", path)
		if dialErr == nil {
			_ = conn.Close()
			return nil, fmt.Errorf("another program already listens on %s", path)
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) {
			return nil, dialErr
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, mode); err != nil { //nolint:gosec // mode is checked above
		_ = ln.Close()
		_ = os.Remove(path)
		return nil, err
	}
	return ln, nil
}
