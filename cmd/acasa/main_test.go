package main

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/hostd"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/service"
)

func TestRun(t *testing.T) {
	var out strings.Builder
	if code := run(t.Context(), []string{"version"}, &out, io.Discard); code != 0 || !strings.HasPrefix(out.String(), "acasa ") {
		t.Errorf("version: code %d, output %q", code, out.String())
	}
	if code := run(t.Context(), []string{"admin", "reset", "--help"}, io.Discard, io.Discard); code != 0 {
		t.Errorf("--help: code %d, want 0", code)
	}
	for _, args := range [][]string{
		nil,
		{"unknown"},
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

func TestAdminResetErrorsAndRealHostd(t *testing.T) {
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
		t.Cleanup(func() { _ = os.Chmod(noPerm, 0o660) })
		errOut.Reset()
		if code := run(t.Context(), []string{"admin", "reset", "--host-socket", noPerm}, io.Discard, &errOut); code != 1 || !strings.Contains(errOut.String(), "sudo acasa admin reset") {
			t.Errorf("connect EACCES: code=%d stderr=%q", code, errOut.String())
		}
	}

	// End-to-end against a real hostd over a real Unix socket.
	dir := t.TempDir()
	if _, err := hostd.CreateSetupCode(dir); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "hostd.sock")
	ln, err := service.ListenUnix(t.Context(), socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(hostd.ServerOptions()...)
	hostdv1.RegisterHostServiceServer(srv, hostd.New(dir, "1.0.0"))
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)

	var out strings.Builder
	errOut.Reset()
	code := run(t.Context(), []string{"admin", "reset", "--host-socket", socket}, &out, &errOut)
	if code != 0 || errOut.String() != "" {
		t.Fatalf("real hostd reset: code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
	if _, rest, ok := strings.Cut(out.String(), "Setup code: "); !ok || len(strings.Fields(rest)) == 0 || len(strings.Fields(rest)[0]) < 10 {
		t.Fatalf("expected non-empty setup code in stdout: %q", out.String())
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
	ln, err := service.ListenUnix(t.Context(), socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	hostdv1.RegisterHostServiceServer(srv, svc)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)
	return socket
}
