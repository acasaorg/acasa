package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	ctx, stop := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer stop()
	dir := t.TempDir()
	err := run(ctx, options{listen: "127.0.0.1:0", database: filepath.Join(dir, "acasa.db"), hostSocket: filepath.Join(dir, "none.sock")})
	if err != nil {
		t.Error(err)
	}
}

func TestNeedsItsFiles(t *testing.T) {
	if err := run(t.Context(), options{listen: "127.0.0.1:0"}); err == nil {
		t.Error("started without a database")
	}
}
