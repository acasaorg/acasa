package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/api"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/doctor"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/notifications"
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

// The alerts work in the running program: it looks for problems, goes on sending
// what waited before the start, and deletes what is too old.
func TestAlertsInTheRunningProgram(t *testing.T) {
	got := make(chan string, 10)
	receiver := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var alert struct{ Code string }
		_ = json.NewDecoder(r.Body).Decode(&alert)
		got <- alert.Code
	}))
	defer receiver.Close()
	path := filepath.Join(t.TempDir(), "acasa.db")
	exec := func(want int, query string, args ...any) {
		t.Helper()
		d, err := database.Open(t.Context(), path, db.Migrations())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = d.Close() }()
		if err := d.Write(t.Context(), func(tx *sql.Tx) error {
			result, err := tx.ExecContext(t.Context(), query, args...)
			if err != nil {
				return err
			}
			if n, err := result.RowsAffected(); err != nil || int(n) != want {
				return fmt.Errorf("%d rows, want %d: %w", n, want, err)
			}
			return nil
		}); err != nil {
			t.Fatal(query, err)
		}
	}
	exec(1, "INSERT INTO notification_channels (id, kind, name, config, created_at, updated_at) VALUES ('c', 'webhook', 'x', ?, 1, 1)", `{"webhook":{"url":"`+receiver.URL+`"}}`)
	exec(1, "INSERT INTO alerts (id, severity, code, created_at) VALUES ('very old', 'info', 'very_old', 1)")
	exec(501, "WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < 500) INSERT INTO alerts (id, severity, code, created_at) SELECT 'n' || i, 'info', 'waited', ? FROM n", time.Now().UnixMilli())
	exec(1, "INSERT INTO waiting_deliveries (alert_id, channel_id, next_at) VALUES ('n7', 'c', 1)")

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	stopped := make(chan error, 1)
	go func() {
		stopped <- run(ctx, options{
			listen: "127.0.0.1:0", database: path, hostSocket: filepath.Join(t.TempDir(), "none.sock"),
			monitor: notifications.MonitorOptions{StartupDelay: time.Millisecond, RunDoctor: func(context.Context) doctor.Report {
				return doctor.Report{Checks: []doctor.Check{{Name: "storage", Status: doctor.StatusFail, Code: "mount_readonly"}}}
			}},
		})
	}()
	seen := map[string]bool{}
	for len(seen) < 2 {
		select {
		case code := <-got:
			seen[code] = true
		case <-time.After(10 * time.Second):
			t.Fatalf("only %v arrived", seen)
		}
	}
	if !seen["waited"] || !seen["disk_readonly"] {
		t.Error(seen)
	}
	stop()
	if err := <-stopped; err != nil {
		t.Error(err)
	}
	exec(0, "UPDATE alerts SET read_at = 1 WHERE id = 'very old'")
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

// The whole program with a small web server in place of an app.
func TestAnAppBehindTheRunningProgram(t *testing.T) {
	behind := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "photos") }))
	defer behind.Close()
	free, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := free.Addr().String()
	_ = free.Close()
	_, port, _ := net.SplitHostPort(address)

	dir := t.TempDir()
	file := filepath.Join(dir, "acasa.db")
	d, err := database.Open(t.Context(), file, db.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte("acasa_ana"))
	now := time.Now().UnixMilli()
	err = d.Write(t.Context(), func(tx *sql.Tx) error {
		for query, args := range map[string][]any{
			"INSERT INTO apps (id, port, target, open) VALUES ('photos', ?, ?, 1)":                                  {port, behind.Listener.Addr().String()},
			"INSERT INTO accounts (id, name, name_key, role, created_at) VALUES ('ana', 'Ana', 'ana', 'member', ?)": {now},
		} {
			if _, err := tx.ExecContext(t.Context(), query, args...); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(t.Context(), "INSERT INTO sessions (id, token_hash, account_id, client, created_at, last_used_at) VALUES ('s', ?, 'ana', '', ?, ?)", hash[:], now, now)
		if err == nil {
			_, err = tx.ExecContext(t.Context(), "INSERT INTO app_access (app_id, account_id) VALUES ('photos', 'ana')")
		}
		return err
	})
	if err := errors.Join(err, d.Close()); err != nil {
		t.Fatal(err)
	}

	ctx, stop := context.WithCancel(t.Context())
	ready, stopped := make(chan struct{}), make(chan error, 1)
	o := options{listen: "127.0.0.1:0", ready: func() { close(ready) }, database: file, hostSocket: filepath.Join(dir, "none.sock")}
	go func() { stopped <- run(ctx, o) }()
	defer func() {
		stop()
		if err := <-stopped; err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-ready:
	case err := <-stopped:
		stopped <- err
		t.Fatal("it stopped by itself")
	}
	open := func(cookie string) (int, string, string, []*http.Cookie) {
		for range 100 { // the port opens a moment after acasad is ready
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+address, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Accept", "text/html")
			req.Header.Set("Cookie", cookie)
			res, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
			if err != nil {
				time.Sleep(20 * time.Millisecond)
				continue
			}
			body, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			return res.StatusCode, string(body), res.Header.Get("Location"), res.Cookies()
		}
		t.Fatal("the port of the app never opened")
		return 0, "", "", nil
	}
	// First browser navigation clears storage and stamps the sealed account marker;
	// the reload carrying that marker reaches the app.
	status, body, _, cookies := open("acasa_session=acasa_ana")
	if status != 200 || !strings.Contains(body, "localStorage.clear()") || len(cookies) == 0 {
		t.Fatalf("first visit: %d %s cookies=%v", status, body, cookies)
	}
	marker := cookies[0].Name + "=" + cookies[0].Value
	if status, body, _, _ := open("acasa_session=acasa_ana; " + marker); status != 200 || body != "photos" {
		t.Error(status, body)
	}
	if status, _, to, _ := open(""); status != 303 || !strings.HasPrefix(to, "http://127.0.0.1:") || !strings.HasSuffix(to, "/?app=photos") {
		t.Error(status, to)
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

// backups is an acasa-hostd that only knows how the backups are doing.
type backups struct {
	hostdv1.HostServiceClient
	status *hostdv1.GetBackupStatusResponse
}

func (b backups) GetBackupStatus(context.Context, *hostdv1.GetBackupStatusRequest, ...grpc.CallOption) (*hostdv1.GetBackupStatusResponse, error) {
	return b.status, nil
}

func TestBackupStatus(t *testing.T) {
	for _, c := range []struct {
		status *hostdv1.GetBackupStatusResponse
		want   string
	}{
		{&hostdv1.GetBackupStatusResponse{}, "not_configured"},
		{&hostdv1.GetBackupStatusResponse{SetUp: true, Good: 3, LastGood: timestamppb.Now()}, "healthy"},
		{&hostdv1.GetBackupStatusResponse{SetUp: true, Late: true}, "warning"},
		{&hostdv1.GetBackupStatusResponse{SetUp: true, Late: true, Problem: "full"}, "failed"},
	} {
		got, err := backupStatus(backups{status: c.status})(t.Context())
		if err != nil || got.State != c.want || got.SnapshotCount != int(c.status.GetGood()) || (got.LastVerifiedAt != nil) != (c.status.GetLastGood() != nil) {
			t.Errorf("%v: %+v, %v", c.status, got, err)
		}
	}
}
