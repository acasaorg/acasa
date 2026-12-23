package service

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestListenUnixReplacesOnlyDeadSockets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sock")

	first, err := ListenUnix(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o660 {
		t.Errorf("socket mode is %o, want 660", info.Mode().Perm())
	}
	if _, err := ListenUnix(t.Context(), path); err == nil {
		t.Error("took over a socket that still answers")
	}

	// A crash leaves the socket file behind.
	first.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = first.Close()
	second, err := ListenUnix(t.Context(), path)
	if err != nil {
		t.Fatalf("did not replace a dead socket: %v", err)
	}
	_ = second.Close()
}

func TestListenUnixKeepsOtherFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenUnix(t.Context(), path); err == nil {
		t.Fatal("listened on a normal file")
	}
	if got, _ := os.ReadFile(path); string(got) != "keep" {
		t.Error("the file was changed")
	}
}

func TestServeHTTPFinishesOpenRequests(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		time.Sleep(50 * time.Millisecond)
		_, _ = io.WriteString(w, "done")
	})

	ctx, stop := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- ServeHTTP(ctx, ln, h) }()
	go func() { <-started; stop() }()

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+ln.Addr().String(), nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if body, _ := io.ReadAll(res.Body); string(body) != "done" {
		t.Errorf("got %q, want the whole answer", body)
	}
	if err := <-served; err != nil {
		t.Errorf("stop was not clean: %v", err)
	}
}
