package hostd

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

func remote(provider, server, name, key string) *hostdv1.MakePlanRequest {
	return &hostdv1.MakePlanRequest{Action: &hostdv1.MakePlanRequest_SetRemoteAccess{
		SetRemoteAccess: &hostdv1.SetRemoteAccess{Provider: provider, Server: server, Name: name, Key: key},
	}}
}

var approvalID = regexp.MustCompile(`^{"id":"[A-Z2-7]{26}",`)

func (h *host) remoteFiles(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, p := range remoteProviders {
		if text, err := os.ReadFile(filepath.Join(h.dir, remoteDir, p)); err == nil {
			files[p] = approvalID.ReplaceAllString(strings.TrimSpace(string(text)), `{"id":"new",`)
		}
	}
	return files
}

func TestRemoteAccessNeedsAPassword(t *testing.T) {
	h := claimed(t)
	h.want("WRONG_PROOF", h.confirm(h.plan(remote("tailscale", "", "acasa", "tskey-secret")), withPassword(ana, "wrong")))
	if got := h.remoteFiles(t); len(got) != 0 {
		t.Errorf("it is on: %v", got)
	}

	h.want("", h.confirm(h.plan(remote("tailscale", "", "acasa", "tskey-secret")), withPassword(ana, anaPassword)))
	got := h.remoteFiles(t)
	if len(got) != 1 || !strings.Contains(got["tailscale"], `{"id":"new","server":"https://controlplane.tailscale.com","name":"acasa","key_sha256":"`) {
		t.Errorf("got %v", got)
	}
	if _, err := os.Stat(filepath.Join(h.dir, remoteAsk)); err != nil {
		t.Error("nobody tells systemd", err)
	}
	if all := strings.Join(h.log(), "\n") + got["tailscale"]; strings.Contains(all, "tskey") {
		t.Error("the key is written down", all)
	}

	// Another provider takes its place.
	h.want("", h.confirm(h.plan(remote("headscale", "https://Net.Example.org:443/", "home", "")), withPassword(ana, anaPassword)))
	if got := h.remoteFiles(t); len(got) != 1 || got["headscale"] != `{"id":"new","server":"https://net.example.org","name":"home"}` {
		t.Errorf("got %v", got)
	}

	h.want("", h.confirm(h.plan(remote("", "", "", "")), withPassword(ana, anaPassword)))
	if got := h.remoteFiles(t); len(got) != 0 {
		t.Errorf("it is still on: %v", got)
	}
}

func TestRemoteAccessThatNobodyCanApprove(t *testing.T) {
	h := claimed(t)
	for _, c := range []struct{ want, provider, server, name, key string }{
		{"UNKNOWN_PROVIDER", "../state", "", "acasa", ""},
		{"BAD_SERVER", "tailscale", "https://net.example.org", "acasa", ""},
		{"BAD_SERVER", "headscale", "", "acasa", ""},
		{"BAD_SERVER", "headscale", "http://net.example.org", "acasa", ""},
		{"BAD_SERVER", "headscale", "https://me@net.example.org", "acasa", ""},
		{"BAD_SERVER", "headscale", "https://net.example.org/path", "acasa", ""},
		{"BAD_NAME", "tailscale", "", "", ""},
		{"BAD_NAME", "tailscale", "", "a.b", ""},
		{"BAD_KEY", "tailscale", "", "acasa", " key"},
		{"BAD_KEY", "tailscale", "", "acasa", strings.Repeat("k", longestKey+1)},
	} {
		_, err := h.makePlan(remote(c.provider, c.server, c.name, c.key))
		h.want(c.want, err)
	}
}
