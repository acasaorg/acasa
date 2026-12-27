// Command acasa-filed does file work for one person, as that person's own
// Linux user. It listens only on a Unix socket (inherited from systemd or
// created via --socket) and exits cleanly after --idle-timeout of inactivity.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io/fs"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/files"
	"github.com/acasaorg/acasa/internal/service"
)

const defaultIdleTimeout = 15 * time.Minute

type options struct {
	socket      string
	folder      string
	thumbCache  string
	uid         int
	hasAllowUID bool
	allowUID    int
	idleTimeout time.Duration
	inherited   func() (net.Listener, error)
}

func main() {
	socket := flag.String("socket", "", "Unix socket to listen on (must not be set when socket-activated by systemd)")
	folder := flag.String("folder", "", "folder that holds everybody's files")
	thumbCache := flag.String("thumb-cache", "", "optional private 0700 folder outside --folder for cached thumbnails")
	allowUID := flag.Int("allow-uid", -1, "optional additional non-root Linux UID allowed to connect over a systemd-inherited socket (e.g. acasad)")
	idleTimeout := flag.Duration("idle-timeout", defaultIdleTimeout, "stop after this duration with no active requests (0 disables)")
	flag.Parse()

	ctx, stop := service.Context()
	defer stop()
	err := runWithOptions(ctx, options{
		socket:      *socket,
		folder:      *folder,
		thumbCache:  *thumbCache,
		uid:         os.Geteuid(),
		hasAllowUID: *allowUID != -1,
		allowUID:    *allowUID,
		idleTimeout: *idleTimeout,
		inherited:   service.Inherited,
	})
	if err != nil {
		slog.Error("acasa-filed stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, socket, folder string, uid int) error {
	return runWithOptions(ctx, options{
		socket:      socket,
		folder:      folder,
		uid:         uid,
		idleTimeout: defaultIdleTimeout,
		inherited:   service.Inherited,
	})
}

func runWithOptions(ctx context.Context, opt options) error {
	if opt.uid <= 0 {
		return errors.New("acasa-filed must run as the person it works for, never as root")
	}
	if opt.folder == "" {
		return errors.New("--folder is required")
	}
	if opt.idleTimeout < 0 {
		return errors.New("--idle-timeout must not be negative")
	}
	if opt.hasAllowUID {
		if opt.allowUID <= 0 || int64(opt.allowUID) >= math.MaxUint32 {
			return errors.New("--allow-uid must be a valid non-root Linux UID")
		}
	}

	var ln net.Listener
	if opt.inherited != nil {
		var err error
		ln, err = opt.inherited()
		if err != nil {
			return err
		}
	}
	inherited := ln != nil
	closeOnErr := true
	defer func() {
		if closeOnErr && ln != nil {
			_ = ln.Close()
		}
	}()

	if inherited {
		if opt.socket != "" {
			return errors.New("--socket cannot be used together with a systemd-inherited socket")
		}
		if err := validateInheritedUnixSocket(ln); err != nil {
			return err
		}
	} else {
		// C3: Outside systemd socket activation, --socket is strictly 0600 so
		// another non-root UID cannot reach it; refuse misleading cross-UID flags.
		if opt.hasAllowUID && opt.allowUID != opt.uid {
			return errors.New("--allow-uid for another user requires a systemd-inherited socket")
		}
		if opt.socket == "" {
			return errors.New("--socket is required")
		}
		var err error
		// Whoever reaches it acts as this person, and their group can have other members.
		ln, err = service.ListenUnix(ctx, opt.socket, 0o600)
		if err != nil {
			return err
		}
	}

	tree, err := files.Open(opt.folder)
	if err != nil {
		return err
	}
	defer func() { _ = tree.Close() }()
	if opt.thumbCache != "" {
		if err := tree.EnableThumbnails(opt.thumbCache); err != nil {
			return err
		}
	}

	// In the background, because it can take long, and the first person is already waiting.
	tidyCtx, stopTidy := context.WithCancel(ctx)
	tidied := make(chan struct{})
	go func() {
		defer close(tidied)
		if err := tree.Tidy(tidyCtx); err != nil && tidyCtx.Err() == nil {
			slog.Error("cleaning up failed", "error", err)
		}
	}()
	defer func() { stopTidy(); <-tidied }() // before the folder is closed

	allowedUIDs := []int{0, opt.uid}
	if opt.hasAllowUID && opt.allowUID != opt.uid {
		allowedUIDs = append(allowedUIDs, opt.allowUID)
	}

	serveCtx, cancelServe := context.WithCancel(ctx)
	defer cancelServe()

	handler := routes(tree)
	var tracker *idleTracker
	if opt.idleTimeout > 0 {
		tracker = newIdleTracker(opt.idleTimeout, func() {
			slog.Info("acasa-filed idle timeout reached, stopping", "idle", opt.idleTimeout)
			cancelServe()
		})
		defer tracker.stop()
		handler = tracker.wrap(handler)
	}

	closeOnErr = false
	slog.Info("acasa-filed is ready", "socket", ln.Addr().String(), "idle_timeout", opt.idleTimeout)
	service.Ready()
	return service.ServeHTTP(serveCtx, service.EndStuck(service.OnlyFrom(ln, allowedUIDs...)), handler)
}

func validateInheritedUnixSocket(ln net.Listener) error {
	unixLn, ok := ln.(*net.UnixListener)
	if !ok {
		return errors.New("inherited socket must be a Unix socket")
	}
	// Preserve systemd's socket file on disk across idle shutdowns (I1).
	unixLn.SetUnlinkOnClose(false)

	addr := unixLn.Addr().String()
	if addr == "" || strings.HasPrefix(addr, "@") || strings.ContainsRune(addr, 0) {
		return errors.New("inherited Unix socket must be a filesystem path")
	}

	// Verify SO_TYPE == SOCK_STREAM on the inherited socket fd.
	raw, err := unixLn.SyscallConn()
	if err != nil {
		return err
	}
	var sockType int
	var sockErr error
	if ctrlErr := raw.Control(func(fd uintptr) {
		sockType, sockErr = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_TYPE)
	}); ctrlErr != nil || sockErr != nil {
		return errors.Join(ctrlErr, sockErr)
	}
	if sockType != syscall.SOCK_STREAM {
		return errors.New("inherited Unix socket must be SOCK_STREAM")
	}

	// If the socket path is stat-able, refuse world-accessible sockets (e.g. systemd's 0666 default).
	if info, err := os.Lstat(addr); err == nil {
		if info.Mode().Type() != fs.ModeSocket {
			return errors.New("inherited socket path is not a socket")
		}
		if info.Mode().Perm()&0o007 != 0 {
			return errors.New("inherited socket must not be world-accessible")
		}
	}
	return nil
}

func routes(tree *files.Tree) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "version": brand.Version()})
	})
	mux.Handle("/files/", files.Routes(tree))
	return mux
}

// idleTracker cancels the worker after timeout with zero in-flight requests.
// A monotonic generation counter prevents stale timer goroutines from shutting
// down after a new request arrives (C1), and once stopped new requests are
// rejected immediately with 503 so they never start streaming right before
// shutdown (C2).
type idleTracker struct {
	timeout time.Duration
	onIdle  func()

	mu       sync.Mutex
	inFlight int
	gen      uint64
	stopped  bool
	timer    *time.Timer
}

func newIdleTracker(timeout time.Duration, onIdle func()) *idleTracker {
	t := &idleTracker{timeout: timeout, onIdle: onIdle}
	t.mu.Lock()
	t.armLocked()
	t.mu.Unlock()
	return t
}

func (t *idleTracker) armLocked() {
	if t.timer != nil {
		t.timer.Stop()
	}
	t.gen++
	gen := t.gen
	t.timer = time.AfterFunc(t.timeout, func() { t.fired(gen) })
}

func (t *idleTracker) fired(gen uint64) {
	t.mu.Lock()
	if t.stopped || t.inFlight > 0 || gen != t.gen {
		t.mu.Unlock()
		return
	}
	t.stopped = true
	t.mu.Unlock()
	t.onIdle()
}

func (t *idleTracker) startRequest() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped {
		return false
	}
	t.inFlight++
	t.gen++
	if t.timer != nil {
		t.timer.Stop()
	}
	return true
}

func (t *idleTracker) endRequest() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.inFlight > 0 {
		t.inFlight--
	}
	if t.inFlight == 0 && !t.stopped {
		t.armLocked()
	}
}

func (t *idleTracker) stop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stopped = true
	t.gen++
	if t.timer != nil {
		t.timer.Stop()
	}
}

func (t *idleTracker) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !t.startRequest() {
			w.Header().Set("Connection", "close")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		defer t.endRequest()
		next.ServeHTTP(w, r)
	})
}
