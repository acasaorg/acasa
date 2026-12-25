package main

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/hostd"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/release"
	"github.com/acasaorg/acasa/internal/service"
)

func TestAdminResetCLIUsage(t *testing.T) {
	if code := run(t.Context(), []string{"admin", "reset", "--help"}, io.Discard, io.Discard); code != 0 {
		t.Errorf("--help: code %d, want 0", code)
	}
	for _, args := range [][]string{
		{"admin"},
		{"admin", "other"},
		{"admin", "reset", "extra"},
		{"admin", "reset", "--unknown-flag"},
		{"admin", "reset", "--host-socket", ""},
	} {
		if code := run(t.Context(), args, io.Discard, io.Discard); code != 2 {
			t.Errorf("args %v: code %d, want 2", args, code)
		}
	}
}

func TestAdminResetSuccessAndAuditIncomplete(t *testing.T) {
	wantCode := strings.Join([]string{"K7QF", "2MXP", "9TRD"}, "-")
	socket := startFakeResetServer(t, &fakeResetHost{
		resp: &hostdv1.ResetAdminsResponse{
			SetupCode:       wantCode,
			AuditIncomplete: true,
		},
	})

	var out, errOut strings.Builder
	code := run(t.Context(), []string{"admin", "reset", "--host-socket", socket}, &out, &errOut)
	if code != 0 {
		t.Fatalf("code = %d, want 0; stderr = %q", code, errOut.String())
	}
	if strings.Count(out.String(), wantCode) != 1 {
		t.Errorf("stdout should print setup code once: %q", out.String())
	}
	if strings.Contains(errOut.String(), wantCode) {
		t.Errorf("stderr must never contain setup code: %q", errOut.String())
	}
	if !strings.Contains(errOut.String(), "audit log") {
		t.Errorf("stderr should warn when audit_incomplete is true: %q", errOut.String())
	}
}

// realHostd is acasa-hostd with one admin, on a real socket.
func realHostd(t *testing.T) (dir, socket string, client hostdv1.HostServiceClient) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "hostd")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	code, err := hostd.CreateSetupCode(dir)
	if err != nil {
		t.Fatal(err)
	}
	socket = filepath.Join(t.TempDir(), "hostd.sock")
	ln, err := service.ListenUnix(t.Context(), socket, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(hostd.ServerOptions()...)
	hostdv1.RegisterHostServiceServer(srv, hostd.New(dir, "1.0.0", nil, nil))
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient("unix:"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client = hostdv1.NewHostServiceClient(conn)
	claim(t, client, code, oldAdmin)
	return dir, socket, client
}

var oldAdmin, newAdmin = strings.Repeat("A", 26), strings.Repeat("B", 26)

func claim(t *testing.T, client hostdv1.HostServiceClient, code, account string) {
	t.Helper()
	if _, err := client.ClaimServer(t.Context(), &hostdv1.ClaimServerRequest{SetupCode: code, AccountId: account, Password: rand.Text()}); err != nil {
		t.Fatalf("the code doesn't claim the server: %v", err)
	}
}

func admins(t *testing.T, client hostdv1.HostServiceClient) (ids []string) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	watch, err := client.WatchAdmins(ctx, &hostdv1.WatchAdminsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	list, err := watch.Recv()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list.GetAdmins() {
		ids = append(ids, a.GetAccountId())
	}
	return ids
}

func TestAdminResetWithRealHostd(t *testing.T) {
	// broken makes something that the reset must not wait for. The text on stderr
	// has to name it.
	for name, c := range map[string]struct {
		broken func(dir string) error
		names  string
	}{
		"nothing": {},
		"journal of an update": {func(dir string) error {
			updater := filepath.Join(filepath.Dir(dir), "updater")
			return errors.Join(os.Mkdir(updater, 0o700), os.WriteFile(filepath.Join(updater, "journal.json"), []byte("{"), 0o600))
		}, "journal.json"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, socket, client := realHostd(t)
			if got := admins(t, client); !slices.Equal(got, []string{oldAdmin}) {
				t.Fatalf("before the reset: %v", got)
			}
			if c.broken != nil {
				if err := c.broken(dir); err != nil {
					t.Fatal(err)
				}
			}
			var out, errOut strings.Builder
			if code := run(t.Context(), []string{"admin", "reset", "--host-socket", socket}, &out, &errOut); code != 0 {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
			}
			if c.names == "" && errOut.String() != "" || !strings.Contains(errOut.String(), c.names) {
				t.Errorf("stderr=%q", errOut.String())
			}
			if got := admins(t, client); len(got) != 0 {
				t.Errorf("after the reset: %v", got)
			}
			_, rest, _ := strings.Cut(out.String(), "Setup code: ")
			code, _, _ := strings.Cut(rest, "\n")
			claim(t, client, code, newAdmin)
			if got := admins(t, client); !slices.Equal(got, []string{newAdmin}) {
				t.Errorf("after the claim: %v", got)
			}
		})
	}
}

// The old version could come back with its admins, so the reset has to wait.
func TestAdminResetDuringAnUpdate(t *testing.T) {
	dir, socket, client := realHostd(t)
	updater := filepath.Join(filepath.Dir(dir), "updater")
	if err := os.Mkdir(updater, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := (release.Journal{ID: "x", From: "v1.0.0", To: "v1.1.0", Step: release.Switch}).Save(updater); err != nil {
		t.Fatal(err)
	}
	var out, errOut strings.Builder
	if code := run(t.Context(), []string{"admin", "reset", "--host-socket", socket}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "being updated") || out.String() != "" {
		t.Errorf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
	if got := admins(t, client); !slices.Equal(got, []string{oldAdmin}) {
		t.Errorf("the admins changed: %v", got)
	}
}

func TestAdminResetErrors(t *testing.T) {
	// Missing socket fails cleanly with exit 1.
	var errOut strings.Builder
	missing := filepath.Join(t.TempDir(), "missing.sock")
	if code := run(t.Context(), []string{"admin", "reset", "--host-socket", missing}, io.Discard, &errOut); code != 1 || !strings.Contains(errOut.String(), "not running") {
		t.Fatalf("missing socket: code=%d stderr=%q", code, errOut.String())
	}

	// Non-socket file fails clearly.
	regular := filepath.Join(t.TempDir(), "not-a-socket")
	if err := os.WriteFile(regular, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	errOut.Reset()
	if code := run(t.Context(), []string{"admin", "reset", "--host-socket", regular}, io.Discard, &errOut); code != 1 || !strings.Contains(errOut.String(), "not a Unix socket") {
		t.Errorf("regular file: code=%d stderr=%q", code, errOut.String())
	}

	// Stale socket (ECONNREFUSED) reports hostd not running without raw gRPC text.
	stale := filepath.Join(t.TempDir(), "stale.sock")
	var lc net.ListenConfig
	staleLn, err := lc.Listen(t.Context(), "unix", stale)
	if err != nil {
		t.Fatal(err)
	}
	staleLn.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = staleLn.Close()
	errOut.Reset()
	if code := run(t.Context(), []string{"admin", "reset", "--host-socket", stale}, io.Discard, &errOut); code != 1 || !strings.Contains(errOut.String(), "not running") {
		t.Errorf("stale socket: code=%d stderr=%q", code, errOut.String())
	}

	// Permission denied on connect() gives sudo guidance (when non-root).
	if os.Geteuid() != 0 {
		noPerm := startFakeResetServer(t, &fakeResetHost{resp: &hostdv1.ResetAdminsResponse{SetupCode: "x"}})
		if err := os.Chmod(noPerm, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(noPerm, 0o600) })
		errOut.Reset()
		if code := run(t.Context(), []string{"admin", "reset", "--host-socket", noPerm}, io.Discard, &errOut); code != 1 || !strings.Contains(errOut.String(), "sudo acasa admin reset") {
			t.Errorf("connect EACCES: code=%d stderr=%q", code, errOut.String())
		}
	}

	// PermissionDenied, DeadlineExceeded, empty setup_code, and stdout write errors.
	for _, tc := range []struct {
		name    string
		host    *fakeResetHost
		stdout  io.Writer
		wantSub string
	}{
		{
			name:    "permission denied",
			host:    &fakeResetHost{err: status.Error(codes.PermissionDenied, "only root may reset")},
			stdout:  io.Discard,
			wantSub: "sudo acasa admin reset",
		},
		{
			name:    "deadline exceeded",
			host:    &fakeResetHost{err: status.Error(codes.DeadlineExceeded, "context deadline exceeded")},
			stdout:  io.Discard,
			wantSub: "may still have completed",
		},
		{
			name:    "empty setup code",
			host:    &fakeResetHost{resp: &hostdv1.ResetAdminsResponse{}},
			stdout:  io.Discard,
			wantSub: "without returning a setup code",
		},
		{
			name:    "stdout write error",
			host:    &fakeResetHost{resp: &hostdv1.ResetAdminsResponse{SetupCode: strings.Join([]string{"K7QF", "2MXP", "9TRD"}, "-")}},
			stdout:  failingWriter{},
			wantSub: "could not be written",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := startFakeResetServer(t, tc.host)
			var e strings.Builder
			if c := run(t.Context(), []string{"admin", "reset", "--host-socket", s}, tc.stdout, &e); c != 1 || !strings.Contains(e.String(), tc.wantSub) {
				t.Errorf("%s: code=%d stderr=%q, want substring %q", tc.name, c, e.String(), tc.wantSub)
			}
		})
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

type fakeResetHost struct {
	hostdv1.UnimplementedHostServiceServer
	resp *hostdv1.ResetAdminsResponse
	err  error
}

func (f *fakeResetHost) ResetAdmins(context.Context, *hostdv1.ResetAdminsRequest) (*hostdv1.ResetAdminsResponse, error) {
	return f.resp, f.err
}

func startFakeResetServer(t *testing.T, svc hostdv1.HostServiceServer) string {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "fake.sock")
	ln, err := service.ListenUnix(t.Context(), socket, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	hostdv1.RegisterHostServiceServer(srv, svc)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)
	return socket
}
