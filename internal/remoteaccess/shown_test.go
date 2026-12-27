package remoteaccess_test

import (
	"strings"
	"testing"

	ra "github.com/acasaorg/acasa/internal/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// A name isn't a permanent ID, also not one that is cut before it is shown.
func TestALongNameAsIDDoesntSignIn(t *testing.T) {
	p := newBarePlugin("wireguard")
	m := openPlugin(t, p, ra.Config{})
	publishTo(t, m, "photos", privateNetwork, overHTTP)
	name := strings.Repeat("Maria", 80)
	p.identify = func() *v1alpha1.IdentifyPeerResponse {
		return &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: name, DisplayName: name + " ", Realm: "home"}
	}
	if signsIn(visit(t, m, p, "photos")) {
		t.Error("signed in")
	}
}

func TestWhatAPluginSaysIsCutAndCleaned(t *testing.T) {
	p := newBarePlugin("wireguard")
	m := openPlugin(t, p, ra.Config{})
	publishTo(t, m, "photos", privateNetwork, overHTTP)
	p.identify = func() *v1alpha1.IdentifyPeerResponse {
		return &v1alpha1.IdentifyPeerResponse{
			Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY, DisplayName: "Ma\x1b[31mria\n\u202e" + strings.Repeat("A", 1<<20), Email: strings.Repeat("b", 1<<20),
		}
	}
	got := visit(t, m, p, "photos")
	if !strings.HasPrefix(got.DisplayName, "Ma[31mriaAAA") || len(got.DisplayName) > 1024 || len(got.Email) > 1024 {
		t.Errorf("name %.40q with %d bytes, address with %d", got.DisplayName, len(got.DisplayName), len(got.Email))
	}

	p.says(&v1alpha1.WatchStatusResponse{
		State: v1alpha1.State_STATE_NEEDS_ADMIN, ActionUrl: "javascript:alert(1)", ErrorCode: "Call <b>me</b>", Realm: "home",
		Publications: []*v1alpha1.Publication{
			{Id: "photos", State: ready, ActionUrl: "http://login.example/", Urls: []string{"javascript:alert(1)", "https://photos.example", "http://10.199.0.1", "tcp://10.199.0.1:22"}},
		},
	})
	eventually(t, "the new state", func() bool { return m.Status().State == v1alpha1.State_STATE_NEEDS_ADMIN })
	s := m.Status()
	if s.ActionURL != "" || s.ErrorCode != "unknown" {
		t.Errorf("link %q, code %q", s.ActionURL, s.ErrorCode)
	}
	if app := s.Publications[0]; app.ActionURL != "" || strings.Join(app.URLs, " ") != "https://photos.example http://10.199.0.1 tcp://10.199.0.1:22" {
		t.Errorf("link %q, addresses %q", app.ActionURL, app.URLs)
	}
	p.says(&v1alpha1.WatchStatusResponse{State: v1alpha1.State_STATE_NEEDS_ADMIN, ActionUrl: "https://login.example/a/1", ErrorCode: "sign_in"})
	eventually(t, "a good link", func() bool { return m.Status().ActionURL == "https://login.example/a/1" })
}
