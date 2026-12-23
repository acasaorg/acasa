package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"

	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

func TestAnswersHealthAndStops(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "hostd.sock")
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, options{socket: socket, state: filepath.Join(t.TempDir(), "state"), audit: filepath.Join(t.TempDir(), "audit"), fake: true, uid: 1000})
	}()

	conn, err := grpc.NewClient("unix://"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	callCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	res, err := grpc_health_v1.NewHealthClient(conn).Check(callCtx, &grpc_health_v1.HealthCheckRequest{}, grpc.WaitForReady(true))
	if err != nil {
		t.Fatal(err)
	}
	if res.GetStatus() != grpc_health_v1.HealthCheckResponse_SERVING {
		t.Errorf("status %v", res.GetStatus())
	}

	status, err := hostdv1.NewHostServiceClient(conn).GetStatus(callCtx, &hostdv1.GetStatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if status.GetSetupState() != hostdv1.SetupState_SETUP_STATE_WAITING {
		t.Errorf("a new fake server is %v", status.GetSetupState())
	}

	stop()
	if err := <-done; err != nil {
		t.Errorf("stop was not clean: %v", err)
	}
}

func TestRefusesToStart(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "hostd.sock")
	state := t.TempDir()
	if err := run(t.Context(), options{socket: socket, state: state, audit: state, uid: 1000}); err == nil {
		t.Error("started without root and without --fake")
	}
	if err := run(t.Context(), options{state: state, audit: state, fake: true}); err == nil {
		t.Error("started without a socket")
	}
	if err := run(t.Context(), options{socket: socket, audit: state, fake: true}); err == nil {
		t.Error("started without a folder")
	}
}
