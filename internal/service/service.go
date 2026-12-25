// Package service holds what every long-running program needs: listening on a
// Unix socket and stopping cleanly.
package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/coreos/go-systemd/v22/activation"
	"github.com/coreos/go-systemd/v22/daemon"
	"golang.org/x/sys/unix"
)

// StopTimeout is how long open requests may take to finish after a stop signal.
const StopTimeout = 10 * time.Second

var stopTimeout = StopTimeout // shorter in a test

// Context ends when systemd or a person asks the program to stop.
func Context() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
}

// ListenUnix listens on path, which never has more rights than mode. It removes a socket
// left behind by a crash, but never one that still answers, and never a file
// that is not a socket.
func ListenUnix(ctx context.Context, path string, mode fs.FileMode) (net.Listener, error) {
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

	// Linux makes the file with the rights of the socket itself, without those that the
	// umask forbids. So nobody else can connect before chmod has given the rest.
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var chmodErr error
		err := c.Control(func(fd uintptr) { chmodErr = unix.Fchmod(int(fd), uint32(mode.Perm())) })
		return errors.Join(err, chmodErr)
	}}
	ln, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, mode); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}

// OnlyFrom closes every connection that doesn't come from one of these Linux
// users, whatever the rights of the socket are.
func OnlyFrom(ln net.Listener, uids ...int) net.Listener { return checked{ln, slices.Clone(uids)} }

type checked struct {
	net.Listener
	uids []int
}

// Accept implements net.Listener.
func (l checked) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		uid, err := peer(conn)
		if err == nil && slices.Contains(l.uids, uid) {
			return conn, nil
		}
		slog.Warn("a connection was refused", "uid", uid, "error", err)
		_ = conn.Close()
	}
}

// sendTimeout is how long a client may take to read one piece of an answer.
var sendTimeout = 2 * time.Minute // shorter in a test

// piece is small enough that also a very slow connection takes it in time.
const piece = 64 << 10

// EndStuck closes connections whose client stops reading. The answer would stay
// in memory otherwise. There is no limit for a whole answer, so a slow client
// can read for hours.
func EndStuck(ln net.Listener) net.Listener { return unstuck{ln} }

type unstuck struct{ net.Listener }

// Accept implements net.Listener.
func (l unstuck) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return timedConn{conn}, nil
}

type timedConn struct{ net.Conn }

// Write implements net.Conn.
func (c timedConn) Write(b []byte) (int, error) {
	sent := 0
	for {
		if err := c.SetWriteDeadline(time.Now().Add(sendTimeout)); err != nil {
			return sent, err
		}
		n, err := c.Conn.Write(b[sent:min(sent+piece, len(b))])
		if sent += n; err != nil || sent == len(b) {
			return sent, err
		}
	}
}

// peer returns the Linux user that opened a connection. The kernel says so.
func peer(conn net.Conn) (int, error) {
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return -1, errors.New("not a Unix socket")
	}
	raw, err := unixConn.SyscallConn()
	if err != nil {
		return -1, err
	}
	var cred *unix.Ucred
	var credErr error
	err = raw.Control(func(fd uintptr) { cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) })
	if err := errors.Join(err, credErr); err != nil {
		return -1, err
	}
	if cred.Uid == math.MaxUint32 {
		return -1, errors.New("invalid peer uid")
	}
	return int(cred.Uid), nil
}

// Inherited returns the port that systemd holds for this program, or nil when
// somebody started it by hand. Every passed file descriptor is closed before
// returning (net.FileListener duplicates the one it keeps).
func Inherited() (net.Listener, error) {
	files := activation.Files(true)
	if len(files) == 0 {
		return nil, nil
	}
	defer func() {
		for _, f := range files {
			if f != nil {
				_ = f.Close()
			}
		}
	}()
	if len(files) != 1 || files[0] == nil {
		return nil, errors.New("systemd should pass exactly one port")
	}
	return net.FileListener(files[0])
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
