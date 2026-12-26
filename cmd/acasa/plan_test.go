package main

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/acasaorg/acasa/internal/hostd"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/service"
)

func TestPlanShowCLIUsage(t *testing.T) {
	if code := run(t.Context(), []string{"plan", "show", "--help"}, io.Discard, io.Discard); code != 0 {
		t.Errorf("--help: code %d, want 0", code)
	}
	for _, args := range [][]string{
		{"plan"},
		{"plan", "other"},
		{"plan", "show"},
		{"plan", "show", ""},
		{"plan", "show", "a", "b"},
		{"plan", "show", "--unknown-flag", "PLANID"},
		{"plan", "show", "--host-socket", "", "PLANID"},
	} {
		if code := run(t.Context(), args, io.Discard, io.Discard); code != 2 {
			t.Errorf("args %v: code %d, want 2", args, code)
		}
	}
}

func TestPlanShowFormattingAndErrors(t *testing.T) {
	expires := time.Date(2026, 12, 25, 21, 30, 0, 0, time.UTC)
	socket := startFakePlanServer(t, &fakePlanHost{
		resp: &hostdv1.GetPlanResponse{
			PlanId:    "ABCDEFGHIJKLMNOPQRSTUVWXYZ",
			Action:    "update-acasa",
			Details:   map[string]string{"version": "v1.2.3\x1b[31m\u202e"},
			ExpiresAt: timestamppb.New(expires),
		},
	})

	var out, errOut strings.Builder
	code := run(t.Context(), []string{"plan", "show", "--host-socket", socket, "ABCDEFGHIJKLMNOPQRSTUVWXYZ"}, &out, &errOut)
	if code != 0 || errOut.Len() != 0 {
		t.Fatalf("text mode: code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "Action:  update-acasa") || !strings.Contains(out.String(), "version: v1.2.3[31m") {
		t.Errorf("unexpected text output: %q", out.String())
	}
	if strings.Contains(out.String(), "\x1b") || strings.Contains(out.String(), "\u202e") {
		t.Errorf("terminal control or bidi runes were not stripped: %q", out.String())
	}

	out.Reset()
	code = run(t.Context(), []string{"plan", "show", "--host-socket", socket, "--json", "ABCDEFGHIJKLMNOPQRSTUVWXYZ"}, &out, &errOut)
	if code != 0 || errOut.Len() != 0 {
		t.Fatalf("json mode: code=%d stderr=%q", code, errOut.String())
	}
	var parsed planView
	if err := json.Unmarshal([]byte(out.String()), &parsed); err != nil {
		t.Fatalf("decode json: %v (%s)", err, out.String())
	}
	if parsed.PlanID != "ABCDEFGHIJKLMNOPQRSTUVWXYZ" || parsed.Action != "update-acasa" || !parsed.ExpiresAt.Equal(expires) {
		t.Errorf("unexpected json view: %+v", parsed)
	}

	for _, tc := range []struct {
		name    string
		err     error
		wantSub string
	}{
		{name: "permission denied", err: status.Error(codes.PermissionDenied, "not root"), wantSub: "sudo acasa plan show"},
		{name: "not found", err: status.Error(codes.NotFound, "plan gone"), wantSub: "does not exist or has expired"},
		{name: "deadline exceeded", err: status.Error(codes.DeadlineExceeded, "slow"), wantSub: "did not answer in time"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := startFakePlanServer(t, &fakePlanHost{err: tc.err})
			var e strings.Builder
			if c := run(t.Context(), []string{"plan", "show", "--host-socket", s, "ABCDEFGHIJKLMNOPQRSTUVWXYZ"}, io.Discard, &e); c != 1 || !strings.Contains(e.String(), tc.wantSub) {
				t.Errorf("%s: code=%d stderr=%q, want substring %q", tc.name, c, e.String(), tc.wantSub)
			}
		})
	}
}

func TestPlanShowEndToEndAgainstRealHostd(t *testing.T) {
	dir := t.TempDir()
	setupCode, err := hostd.CreateSetupCode(dir)
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "hostd.sock")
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
	client := hostdv1.NewHostServiceClient(conn)

	const (
		ownerID  = "AAAAAAAAAAAAAAAAAAAAAAAAAA"
		targetID = "BBBBBBBBBBBBBBBBBBBBBBBBBB"
	)
	ownerPass := "quiet-lantern-seven-fields"
	targetPass := "copper-valley-nine-bridges"

	if _, err := client.ClaimServer(t.Context(), &hostdv1.ClaimServerRequest{
		SetupCode: setupCode,
		AccountId: ownerID,
		Password:  ownerPass,
	}); err != nil {
		t.Fatal(err)
	}
	made, err := client.MakePlan(t.Context(), &hostdv1.MakePlanRequest{
		Action: &hostdv1.MakePlanRequest_AddAdmin{
			AddAdmin: &hostdv1.AddAdmin{AccountId: targetID, Password: targetPass},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	var out, errOut strings.Builder
	code := run(t.Context(), []string{"plan", "show", "--host-socket", socket, made.GetPlanId()}, &out, &errOut)
	if code != 0 || errOut.Len() != 0 {
		t.Fatalf("plan show: code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "Action:  add-admin") || !strings.Contains(out.String(), "account: "+targetID) {
		t.Fatalf("expected action and target account, got:\n%s", out.String())
	}
	if strings.Contains(out.String(), targetPass) || strings.Contains(out.String(), ownerPass) || strings.Contains(out.String(), "argon2") {
		t.Fatalf("plan show leaked a secret:\n%s", out.String())
	}

	// Confirming the plan afterward still succeeds because showing did not consume it.
	if _, err := client.ConfirmPlan(t.Context(), &hostdv1.ConfirmPlanRequest{
		PlanId: made.GetPlanId(),
		Proof: &hostdv1.ConfirmPlanRequest_Password{
			Password: &hostdv1.PasswordProof{AccountId: ownerID, Password: ownerPass},
		},
	}); err != nil {
		t.Fatalf("ConfirmPlan after plan show failed: %v", err)
	}
}

type fakePlanHost struct {
	hostdv1.UnimplementedHostServiceServer
	resp *hostdv1.GetPlanResponse
	err  error
}

func (f *fakePlanHost) GetPlan(context.Context, *hostdv1.GetPlanRequest) (*hostdv1.GetPlanResponse, error) {
	return f.resp, f.err
}

func startFakePlanServer(t *testing.T, impl hostdv1.HostServiceServer) string {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "hostd.sock")
	ln, err := service.ListenUnix(t.Context(), socket, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	hostdv1.RegisterHostServiceServer(srv, impl)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)
	return socket
}
