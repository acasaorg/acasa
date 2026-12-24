package main

import (
	"context"
	"io"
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
	for _, args := range [][]string{nil, {"unknown"}, {"admin"}, {"admin", "other"}, {"admin", "reset", "extra"}} {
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
	if !strings.Contains(out.String(), "Setup code: "+wantCode) {
		t.Errorf("stdout missing setup code: %q", out.String())
	}
	if !strings.Contains(errOut.String(), "audit log") {
		t.Errorf("stderr should warn when audit_incomplete is true: %q", errOut.String())
	}
}

func TestAdminResetPermissionDeniedAndMissingSocket(t *testing.T) {
	// Missing socket fails cleanly with exit 1.
	var errOut strings.Builder
	missing := filepath.Join(t.TempDir(), "missing.sock")
	if code := run(t.Context(), []string{"admin", "reset", "--host-socket", missing}, io.Discard, &errOut); code != 1 {
		t.Fatalf("missing socket code = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "not running") {
		t.Errorf("unexpected error for missing socket: %q", errOut.String())
	}

	// End-to-end against a real hostd over a real Unix socket (in test/dev mode,
	// hostd accepts resets from its own UID; in production it runs as UID 0).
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
	if code != 0 || !strings.Contains(out.String(), "Setup code: ") {
		t.Fatalf("real hostd reset: code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}

	// PermissionDenied from server prints root guidance even when tests run as root.
	deniedSocket := startFakeResetServer(t, &fakeResetHost{
		err: status.Error(codes.PermissionDenied, "only root may reset"),
	})
	errOut.Reset()
	if code := run(t.Context(), []string{"admin", "reset", "--host-socket", deniedSocket}, io.Discard, &errOut); code != 1 || !strings.Contains(errOut.String(), "root") {
		t.Errorf("denied reset: code=%d stderr=%q", code, errOut.String())
	}
}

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
