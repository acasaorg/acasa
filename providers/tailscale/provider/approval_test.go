package provider

import (
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

func TestConnectsOnlyAsApproved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approval")
	// The sum of "key".
	text := `{"id":"1","server":"https://net.example.org","name":"home","key_sha256":"2c70e12b7a0646f92279f427c7b38e7334d8e5389cff167a1dc30e73f826b683"}`
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	approval, err := ReadApproval(path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(Config{Mode: ModeHeadscale, Backend: NewFakeBackend(ModeHeadscale), Approval: approval})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	for _, c := range []struct {
		settings string
		want     codes.Code
	}{
		// Otherwise it would show a page on which anybody can sign in.
		{`{"control_url":"https://net.example.org","hostname":"home"}`, codes.PermissionDenied},
		{`{"control_url":"https://net.example.org","hostname":"home","auth_key":"key"}`, codes.OK},
		{`{"control_url":"https://net.example.org:443/","hostname":"home"}`, codes.OK}, // it has joined already
		{`{"control_url":"https://net.example.org","hostname":"home","auth_key":"other"}`, codes.PermissionDenied},
		{`{"control_url":"https://evil.example.org","hostname":"home","auth_key":"key"}`, codes.PermissionDenied},
		{`{"control_url":"https://net.example.org","hostname":"evil"}`, codes.PermissionDenied},
	} {
		if _, err := p.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: c.settings}); status.Code(err) != c.want {
			t.Errorf("%s: %v, want %s", c.settings, err, c.want)
		}
		if c.want == codes.OK {
			waitStatusState(t, p, v1alpha1.State_STATE_READY)
		}
	}
}

func TestAnAppGetsNoNodeOfItsOwn(t *testing.T) {
	p, err := New(Config{Mode: ModeTailscale, Backend: NewFakeBackend(ModeTailscale), Approval: &Approval{ID: "1"}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	if _, err := p.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "app", Name: "app", SharedOutside: true,
		Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("an app can join another network: %v", err)
	}
}

func TestNoApprovalIsNoPermission(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approval")
	for _, text := range []string{"", "{}", `{"id":"1","server":"https://net.example.org"}`, `{"server":"https://net.example.org","name":"home"}`} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadApproval(path); err == nil {
			t.Errorf("%q was accepted", text)
		}
	}
}
