package remoteaccess_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	ra "github.com/acasaorg/acasa/internal/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// The socket decides who a plugin is, not the plugin.
func TestAPluginCantCallItselfAnotherProvider(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "wireguard.sock")
	p := newBarePlugin("tailscale")
	p.serve(t, socket)
	m, err := ra.Open(t.Context(), ra.Config{SocketPath: socket, Provider: "wireguard"})
	if !errors.Is(err, ra.ErrWrongProvider) {
		t.Errorf("got %v, want ErrWrongProvider", err)
	}
	if m != nil {
		_ = m.Close()
	}
	if _, times := p.gotTokens(); times != 0 {
		t.Error("it got a gateway token")
	}
	for _, name := range []string{"", "password", "Tailscale"} {
		if m, err := ra.Open(t.Context(), ra.Config{SocketPath: socket, Provider: name}); err == nil {
			_ = m.Close()
			t.Errorf("opened with the name %q", name)
		}
	}
}

func TestAnotherPluginCantTakeOverAfterARestart(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "plugin.sock")
	good := newBarePlugin("wireguard")
	stop := good.serve(t, socket)
	m := openPlugin(t, good, ra.Config{SocketPath: socket, ReconnectDelay: 5 * time.Millisecond})
	stop()
	eventually(t, "the end of the connection", func() bool { return !m.Status().Connected })

	bad := newBarePlugin("tailscale")
	asked := make(chan struct{}, 64)
	bad.capabilities = func(context.Context) {
		select {
		case asked <- struct{}{}:
		default:
		}
	}
	bad.serve(t, socket)
	<-asked
	<-asked // the first try is over
	if _, times := bad.gotTokens(); times != 0 || m.Status().Connected {
		t.Error("the other plugin was accepted")
	}
}

func TestAReconnectedPluginStartsWithoutTrust(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "plugin.sock")
	first := newBarePlugin("wireguard")
	stop := first.serve(t, socket)
	m := openPlugin(t, first, ra.Config{SocketPath: socket, ReconnectDelay: 5 * time.Millisecond})
	publishTo(t, m, "photos", privateNetwork, overHTTP)
	if !signsIn(visit(t, m, first, "photos")) {
		t.Fatal("Maria can't sign in at all")
	}
	stop()
	second := newBarePlugin("wireguard")
	eventually(t, "the end of the connection", func() bool { return !m.Status().Connected })
	second.serve(t, socket)
	eventually(t, "the new connection", func() bool { return m.Status().State == ready })
	if signsIn(visit(t, m, second, "photos")) {
		t.Error("an app that wasn't published again still signs people in")
	}
}

func TestAnAnswerFromBeforeItWentOffDoesntCount(t *testing.T) {
	p := newBarePlugin("wireguard")
	m := openPlugin(t, p, ra.Config{})
	publishTo(t, m, "photos", privateNetwork, overHTTP)
	answer := p.identify
	p.identify = func() *v1alpha1.IdentifyPeerResponse {
		p.says(&v1alpha1.WatchStatusResponse{State: v1alpha1.State_STATE_OFF, Realm: "home"})
		eventually(t, "the new state", func() bool { return m.Status().State == v1alpha1.State_STATE_OFF })
		return answer()
	}
	if signsIn(visit(t, m, p, "photos")) {
		t.Error("signed in although the provider went off meanwhile")
	}
}

func TestAnAnswerFromBeforeItWasReadyDoesntCount(t *testing.T) {
	p := newBarePlugin("wireguard")
	p.now.State = v1alpha1.State_STATE_WORKING
	m := openPlugin(t, p, ra.Config{})
	publishTo(t, m, "photos", privateNetwork, overHTTP)
	answer := p.identify
	p.identify = func() *v1alpha1.IdentifyPeerResponse {
		p.says(&v1alpha1.WatchStatusResponse{State: ready, Realm: "home"})
		eventually(t, "the new state", func() bool { return m.Status().State == ready })
		return answer()
	}
	if signsIn(visit(t, m, p, "photos")) {
		t.Error("signed in")
	}
}

// Some of the visitors may already come from the internet.
func TestAFailedChangeCountsAsTheStricterOne(t *testing.T) {
	for name, spec := range map[string]ra.PublishSpec{
		"to the internet": {ID: "photos", Audience: internet, Protocol: overHTTP},
		"to TCP":          {ID: "photos", Audience: privateNetwork, Protocol: overTCP},
	} {
		t.Run(name, func(t *testing.T) {
			p := newBarePlugin("wireguard")
			m := openPlugin(t, p, ra.Config{})
			publishTo(t, m, "photos", privateNetwork, overHTTP)
			p.publish = func(context.Context, *v1alpha1.PublishRequest) error {
				return status.Error(codes.Unavailable, "no answer")
			}
			if m.Publish(t.Context(), spec) == nil {
				t.Error("Publish reported success")
			}
			if signsIn(visit(t, m, p, "photos")) {
				t.Error("signed in")
			}
		})
	}
}

func TestOnlyAReadyPrivateHTTPAppSignsIn(t *testing.T) {
	p := newBarePlugin("wireguard")
	m := openPlugin(t, p, ra.Config{})
	publishTo(t, m, "photos", privateNetwork, overHTTP)
	publishTo(t, m, "blog", internet, overHTTP)
	publishTo(t, m, "ssh", privateNetwork, overTCP)
	for id, want := range map[string]bool{"photos": true, "blog": false, "ssh": false, "unknown": false} {
		if got := signsIn(visit(t, m, p, id)); got != want {
			t.Errorf("%s signs in: %v, want %v", id, got, want)
		}
	}
	for name, now := range map[string]*v1alpha1.WatchStatusResponse{
		"working": {State: v1alpha1.State_STATE_WORKING, Realm: "home"}, "another realm": {State: ready, Realm: "other"}, "no realm": {State: ready},
	} {
		p.says(now)
		eventually(t, name, func() bool { s := m.Status(); return s.State == now.GetState() && s.Realm == now.GetRealm() })
		if signsIn(visit(t, m, p, "photos")) {
			t.Errorf("%s: still signs in", name)
		}
	}
}

func TestAChangeDuringTheQuestionCounts(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *ra.Manager){
		"to the internet and back": func(t *testing.T, m *ra.Manager) {
			t.Helper()
			publishTo(t, m, "photos", internet, overHTTP)
			publishTo(t, m, "photos", privateNetwork, overHTTP)
		},
		"to TCP":      func(t *testing.T, m *ra.Manager) { t.Helper(); publishTo(t, m, "photos", privateNetwork, overTCP) },
		"unpublished": func(t *testing.T, m *ra.Manager) { t.Helper(); _ = m.Unpublish(t.Context(), "photos") },
		"signed out":  func(t *testing.T, m *ra.Manager) { t.Helper(); _ = m.Disconnect(t.Context()) },
	} {
		t.Run(name, func(t *testing.T) {
			p := newBarePlugin("wireguard")
			m := openPlugin(t, p, ra.Config{})
			publishTo(t, m, "photos", privateNetwork, overHTTP)
			answer := p.identify
			p.identify = func() *v1alpha1.IdentifyPeerResponse { change(t, m); return answer() }
			if signsIn(visit(t, m, p, "photos")) {
				t.Error("signed in")
			}
		})
	}
}
