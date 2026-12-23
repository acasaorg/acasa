package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"
)

func TestAnswersHealthAndStops(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "hostd.sock")
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- run(ctx, socket, true, 1000) }()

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

	stop()
	if err := <-done; err != nil {
		t.Errorf("stop was not clean: %v", err)
	}
}

func TestRefusesToStart(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "hostd.sock")
	if err := run(t.Context(), socket, false, 1000); err == nil {
		t.Error("started without root and without --fake")
	}
	if err := run(t.Context(), "", true, 1000); err == nil {
		t.Error("started without a socket")
	}
}
