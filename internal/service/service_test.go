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

// Somebody who promises a body and never sends it must not hold up anything.
func TestAnUnfinishedBody(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- ServeHTTP(ctx, ln, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	}()
	var d net.Dialer
	conn, err := d.DialContext(t.Context(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\n\r\nx"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_ = conn.SetReadDeadline(start.Add(8 * time.Second))
	answer := make([]byte, 12)
	if _, err := io.ReadFull(conn, answer); err != nil || string(answer) != "HTTP/1.1 401" {
		t.Errorf("got %q, %v", answer, err)
	}
	stop()
	if err := <-done; err != nil || time.Since(start) > 5*time.Second {
		t.Errorf("stopped after %v: %v", time.Since(start), err)
	}
}

func TestARequestThatNeverFinishes(t *testing.T) {
	stopTimeout = 50 * time.Millisecond
	t.Cleanup(func() { stopTimeout = StopTimeout })
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	forever := make(chan struct{})
	defer close(forever)
	served := make(chan error, 1)
	go func() {
		served <- ServeHTTP(ctx, ln, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { stop(); <-forever }))
	}()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+ln.Addr().String(), nil)
	if res, err := http.DefaultClient.Do(req); err == nil { // it is cut off, and doesn't wait for the end of the test
		_ = res.Body.Close()
		t.Error("got an answer")
	}
	if err := <-served; err != nil {
		t.Error(err)
	}
}
