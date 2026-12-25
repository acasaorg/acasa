package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAnswersHealthAndStops(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "filed.sock")
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- run(ctx, socket, t.TempDir(), os.Geteuid()) }()

	var d net.Dialer
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.DialContext(ctx, "unix", socket)
		},
	}}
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
		t.Errorf("status %d", res.StatusCode)
	}
	// Whoever reaches it acts as this person. Their group can have other members.
	if info, err := os.Stat(socket); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the socket: %v, %v", info.Mode(), err)
	}

	stop()
	if err := <-done; err != nil {
		t.Errorf("stop was not clean: %v", err)
	}
}

func TestRefusesRoot(t *testing.T) {
	if err := run(t.Context(), filepath.Join(t.TempDir(), "filed.sock"), t.TempDir(), 0); err == nil {
		t.Error("started as root")
	}
}
