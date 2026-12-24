// Command acasa-filed does file work for one person, as that person's own
// Linux user. It listens only on a Unix socket and exits after inactivity.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/files"
	"github.com/acasaorg/acasa/internal/service"
)

const defaultIdleTimeout = 15 * time.Minute

type options struct {
	socket      string
	root        string
	idleTimeout time.Duration
	uid         int
	euid        int
}

func main() {
	var o options
	flag.StringVar(&o.socket, "socket", "", "Unix socket to listen on")
	flag.StringVar(&o.root, "root", "", "root directory confined by os.Root")
	flag.DurationVar(&o.idleTimeout, "idle", defaultIdleTimeout, "exit cleanly after this duration of inactivity (0 disables)")
	flag.Parse()
	o.uid = os.Getuid()
	o.euid = os.Geteuid()

	ctx, stop := service.Context()
	defer stop()
	if err := runOptions(ctx, o); err != nil {
		slog.Error("acasa-filed stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, socket string, uid int) error {
	return runOptions(ctx, options{socket: socket, uid: uid, euid: uid})
}

func runOptions(ctx context.Context, o options) (err error) {
	if o.socket == "" {
		return errors.New("--socket is required")
	}
	if o.uid == 0 || o.euid == 0 {
		return errors.New("acasa-filed must run as the person it works for, never as root")
	}

	var store *files.Store
	if o.root != "" {
		store, err = files.Open(o.root)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, store.Close()) }()
	}

	ln, err := service.ListenUnix(ctx, o.socket)
	if err != nil {
		return err
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var tracker *idleTracker
	if o.idleTimeout > 0 {
		tracker = newIdleTracker(o.idleTimeout, cancel)
		defer tracker.stop()
	}

	slog.Info("acasa-filed is ready", "socket", o.socket)
	return service.ServeHTTP(runCtx, ln, routes(store, tracker))
}

func routes(store *files.Store, idle *idleTracker) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": brand.Version()})
	})

	if store != nil {
		mux.HandleFunc("GET /files/list", func(w http.ResponseWriter, r *http.Request) {
			entries, err := store.List(r.URL.Query().Get("path"))
			if err != nil {
				writeFileError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
		})

		mux.HandleFunc("GET /files/search", func(w http.ResponseWriter, r *http.Request) {
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			entries, err := store.Search(r.Context(), r.URL.Query().Get("q"), limit)
			if err != nil {
				writeFileError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
		})

		mux.HandleFunc("GET /files/download", func(w http.ResponseWriter, r *http.Request) {
			rel := r.URL.Query().Get("path")
			f, st, err := store.OpenDownload(rel)
			if err != nil {
				writeFileError(w, err)
				return
			}
			defer func() { _ = f.Close() }()
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
			if disp := mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(rel)}); disp != "" {
				w.Header().Set("Content-Disposition", disp)
			} else {
				w.Header().Set("Content-Disposition", "attachment")
			}
			http.ServeContent(w, r, path.Base(rel), st.ModTime(), f)
		})

		mux.HandleFunc("POST /files/mkdir", func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Path string `json:"path"`
			}
			if !decodeBody(w, r, &body) {
				return
			}
			if err := store.Mkdir(body.Path); err != nil {
				writeFileError(w, err)
				return
			}
			w.WriteHeader(http.StatusCreated)
		})

		mux.HandleFunc("POST /files/move", func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				From string `json:"from"`
				To   string `json:"to"`
			}
			if !decodeBody(w, r, &body) {
				return
			}
			if err := store.Move(r.Context(), body.From, body.To, nil); err != nil {
				writeFileError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})

		mux.HandleFunc("POST /files/trash", func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Path string `json:"path"`
			}
			if !decodeBody(w, r, &body) {
				return
			}
			entry, err := store.Trash(body.Path)
			if err != nil {
				writeFileError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, entry)
		})

		mux.HandleFunc("GET /files/trash", func(w http.ResponseWriter, _ *http.Request) {
			entries, err := store.ListTrash()
			if err != nil {
				writeFileError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
		})

		mux.HandleFunc("POST /files/trash/{id}/restore", func(w http.ResponseWriter, r *http.Request) {
			restored, err := store.Restore(r.PathValue("id"))
			if err != nil {
				writeFileError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"path": restored})
		})
	}

	if idle == nil {
		return mux
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Health checks must not prevent an idle worker from shutting down.
		if r.URL.Path == "/health" {
			mux.ServeHTTP(w, r)
			return
		}
		idle.begin()
		defer idle.end()
		mux.ServeHTTP(w, r)
	})
}

func decodeBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	defer func() { _ = r.Body.Close() }()
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "bad_request"})
		return false
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "bad_request"})
		return false
	}
	return true
}

func writeFileError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, files.ErrInvalidPath),
		errors.Is(err, files.ErrInvalidName),
		errors.Is(err, files.ErrNotDir),
		errors.Is(err, unix.ENOTDIR),
		errors.Is(err, unix.EISDIR),
		errors.Is(err, unix.ENAMETOOLONG),
		errors.Is(err, unix.EINVAL):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_path"})
	case errors.Is(err, files.ErrExists):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "already_exists"})
	case errors.Is(err, files.ErrNotRegular):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "not_a_file"})
	case errors.Is(err, files.ErrNoSpace), errors.Is(err, unix.ENOSPC), errors.Is(err, unix.EDQUOT):
		writeJSON(w, http.StatusInsufficientStorage, map[string]string{"code": "no_space"})
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, files.ErrTrashNotFound), errors.Is(err, files.ErrUploadNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
	case errors.Is(err, fs.ErrPermission),
		errors.Is(err, files.ErrStagingUntrusted),
		errors.Is(err, unix.EACCES),
		errors.Is(err, unix.EPERM),
		strings.Contains(err.Error(), "escapes from parent"):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "permission_denied"})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type idleTracker struct {
	timeout time.Duration
	onIdle  func()
	mu      sync.Mutex
	active  int
	gen     uint64
	timer   *time.Timer
	stopped bool
}

func newIdleTracker(timeout time.Duration, onIdle func()) *idleTracker {
	t := &idleTracker{timeout: timeout, onIdle: onIdle}
	t.timer = time.AfterFunc(timeout, func() { t.fire(0) })
	return t
}

func (t *idleTracker) fire(expectedGen uint64) {
	t.mu.Lock()
	if t.stopped || t.active > 0 || t.gen != expectedGen {
		t.mu.Unlock()
		return
	}
	t.stopped = true
	t.timer = nil
	t.mu.Unlock()
	t.onIdle()
}

func (t *idleTracker) begin() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.active++
	t.gen++
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
}

func (t *idleTracker) end() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.active--
	if t.active == 0 && !t.stopped {
		gen := t.gen
		t.timer = time.AfterFunc(t.timeout, func() { t.fire(gen) })
	}
}

func (t *idleTracker) stop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stopped = true
	t.gen++
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
}
