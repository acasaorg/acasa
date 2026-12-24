package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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

func waitReady(t *testing.T, client *http.Client) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://filed/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	var res *http.Response
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if res, err = client.Do(req); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d, want 200", res.StatusCode)
	}
}

func TestAnswersHealthAndStops(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "filed.sock")
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- run(ctx, socket, 1000) }()

	waitReady(t, unixClient(socket))

	stop()
	if err := <-done; err != nil {
		t.Errorf("stop was not clean: %v", err)
	}
}

func TestRefusesRootUIDAndEUID(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "filed.sock")
	if err := run(t.Context(), sock, 0); err == nil {
		t.Error("started as uid=0")
	}
	if err := runOptions(t.Context(), options{socket: sock, uid: 0, euid: 1000}); err == nil {
		t.Error("started with real uid=0")
	}
	if err := runOptions(t.Context(), options{socket: sock, uid: 1000, euid: 0}); err == nil {
		t.Error("started with effective uid=0")
	}
}

func TestIdleTrackerStaleTimerDoesNotKillActiveRequest(t *testing.T) {
	var fired atomic.Int32
	tr := newIdleTracker(25*time.Millisecond, func() { fired.Add(1) })
	defer tr.stop()

	// Start a request right before the initial timer would fire, hold it well past timeout.
	time.Sleep(10 * time.Millisecond)
	tr.begin()
	time.Sleep(60 * time.Millisecond)
	if fired.Load() != 0 {
		t.Fatalf("idle callback fired %d times while request was active", fired.Load())
	}
	tr.end()
	// After request ends, idle should fire once.
	deadline := time.Now().Add(500 * time.Millisecond)
	for fired.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if fired.Load() != 1 {
		t.Fatalf("idle callback fired %d times after idle, want 1", fired.Load())
	}
}

func TestRangeDownloadHeadersErrorsConflictMoveTrashAndIdleExit(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "escape.html")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "clip.bin"), []byte("0123456789abcdefghij"), 0o600); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "filed.sock")
	ctx, stop := context.WithCancel(t.Context())
	defer stop()

	done := make(chan error, 1)
	go func() {
		done <- runOptions(ctx, options{
			socket:      socket,
			root:        root,
			idleTimeout: 300 * time.Millisecond,
			uid:         1000,
			euid:        1000,
		})
	}()

	client := unixClient(socket)
	waitReady(t, client)

	// HTTP Range download returns 206 Partial Content with security headers and exact bytes.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://filed/files/download?path=clip.bin", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=5-11")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusPartialContent || string(body) != "56789ab" {
		t.Fatalf("Range response = %d %q, want 206 %q", res.StatusCode, body, "56789ab")
	}
	if res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", res.Header.Get("X-Content-Type-Options"))
	}
	if !strings.Contains(res.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Errorf("CSP = %q, want sandbox", res.Header.Get("Content-Security-Policy"))
	}
	if !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") {
		t.Errorf("Content-Disposition = %q, want attachment", res.Header.Get("Content-Disposition"))
	}

	// Symlink escape returns 403 Forbidden (not 500), and listing a regular file returns 400.
	escReq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://filed/files/download?path=escape.html", nil)
	escRes, err := client.Do(escReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = escRes.Body.Close()
	if escRes.StatusCode != http.StatusForbidden {
		t.Fatalf("symlink escape status = %d, want 403", escRes.StatusCode)
	}

	listFileReq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://filed/files/list?path=clip.bin", nil)
	listFileRes, err := client.Do(listFileReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = listFileRes.Body.Close()
	if listFileRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("list regular file status = %d, want 400", listFileRes.StatusCode)
	}

	// Trailing JSON tokens must be rejected with 400.
	trailReq, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://filed/files/mkdir",
		strings.NewReader(`{"path":"ok"}{"extra":1}`))
	trailRes, err := client.Do(trailReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = trailRes.Body.Close()
	if trailRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("trailing JSON status = %d, want 400", trailRes.StatusCode)
	}

	// Move onto an existing file returns 409 Conflict without overwriting.
	if err := os.WriteFile(filepath.Join(root, "taken.bin"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	moveReq, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://filed/files/move",
		strings.NewReader(`{"from":"clip.bin","to":"taken.bin"}`))
	moveRes, err := client.Do(moveReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = moveRes.Body.Close()
	if moveRes.StatusCode != http.StatusConflict {
		t.Fatalf("conflict move status = %d, want 409", moveRes.StatusCode)
	}

	// Trash and restore round-trip.
	trashReq, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://filed/files/trash",
		strings.NewReader(`{"path":"clip.bin"}`))
	trashRes, err := client.Do(trashReq)
	if err != nil {
		t.Fatal(err)
	}
	var trashed struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(trashRes.Body).Decode(&trashed); err != nil {
		t.Fatal(err)
	}
	_ = trashRes.Body.Close()
	if trashRes.StatusCode != http.StatusOK || trashed.ID == "" {
		t.Fatalf("trash status=%d id=%q", trashRes.StatusCode, trashed.ID)
	}

	restoreReq, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://filed/files/trash/"+trashed.ID+"/restore", nil)
	restoreRes, err := client.Do(restoreReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = restoreRes.Body.Close()
	if restoreRes.StatusCode != http.StatusOK {
		t.Fatalf("restore status=%d, want 200", restoreRes.StatusCode)
	}

	// Idle timer stops the worker cleanly without calling stop().
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("idle exit error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("acasa-filed did not exit after idle timeout")
	}
}
