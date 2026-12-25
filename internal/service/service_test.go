package service

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestListenUnixReplacesOnlyDeadSockets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sock")

	first, err := ListenUnix(t.Context(), path, 0o660)
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o660 {
		t.Errorf("socket mode is %o, want 660", info.Mode().Perm())
	}
	if _, err := ListenUnix(t.Context(), path, 0o660); err == nil {
		t.Error("took over a socket that still answers")
	}

	// A crash leaves the socket file behind.
	first.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = first.Close()
	second, err := ListenUnix(t.Context(), path, 0o660)
	if err != nil {
		t.Fatalf("did not replace a dead socket: %v", err)
	}
	_ = second.Close()
}

// Whoever connects before the rights are narrowed stays connected, so the
// socket must never be open to more than it should.
func TestASocketIsNeverOpenToOthers(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0o002)) // the group may write new files, as on many systems
	path := filepath.Join(t.TempDir(), "s.sock")
	stop := make(chan struct{})
	widest := make(chan os.FileMode)
	go func() {
		var seen os.FileMode
		for {
			select {
			case <-stop:
				widest <- seen
				return
			default:
				if info, err := os.Lstat(path); err == nil {
					seen |= info.Mode().Perm()
				}
			}
		}
	}()
	for range 2000 {
		ln, err := ListenUnix(t.Context(), path, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_ = ln.Close()
	}
	close(stop)
	if got := <-widest; got&^0o600 != 0 {
		t.Errorf("for a moment, the socket had %v", got)
	}
}

func TestOnlySomePeopleMayConnect(t *testing.T) {
	for _, c := range []struct {
		uid  int
		want bool
	}{{os.Geteuid(), true}, {os.Geteuid() + 1, false}} {
		ln, err := ListenUnix(t.Context(), filepath.Join(t.TempDir(), "s.sock"), 0o600)
		if err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		served := make(chan error, 1)
		go func() { served <- ServeHTTP(ctx, OnlyFrom(ln, c.uid), http.NotFoundHandler()) }()
		// Twice, because one refusal must not end the service.
		for range 2 {
			client := &http.Client{Transport: &http.Transport{
				DisableKeepAlives: true,
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", ln.Addr().String())
				},
			}}
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://x/", nil)
			res, err := client.Do(req)
			if err == nil {
				_ = res.Body.Close()
			}
			if answered := err == nil; answered != c.want {
				t.Errorf("uid %d: answered %t, %v", c.uid, answered, err)
			}
		}
		stop()
		if err := <-served; err != nil {
			t.Error(err)
		}
	}
}

func TestListenUnixKeepsOtherFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenUnix(t.Context(), path, 0o660); err == nil {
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

// Whoever asks for much and then doesn't read must not keep it in memory. Whoever
// reads slowly gets everything, however long it takes.
func TestSomebodyWhoStopsReading(t *testing.T) {
	before := sendTimeout
	t.Cleanup(func() { sendTimeout = before })
	sendTimeout = 200 * time.Millisecond
	const size = 4 << 20
	ln, err := ListenUnix(t.Context(), filepath.Join(t.TempDir(), "s.sock"), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	sent := make(chan error, 1)
	served := make(chan error, 1)
	go func() {
		served <- ServeHTTP(ctx, EndStuck(ln), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, err := w.Write(make([]byte, size)) // in one piece, as a listing is
			sent <- err
		}))
	}()
	ask := func() net.Conn {
		var d net.Dialer
		conn, err := d.DialContext(t.Context(), "unix", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(conn, "GET / HTTP/1.0\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		return conn
	}

	stuck := ask()
	defer func() { _ = stuck.Close() }()
	select {
	case err := <-sent:
		if err == nil {
			t.Error("everything was sent to somebody who doesn't read")
		}
	case <-time.After(5 * time.Second):
		t.Error("it waits for somebody who doesn't read")
		_ = stuck.Close()
		t.Log("after it left: ", <-sent)
	}

	slow := ask()
	defer func() { _ = slow.Close() }()
	start, got := time.Now(), int64(0)
	for {
		n, err := io.CopyN(io.Discard, slow, size/20)
		if got += n; err != nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := <-sent; err != nil || got < size || time.Since(start) < 2*sendTimeout {
		t.Errorf("reading slowly: %d bytes in %v, %v", got, time.Since(start), err)
	}
	stop()
	if err := <-served; err != nil {
		t.Error(err)
	}
}
