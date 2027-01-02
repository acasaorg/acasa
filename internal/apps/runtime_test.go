package apps

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestDockerRuntimeUnixSocketQueries(t *testing.T) {
	t.Parallel()
	sock := filepath.Join(t.TempDir(), "docker.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	mux := http.NewServeMux()
	mux.HandleFunc("/_ping", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("OK"))
	})
	mux.HandleFunc("/info", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"DockerRootDir": "/var/lib/docker"})
	})
	mux.HandleFunc("/containers/json", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("all") != "1" {
			http.Error(w, "missing all=1", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"State":  "running",
				"Status": "Up 10 seconds",
				"Labels": map[string]string{"com.docker.compose.project": "uptime-kuma", "com.docker.compose.service": "uptime-kuma"},
			},
		})
	})

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	rt := NewDockerRuntime("/nonexistent/acasa-compose", sock)
	if err := rt.Ping(t.Context()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	root, err := rt.DataRoot(t.Context())
	if err != nil || root != "/var/lib/docker" {
		t.Fatalf("DataRoot = (%q, %v), want (/var/lib/docker, nil)", root, err)
	}
	cs, err := rt.Containers(t.Context(), "uptime-kuma")
	if err != nil {
		t.Fatalf("Containers: %v", err)
	}
	if len(cs) != 1 || cs[0].Service != "uptime-kuma" || cs[0].State != "running" {
		t.Fatalf("unexpected containers: %+v", cs)
	}

	// Missing socket returns ErrDockerUnavailable.
	missing := NewDockerRuntime("/nonexistent/acasa-compose", filepath.Join(t.TempDir(), "missing.sock"))
	if err := missing.Ping(t.Context()); !errors.Is(err, ErrDockerUnavailable) {
		t.Fatalf("expected ErrDockerUnavailable, got %v", err)
	}
}

func TestDockerRuntimeHealthCheckRefusesRedirectsAndWaits(t *testing.T) {
	t.Parallel()

	// Server returns 302 on first 2 calls (must NOT follow redirect to /ok),
	// then 200 on the 3rd call.
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if calls.Add(1) < 3 {
			http.Redirect(w, r, "/ok", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	_, portStr, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil {
		t.Fatal(err)
	}

	rt := NewDockerRuntime("/nonexistent", "")
	rt.HealthPoll = 10 * time.Millisecond

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := rt.HealthCheck(ctx, uint16(port), "/api/entry-page"); err != nil {
		t.Fatalf("HealthCheck: %v", err)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("got %d calls, want 3 (redirects must not be followed)", got)
	}
}
