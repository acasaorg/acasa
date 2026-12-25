// Package service holds what every long-running program needs: listening on a
// Unix socket and stopping cleanly.
package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/coreos/go-systemd/v22/activation"
	"github.com/coreos/go-systemd/v22/daemon"
)

// StopTimeout is how long open requests may take to finish after a stop signal.
const StopTimeout = 10 * time.Second

var stopTimeout = StopTimeout // shorter in a test

// Context ends when systemd or a person asks the program to stop.
func Context() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
}

// ListenUnix listens on path for the owner and group only. It removes a socket
// left behind by a crash, but never one that still answers, and never a file
// that is not a socket.
func ListenUnix(ctx context.Context, path string) (net.Listener, error) {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	case info.Mode().Type() != fs.ModeSocket:
		return nil, fmt.Errorf("%s exists and is not a socket", path)
	default:
		var d net.Dialer
		conn, dialErr := d.DialContext(ctx, "unix", path)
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
	if err := os.Chmod(path, 0o660); err != nil { //nolint:gosec // the group is how acasad reaches the socket
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}

// Inherited returns the port that systemd holds for this program, or nil when
// somebody started it by hand.
func Inherited() (net.Listener, error) {
	all, err := activation.Listeners()
	if err != nil || len(all) == 0 {
		return nil, err
	}
	if len(all) > 1 || all[0] == nil {
		return nil, errors.New("systemd should pass exactly one port")
	}
	return all[0], nil
}

// Ready tells systemd that the program works, if systemd started it.
func Ready() {
	if _, err := daemon.SdNotify(true, daemon.SdNotifyReady); err != nil {
		slog.Warn("systemd can't be told that everything is ready", "error", err)
	}
}

// ServeHTTP serves until ctx ends, then lets open requests finish.
func ServeHTTP(ctx context.Context, ln net.Listener, h http.Handler) error {
	srv := &http.Server{Handler: endBody(h), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}

	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	err := srv.Shutdown(stopCtx)
	if errors.Is(err, context.DeadlineExceeded) {
		slog.Warn("some requests didn't finish in time, so they are cut off")
		return srv.Close()
	}
	return err
}

// restOfBody is how long a client may still send after it has its answer.
const restOfBody = 2 * time.Second

// endBody limits what Go does after an answer that didn't read the whole
// request, for example "sign in first": it waits for the rest, without a limit.
func endBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(restOfBody)) // the next request gets a new one
	})
}
