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
	text := `{"server":"https://net.example.org","name":"home","key_sha256":"2c70e12b7a0646f92279f427c7b38e7334d8e5389cff167a1dc30e73f826b683"}`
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
	for settings, want := range map[string]codes.Code{
		`{"control_url":"https://net.example.org","hostname":"home","auth_key":"key"}`:   codes.OK,
		`{"control_url":"https://net.example.org:443/","hostname":"home"}`:               codes.OK, // it has joined already
		`{"control_url":"https://net.example.org","hostname":"home","auth_key":"other"}`: codes.PermissionDenied,
		`{"control_url":"https://evil.example.org","hostname":"home","auth_key":"key"}`:  codes.PermissionDenied,
		`{"control_url":"https://net.example.org","hostname":"evil"}`:                    codes.PermissionDenied,
	} {
		if _, err := p.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: settings}); status.Code(err) != want {
			t.Errorf("%s: %v, want %s", settings, err, want)
		}
	}
}

func TestNoApprovalIsNoPermission(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approval")
	for _, text := range []string{"", "{}", `{"server":"https://net.example.org"}`} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadApproval(path); err == nil {
			t.Errorf("%q was accepted", text)
		}
	}
}
