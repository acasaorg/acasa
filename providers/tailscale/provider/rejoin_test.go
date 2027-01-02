package provider

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"tailscale.com/tstest/integration/testcontrol"

	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

const aKey = "key-of-a-network"

func approved(t *testing.T, folder, server, id, key string) *Provider {
	t.Helper()
	backend, err := NewTSNetBackend(TSNetConfig{
		Mode: ModeTailscale, StateDir: folder, Approval: id, AllowLoopbackHTTP: true, AllowInsecureTestHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	approval := &Approval{ID: id, Server: server, Name: "acasa"}
	if key != "" {
		approval.KeySum = sumOf(key)
	}
	p, err := New(Config{
		Mode: ModeTailscale, Backend: backend, HostTailscaledSockets: []string{}, Approval: approval,
		TestControlURL: server, AllowLoopbackHTTP: true, AllowInsecureTestHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

func join(t *testing.T, p *Provider, key string) error {
	t.Helper()
	settings := `{"hostname":"acasa"}`
	if key != "" {
		settings = `{"hostname":"acasa","auth_key":"` + key + `"}`
	}
	_, err := p.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: settings})
	return err
}

func seen(t *testing.T, p *Provider, what string, match func(*v1alpha1.WatchStatusResponse) bool) *v1alpha1.WatchStatusResponse {
	t.Helper()
	return waitWatchCondition(t, func(ctx context.Context, send func(*v1alpha1.WatchStatusResponse) error) error {
		return p.WatchStatus(ctx, &v1alpha1.WatchStatusRequest{}, send)
	}, what, match)
}

func ready(r *v1alpha1.WatchStatusResponse) bool { return r.GetState() == v1alpha1.State_STATE_READY }

func TestAnotherApprovalLeadsToItsOwnNetwork(t *testing.T) {
	first := startTestControl(t, func(s *testcontrol.Server) { s.RequireAuth = true })
	folder := filepath.Join(t.TempDir(), "state")
	link := func(r *v1alpha1.WatchStatusResponse) bool {
		return ready(r) || r.GetState() == v1alpha1.State_STATE_FAILED || r.GetActionUrl() != ""
	}
	p := approved(t, folder, first.baseURL, "1", "")
	if err := join(t, p, ""); err != nil {
		t.Fatal(err)
	}
	if r := seen(t, p, "a page to sign in", link); !first.ctrl.CompleteAuth(r.GetActionUrl()) {
		t.Fatal("nobody can sign in at", r.GetActionUrl())
	}
	seen(t, p, "the first network", ready)
	_ = p.Close()

	p = approved(t, folder, first.baseURL, "1", "")
	if err := join(t, p, ""); err != nil {
		t.Fatal(err)
	}
	if r := seen(t, p, "the same network", link); !ready(r) {
		t.Error("somebody has to sign in again after a start:", r)
	}
	_ = p.Close()

	// An admin turns it on again. The server doesn't just go back.
	p = approved(t, folder, first.baseURL, "2", "")
	if err := join(t, p, ""); err != nil {
		t.Fatal(err)
	}
	if r := seen(t, p, "a page to sign in again", link); ready(r) {
		t.Error("the server is in its old network again")
	}
	_ = p.Close()

	second := startTestControl(t, func(s *testcontrol.Server) { s.RequireAuthKey = aKey })
	p = approved(t, folder, second.baseURL, "3", aKey)
	if err := join(t, p, ""); status.Code(err) != codes.PermissionDenied {
		t.Errorf("without its key: %v", err)
	}
	if err := join(t, p, aKey); err != nil {
		t.Fatal(err)
	}
	seen(t, p, "the second network", ready)
	if n := len(second.ctrl.AllNodes()); n != 1 {
		t.Errorf("the second network has %d devices", n)
	}
}

func TestANodeThatIsOutSaysSo(t *testing.T) {
	env := startTestControl(t, nil)
	p := approved(t, filepath.Join(t.TempDir(), "state"), env.baseURL, "1", "")
	if err := join(t, p, ""); err != nil {
		t.Fatal(err)
	}
	seen(t, p, "the network", ready)
	if _, err := p.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "acasa", Name: "acasa", Target: startGatewayUnix(t, nil),
		Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}
	env.ctrl.SetExpireAllNodes(true)
	seen(t, p, "its end", func(r *v1alpha1.WatchStatusResponse) bool {
		return r.GetState() == v1alpha1.State_STATE_NEEDS_ADMIN
	})
	env.ctrl.SetExpireAllNodes(false)
	seen(t, p, "its return", func(r *v1alpha1.WatchStatusResponse) bool {
		return ready(r) && len(r.GetPublications()) == 1 && len(r.GetPublications()[0].GetUrls()) == 1 &&
			strings.HasPrefix(r.GetPublications()[0].GetUrls()[0], "http")
	})
}
