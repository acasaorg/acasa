package vm

import (
	"bytes"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// TestDownload needs no machine. The server breaks off after each megabyte.
func TestDownload(t *testing.T) {
	want := make([]byte, 9<<20+5)
	_, _ = rand.Read(want)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.ServeContent(&short{ResponseWriter: w, left: 1 << 20}, r, "", time.Time{}, bytes.NewReader(want))
	}))
	defer server.Close()
	file, err := os.Create(filepath.Join(t.TempDir(), "image"))
	must(t, err)
	defer func() { _ = file.Close() }()
	must(t, fetch(t.Context(), server.URL, file))
	got, err := os.ReadFile(file.Name())
	must(t, err)
	if !bytes.Equal(got, want) {
		t.Errorf("got other bytes, %d instead of %d", len(got), len(want))
	}
	if n := requests.Load(); n > 12 {
		t.Errorf("%d requests, so a piece didn't go on where it had ended", n)
	}
	if check(file.Name(), image{SHA256: "00"}) == nil {
		t.Error("accepted an image with another checksum")
	}
}

type short struct {
	http.ResponseWriter
	left int
}

func (s *short) Write(p []byte) (int, error) {
	if len(p) > s.left {
		_, _ = s.ResponseWriter.Write(p[:s.left])
		_ = http.NewResponseController(s.ResponseWriter).Flush()
		panic(http.ErrAbortHandler)
	}
	s.left -= len(p)
	return s.ResponseWriter.Write(p)
}
