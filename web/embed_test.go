package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestHandler(t *testing.T) {
	built := fstest.MapFS{
		"index.html":       {Data: []byte("page")},
		"assets/app-1a.js": {Data: []byte("code")},
	}
	for _, tc := range []struct {
		path, body, cache string
		code              int
	}{
		{"/", "page", "no-cache", http.StatusOK},
		{"/files/photos", "page", "no-cache", http.StatusOK},
		{"/assets/app-1a.js", "code", "public, max-age=31536000, immutable", http.StatusOK},
		{"/assets/gone.js", "404", "", http.StatusNotFound},
	} {
		rec := httptest.NewRecorder()
		handler(built).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.path, nil))
		if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.body) || rec.Header().Get("Cache-Control") != tc.cache {
			t.Errorf("%s: got %d %q %q", tc.path, rec.Code, rec.Body, rec.Header().Get("Cache-Control"))
		}
	}
}

func TestHandlerWithoutBuild(t *testing.T) {
	rec := httptest.NewRecorder()
	handler(fstest.MapFS{}).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "make build") {
		t.Errorf("got %d %q", rec.Code, rec.Body)
	}
}
