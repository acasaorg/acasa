package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acasaorg/acasa/internal/api"
)

func TestRoutes(t *testing.T) {
	for path, want := range map[string]int{
		"/api/v1/health":  http.StatusOK,
		"/api/v1/unknown": http.StatusNotFound,
	} {
		rec := httptest.NewRecorder()
		routes(api.Services{}).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		if rec.Code != want {
			t.Errorf("%s: got %d, want %d", path, rec.Code, want)
		}
		if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Errorf("%s can be shown inside another page", path)
		}
	}
}

func TestStartsAndStopsWithoutAcasaHostd(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	dir := t.TempDir()
	ready := make(chan struct{})
	o := options{listen: "127.0.0.1:0", ready: func() { close(ready) }, database: filepath.Join(dir, "acasa.db"), hostSocket: filepath.Join(dir, "none.sock")}
	stopped := make(chan error, 1)
	go func() { stopped <- run(ctx, o) }()
	select {
	case <-ready:
		stop()
	case err := <-stopped:
		t.Fatalf("it stopped by itself: %v", err)
	}
	if err := <-stopped; err != nil {
		t.Error(err)
	}
}

func TestCopyDatabase(t *testing.T) {
	from, to := filepath.Join(t.TempDir(), "acasa.db"), filepath.Join(t.TempDir(), "copy.db")
	if err := copyDatabase(t.Context(), from, to); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(to); err != nil || info.Mode().Perm() != 0o600 || info.Size() == 0 {
		t.Error(info, err)
	}
	if err := copyDatabase(t.Context(), from, to); err == nil {
		t.Error("replaced a file")
	}
}

func TestNeedsItsFiles(t *testing.T) {
	if err := run(t.Context(), options{listen: "127.0.0.1:0"}); err == nil {
		t.Error("started without a database")
	}
	dir := t.TempDir()
	o := options{listen: "127.0.0.1:0", database: filepath.Join(dir, "metrics.db"), hostSocket: filepath.Join(dir, "none.sock")}
	if err := run(t.Context(), o); err == nil {
		t.Error("accounts and measurements would share a file")
	}
}

// Example disks must never pass for real ones.
func TestSaysThatItIsFake(t *testing.T) {
	before := slog.Default()
	defer slog.SetDefault(before)
	for _, fake := range []bool{true, false} {
		var log bytes.Buffer
		slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
		ctx, stop := context.WithCancel(t.Context())
		dir := t.TempDir()
		o := options{listen: "127.0.0.1:0", ready: stop, database: filepath.Join(dir, "acasa.db"), hostSocket: filepath.Join(dir, "none.sock"), fake: fake}
		err := run(ctx, o)
		stop()
		if want := fmt.Sprintf("fake=%v", fake); err != nil || !strings.Contains(log.String(), want) {
			t.Errorf("no %s in %s, %v", want, log.String(), err)
		}
	}
}
