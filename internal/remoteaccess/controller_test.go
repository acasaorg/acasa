package remoteaccess

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/live"
)

func openTestControllerDB(t *testing.T) *database.DB {
	t.Helper()
	d, err := database.Open(context.Background(), filepath.Join(t.TempDir(), "acasa.db"), db.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestControllerTailscaleAndHeadscaleLifecycle(t *testing.T) {
	ctx := context.Background()
	d := openTestControllerDB(t)
	hub := &live.Hub{}
	reader := hub.Read("admin-1", true)
	defer reader.Close()

	var provisionedURL, provisionedDomain string
	var provisionedHeadplane bool

	ctrl := NewController(ControllerOptions{
		DB:  d,
		Hub: hub,
		ProvisionControlPlane: func(_ context.Context, serverURL, baseDomain string, headplaneEnabled bool) error {
			provisionedURL = serverURL
			provisionedDomain = baseDomain
			provisionedHeadplane = headplaneEnabled
			return nil
		},
		HostTailscaledSockets: []string{},
	})
	defer func() { _ = ctrl.Close() }()

	// Initially not configured.
	snap, err := ctrl.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap.State != StateNotConfigured {
		t.Fatalf("initial state = %q, want %q", snap.State, StateNotConfigured)
	}

	// Tailscale interactive sign-in (no auth key) returns needs_admin + action URL.
	snap, err = ctrl.Connect(ctx, ConnectInput{
		Provider: ProviderTailscale,
		Hostname: "homelab",
	})
	if err != nil {
		t.Fatalf("tailscale interactive connect: %v", err)
	}
	if snap.State != StateNeedsAdmin || !strings.HasPrefix(snap.ActionURL, "https://") {
		t.Fatalf("expected needs_admin with https action_url, got %+v", snap)
	}

	// Tailscale with auth key connects immediately; auth key is never stored in SQLite.
	snap, err = ctrl.Connect(ctx, ConnectInput{
		Provider:      ProviderTailscale,
		Hostname:      "homelab",
		AuthKey:       "tskey-auth-secret-never-store",
		UseServices:   true,
		AdvertiseTags: []string{"tag:acasa"},
	})
	if err != nil {
		t.Fatalf("tailscale auth key connect: %v", err)
	}
	if snap.State != StateConnected || len(snap.Addresses) != 1 || snap.Addresses[0].URL != "https://homelab.tailnet.ts.net" {
		t.Fatalf("unexpected connected snapshot: %+v", snap)
	}

	// Headscale Control Plane mode provisions the managed stack and connects.
	snap, err = ctrl.Connect(ctx, ConnectInput{
		Provider:         ProviderHeadscale,
		HeadscaleRole:    HeadscaleRoleControlPlane,
		HeadplaneEnabled: true,
		ControlURL:       "https://hs.example.com/",
		BaseDomain:       "home.internal",
		Hostname:         "acasa-box",
	})
	if err != nil {
		t.Fatalf("headscale control plane connect: %v", err)
	}
	if snap.State != StateConnected {
		t.Fatalf("headscale state = %q, want connected", snap.State)
	}
	if provisionedURL != "https://hs.example.com" || provisionedDomain != "home.internal" || !provisionedHeadplane {
		t.Fatalf("unexpected control plane provision args: %q %q %v", provisionedURL, provisionedDomain, provisionedHeadplane)
	}

	// Reloading from SQLite preserves non-secret config.
	ctrl2 := NewController(ControllerOptions{DB: d, HostTailscaledSockets: []string{}})
	defer func() { _ = ctrl2.Close() }()
	reloaded, err := ctrl2.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Config.Provider != ProviderHeadscale || reloaded.Config.HeadscaleRole != HeadscaleRoleControlPlane || reloaded.Config.ControlURL != "https://hs.example.com" {
		t.Fatalf("reloaded config mismatch: %+v", reloaded.Config)
	}

	// Disconnect marks disabled and state disconnected.
	snap, err = ctrl.Disconnect(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if snap.State != StateDisconnected || snap.Config.Enabled {
		t.Fatalf("expected disconnected after Disconnect, got %+v", snap)
	}

	// Live SSE hub received remote_access events.
	events, _, err := reader.Next(ctx)
	if err != nil || len(events) == 0 {
		t.Fatalf("expected live remote_access event, got events=%v err=%v", events, err)
	}
}

func TestControllerValidation(t *testing.T) {
	ctx := context.Background()
	ctrl := NewController(ControllerOptions{HostTailscaledSockets: []string{}})
	defer func() { _ = ctrl.Close() }()

	cases := []struct {
		name string
		in   ConnectInput
		want *Error
	}{
		{"planned netbird", ConnectInput{Provider: ProviderNetBird}, ErrProviderPlanned},
		{"planned pangolin", ConnectInput{Provider: ProviderPangolin}, ErrProviderPlanned},
		{"unknown provider", ConnectInput{Provider: "unknown"}, ErrInvalidProvider},
		{"bad hostname", ConnectInput{Provider: ProviderTailscale, Hostname: "Bad Host!"}, ErrInvalidHostname},
		{"bad tag", ConnectInput{Provider: ProviderTailscale, AdvertiseTags: []string{"not-a-tag"}}, ErrInvalidTags},
		{"headscale http url", ConnectInput{Provider: ProviderHeadscale, ControlURL: "http://hs.example.com"}, ErrInvalidControlURL},
		{"headscale missing url", ConnectInput{Provider: ProviderHeadscale}, ErrInvalidControlURL},
		{"bad headscale role", ConnectInput{Provider: ProviderHeadscale, ControlURL: "https://hs.example.com", HeadscaleRole: "boss"}, ErrInvalidHeadscaleRole},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ctrl.Connect(ctx, tc.in)
			var got *Error
			if !errors.As(err, &got) || got.Code != tc.want.Code {
				t.Fatalf("got err=%v, want code=%q", err, tc.want.Code)
			}
		})
	}
}
