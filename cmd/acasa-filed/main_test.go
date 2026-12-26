package main

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func unixClient(socket string) *http.Client {
	var d net.Dialer
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.DialContext(ctx, "unix", socket)
		},
	}}
}

func waitForHealth(t *testing.T, client *http.Client) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://filed/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	var res *http.Response
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if res, err = client.Do(req); err == nil {
			return res
		}
	}
	t.Fatal(err)
	return nil
}

func TestAnswersHealthAndStops(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "filed.sock")
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- run(ctx, socket, t.TempDir(), os.Geteuid()) }()

	res := waitForHealth(t, unixClient(socket))
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Errorf("status %d", res.StatusCode)
	}
	if info, err := os.Stat(socket); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the socket: %v, %v", info.Mode(), err)
	}

	stop()
	if err := <-done; err != nil {
		t.Errorf("stop was not clean: %v", err)
	}
}

// The rights of the socket aren't the only thing that keeps others out.
func TestAnswersOnlyItsPerson(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may always ask")
	}
	socket := filepath.Join(t.TempDir(), "filed.sock")
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- run(ctx, socket, t.TempDir(), os.Geteuid()+1) }()
	var d net.Dialer
	var conn net.Conn
	var err error
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if conn, err = d.DialContext(t.Context(), "unix", socket); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	_, _ = conn.Write([]byte("GET /health HTTP/1.0\r\n\r\n"))
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := conn.Read(make([]byte, 1)); n != 0 || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("somebody else got an answer: %d, %v", n, err)
	}
	_ = conn.Close()
	stop()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestAllowUIDRequiresInheritedAndRejectsThirdUID(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may always ask")
	}
	// C3: --allow-uid for another user without inherited socket MUST be refused!
	err := runWithOptions(t.Context(), options{
		socket:      filepath.Join(t.TempDir(), "filed.sock"),
		folder:      t.TempDir(),
		uid:         os.Geteuid() + 1,
		hasAllowUID: true,
		allowUID:    os.Geteuid(),
		idleTimeout: defaultIdleTimeout,
	})
	if err == nil {
		t.Fatal("--allow-uid for another user accepted without inherited socket")
	}

	// With an inherited 0660 Unix socket, --allow-uid permits the configured UID.
	sock := filepath.Join(t.TempDir(), "inherited-allow.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sock, 0o660); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runWithOptions(ctx, options{
			folder:      t.TempDir(),
			uid:         os.Geteuid() + 1,
			hasAllowUID: true,
			allowUID:    os.Geteuid(),
			idleTimeout: defaultIdleTimeout,
			inherited:   func() (net.Listener, error) { return ln, nil },
		})
	}()
	res := waitForHealth(t, unixClient(sock))
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// A third unauthorized UID is STILL rejected even when --allow-uid is set!
	sock2 := filepath.Join(t.TempDir(), "inherited-deny.sock")
	ln2, err := lc.Listen(t.Context(), "unix", sock2)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sock2, 0o660); err != nil {
		t.Fatal(err)
	}
	ctx2, stop2 := context.WithCancel(t.Context())
	done2 := make(chan error, 1)
	go func() {
		done2 <- runWithOptions(ctx2, options{
			folder:      t.TempDir(),
			uid:         os.Geteuid() + 1,
			hasAllowUID: true,
			allowUID:    os.Geteuid() + 2,
			idleTimeout: defaultIdleTimeout,
			inherited:   func() (net.Listener, error) { return ln2, nil },
		})
	}()
	var d net.Dialer
	conn, err := d.DialContext(t.Context(), "unix", sock2)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = conn.Write([]byte("GET /health HTTP/1.0\r\n\r\n"))
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, rErr := conn.Read(make([]byte, 1)); n != 0 || errors.Is(rErr, os.ErrDeadlineExceeded) {
		t.Fatalf("unauthorized 3rd UID got answer: n=%d err=%v", n, rErr)
	}
	_ = conn.Close()
	stop2()
	if err := <-done2; err != nil {
		t.Fatal(err)
	}
}

func TestIdleShutdownStopsCleanlyResetsAndPreservesInheritedSocket(t *testing.T) {
	// Inherited Unix socket MUST remain on disk after idle exit (SetUnlinkOnClose(false), I1)!
	sock := filepath.Join(t.TempDir(), "inherited.sock")
	var lc net.ListenConfig
	unixLn, err := lc.Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sock, 0o660); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- runWithOptions(t.Context(), options{
			folder:      t.TempDir(),
			uid:         os.Geteuid(),
			idleTimeout: 200 * time.Millisecond,
			inherited:   func() (net.Listener, error) { return unixLn, nil },
		})
	}()

	client := unixClient(sock)
	for range 3 {
		res := waitForHealth(t, client)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", res.StatusCode)
		}
		time.Sleep(40 * time.Millisecond)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("idle stop error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("inherited worker did not stop on idle")
	}

	if _, err := os.Lstat(sock); err != nil {
		t.Fatalf("inherited socket file was unlinked on idle exit: %v", err)
	}
}

func TestIdleTrackerGenerationRaceOverlappingAndStoppedRejection(t *testing.T) {
	var firedCount atomic.Int32
	tr := newIdleTracker(40*time.Millisecond, func() { firedCount.Add(1) })
	defer tr.stop()

	// Overlapping requests: timer must NOT fire until ALL finish.
	if !tr.startRequest() {
		t.Fatal("1st startRequest rejected while active")
	}
	if !tr.startRequest() {
		t.Fatal("2nd startRequest rejected while active")
	}
	tr.endRequest()
	time.Sleep(80 * time.Millisecond)
	if firedCount.Load() != 0 {
		t.Fatal("idle timer fired while 2nd request still in flight")
	}

	// C1: Stale timer generation firing after a new request must be ignored!
	staleGen := uint64(1)
	tr.endRequest()
	tr.fired(staleGen)
	if firedCount.Load() != 0 {
		t.Fatal("stale timer generation triggered shutdown")
	}

	// Concurrent stress test under -race.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				if tr.startRequest() {
					time.Sleep(time.Millisecond)
					tr.endRequest()
				}
			}
		})
	}
	wg.Wait()

	// Once stopped, new requests are rejected immediately (C2).
	tr.stop()
	if tr.startRequest() {
		t.Fatal("startRequest succeeded after stop")
	}
}

func TestInheritedSocketAndFlagValidation(t *testing.T) {
	var lc net.ListenConfig

	// 1. Non-Unix inherited listener refused and closed.
	tcpLn, err := lc.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := runWithOptions(t.Context(), options{
		folder:      t.TempDir(),
		uid:         os.Geteuid(),
		idleTimeout: defaultIdleTimeout,
		inherited:   func() (net.Listener, error) { return tcpLn, nil },
	}); err == nil {
		t.Fatal("accepted TCP inherited listener")
	}

	// 2. World-accessible inherited socket (0666) refused (I1).
	worldSock := filepath.Join(t.TempDir(), "world.sock")
	worldLn, err := lc.Listen(t.Context(), "unix", worldSock)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(worldSock, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := runWithOptions(t.Context(), options{
		folder:      t.TempDir(),
		uid:         os.Geteuid(),
		idleTimeout: defaultIdleTimeout,
		inherited:   func() (net.Listener, error) { return worldLn, nil },
	}); err == nil {
		t.Fatal("accepted world-accessible 0666 inherited socket")
	}

	// 3. --socket + inherited socket conflict refused (I1).
	confSock := filepath.Join(t.TempDir(), "conf.sock")
	confLn, err := lc.Listen(t.Context(), "unix", confSock)
	if err != nil {
		t.Fatal(err)
	}
	if err := runWithOptions(t.Context(), options{
		socket:      confSock,
		folder:      t.TempDir(),
		uid:         os.Geteuid(),
		idleTimeout: defaultIdleTimeout,
		inherited:   func() (net.Listener, error) { return confLn, nil },
	}); err == nil {
		t.Fatal("accepted --socket together with inherited socket")
	}

	// 4. Invalid option values refused (I3).
	badOpts := []options{
		{socket: "s", folder: t.TempDir(), uid: 0},
		{socket: "s", folder: t.TempDir(), uid: -1},
		{socket: "s", folder: "", uid: 1000},
		{socket: "s", folder: t.TempDir(), uid: 1000, idleTimeout: -time.Second},
		{socket: "s", folder: t.TempDir(), uid: 1000, hasAllowUID: true, allowUID: 0},
		{socket: "s", folder: t.TempDir(), uid: 1000, hasAllowUID: true, allowUID: -2},
		{socket: "s", folder: t.TempDir(), uid: 1000, hasAllowUID: true, allowUID: int(math.MaxUint32)},
	}
	for i, opt := range badOpts {
		if err := runWithOptions(t.Context(), opt); err == nil {
			t.Errorf("badOpts[%d] accepted: %+v", i, opt)
		}
	}
}

func TestRefusesRoot(t *testing.T) {
	if err := run(t.Context(), filepath.Join(t.TempDir(), "filed.sock"), t.TempDir(), 0); err == nil {
		t.Error("started as root")
	}
}

func TestThumbCacheOptionServesAndValidates(t *testing.T) {
	folder := t.TempDir()
	// Cache directory inside --folder must fail fast at startup.
	if err := runWithOptions(t.Context(), options{
		socket:      filepath.Join(t.TempDir(), "bad.sock"),
		folder:      folder,
		thumbCache:  filepath.Join(folder, "inside"),
		uid:         os.Geteuid(),
		idleTimeout: defaultIdleTimeout,
	}); err == nil {
		t.Fatal("accepted --thumb-cache inside --folder")
	}

	// Valid external --thumb-cache serves GET /files/thumb over the Unix socket.
	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 120, 80))
	img.Set(0, 0, color.RGBA{R: 200, G: 100, B: 50, A: 255})
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "sample.png"), pngBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	sock := filepath.Join(t.TempDir(), "filed.sock")
	cacheDir := filepath.Join(t.TempDir(), "thumbs")
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runWithOptions(ctx, options{
			socket:      sock,
			folder:      folder,
			thumbCache:  cacheDir,
			uid:         os.Geteuid(),
			idleTimeout: defaultIdleTimeout,
		})
	}()

	client := unixClient(sock)
	res := waitForHealth(t, client)
	_ = res.Body.Close()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://filed/files/thumb?path=sample.png&w=128", nil)
	if err != nil {
		t.Fatal(err)
	}
	tRes, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = tRes.Body.Close()
	if tRes.StatusCode != http.StatusOK || tRes.Header.Get("Content-Type") != "image/jpeg" {
		t.Errorf("GET /files/thumb: status=%d ct=%q", tRes.StatusCode, tRes.Header.Get("Content-Type"))
	}

	stop()
	if err := <-done; err != nil {
		t.Errorf("stop was not clean: %v", err)
	}
}

// What an earlier worker left behind goes when the next one starts.
func TestCleansUpAtItsStart(t *testing.T) {
	folder, year := t.TempDir(), 365*24*time.Hour
	uploads := filepath.Join(folder, ".acasa-uploads", strconv.Itoa(os.Geteuid()))
	if err := os.MkdirAll(uploads, 0o700); err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(uploads, "ABCDEFGH.part")
	if err := errors.Join(os.WriteFile(part, []byte("x"), 0o600), os.Chtimes(part, time.Now().Add(-year), time.Now().Add(-year))); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "filed.sock")
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- run(ctx, socket, folder, os.Geteuid()) }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(part); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Error("the old upload is still there")
			break
		}
	}
	stop()
	if err := <-done; err != nil {
		t.Error(err)
	}
}
