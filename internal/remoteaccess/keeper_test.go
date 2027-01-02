package remoteaccess_test

import (
	"context"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ra "github.com/acasaorg/acasa/internal/remoteaccess"
	sdk "github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// network is a plugin that keeps what it is told, as the real ones do.
type network struct {
	*barePlugin
	mu      sync.Mutex
	targets map[string]string
}

func newNetwork(state v1alpha1.State) *network {
	n := &network{barePlugin: newBarePlugin("tailscale"), targets: map[string]string{}}
	n.now = &v1alpha1.WatchStatusResponse{State: state, Realm: "home"}
	n.publish = func(_ context.Context, req *v1alpha1.PublishRequest) error {
		n.mu.Lock()
		n.targets[req.GetId()] = req.GetTarget()
		n.mu.Unlock()
		n.tell(v1alpha1.State_STATE_READY)
		return nil
	}
	n.unpublish = func(_ context.Context, req *v1alpha1.UnpublishRequest) error {
		n.mu.Lock()
		delete(n.targets, req.GetId())
		n.mu.Unlock()
		n.tell(v1alpha1.State_STATE_READY)
		return nil
	}
	return n
}

func (n *network) ids() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Sorted(maps.Keys(n.targets))
}

func (n *network) target(id string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.targets[id]
}

func (n *network) tell(state v1alpha1.State) {
	status := &v1alpha1.WatchStatusResponse{State: state, Realm: "home"}
	for _, id := range n.ids() {
		url := "https://acasa.tailnet.ts.net"
		if id != ra.Home {
			url += ":8100"
		}
		status.Publications = append(status.Publications, &v1alpha1.Publication{Id: id, State: state, Urls: []string{url}})
	}
	n.says(status)
}

// visit is a request as the program of a provider sends it.
func (n *network) visit(t *testing.T, id, host, token string) (int, string) {
	t.Helper()
	target := n.target(id)
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", target)
	}}}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://x/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	req.Header.Set(sdk.HeaderGatewayToken, token)
	req.Header.Set(sdk.HeaderPeerRef, "1")
	req.Header.Set("X-Forwarded-For", "192.0.2.7")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	text, _ := io.ReadAll(res.Body)
	return res.StatusCode, strings.TrimSpace(string(text))
}

type home struct {
	*ra.Keeper
	t    *testing.T
	mu   sync.Mutex
	apps []string
	last ra.LiveRuntimeState
}

func newHomeWith(t *testing.T, sockets string, apps ...string) *home {
	t.Helper()
	h := &home{t: t, apps: apps}
	h.Keeper = ra.NewKeeper(ra.KeeperOptions{Sockets: sockets, Fronts: t.TempDir(), Ways: func(context.Context) ([]ra.Way, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		out := []ra.Way{{ID: ra.Home, Name: ra.Home, Serve: shows}}
		for _, app := range h.apps {
			out = append(out, ra.Way{ID: "app-" + app, Name: app, Port: 8100, Serve: shows})
		}
		return out, nil
	}})
	ra.Hurry(h.Keeper)
	t.Cleanup(func() { _ = h.Close() })
	return h
}

func shows(w http.ResponseWriter, r *http.Request, v ra.Visitor) {
	seen := "https"
	if r.TLS == nil {
		seen = "http"
	}
	_, _ = io.WriteString(w, strings.Join([]string{r.RemoteAddr, seen, v.Home, r.Header.Get("X-Forwarded-For") + r.Header.Get(sdk.HeaderGatewayToken)}, " "))
}

func (h *home) connect() {
	h.t.Helper()
	_, err := h.Connect(h.t.Context(), ra.PersistedConfig{Provider: "tailscale", Hostname: "acasa"}, "key", func(s ra.LiveRuntimeState) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.last = s
	})
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *home) said() ra.LiveRuntimeState {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.last
}

func TestTheAppsAreThereAfterEachStart(t *testing.T) {
	sockets := shortDir(t)
	h := newHomeWith(t, sockets, "photos")
	socket := h.SocketOf("tailscale")
	h.connect() // before the program runs

	first := newNetwork(v1alpha1.State_STATE_READY)
	stop := first.serve(t, socket)
	both := []string{ra.Home, "app-photos"}
	eventually(t, "acasa and its app to be there", func() bool {
		return slices.Equal(first.ids(), both) && h.said().State == ra.StateConnected
	})
	if got := h.said().Addresses; len(got) != 1 || got[0].URL != "https://acasa.tailnet.ts.net" {
		t.Errorf("the page shows %v", got)
	}

	// Another app, and one that is gone.
	h.mu.Lock()
	h.apps = []string{"notes"}
	h.mu.Unlock()
	eventually(t, "the apps to change", func() bool { return slices.Equal(first.ids(), []string{ra.Home, "app-notes"}) })

	stop()
	second := newNetwork(v1alpha1.State_STATE_READY)
	defer second.serve(t, socket)()
	eventually(t, "a new program to know everything", func() bool { return len(second.ids()) == 2 })

	// acasad starts again and finds an app that went away in between.
	disconnected := false
	second.disconnect = func(context.Context) error { disconnected = true; return nil }
	if err := h.Close(); err != nil || disconnected {
		t.Error("the connection ends with acasad", err)
	}
	h = newHomeWith(t, sockets)
	h.connect()
	eventually(t, "the old app to go", func() bool { return slices.Equal(second.ids(), []string{ra.Home}) })
}

func TestWhoComesIn(t *testing.T) {
	h := newHomeWith(t, shortDir(t), "photos")
	n := newNetwork(v1alpha1.State_STATE_READY)
	defer n.serve(t, h.SocketOf("tailscale"))()
	h.connect()
	eventually(t, "a connection", func() bool { return h.said().State == ra.StateConnected && len(n.ids()) == 2 })
	token, _ := n.gotTokens()

	for _, c := range []struct {
		what, id, host, token string
		status                int
		text                  string
	}{
		{"a device of the household", ra.Home, "acasa.tailnet.ts.net", token, 200, "tailscale/1001/phone https https://acasa.tailnet.ts.net"},
		{"an app", "app-photos", "acasa.tailnet.ts.net:8100", token, 200, "tailscale/1001/phone https https://acasa.tailnet.ts.net"},
		{"another program on the server", ra.Home, "acasa.tailnet.ts.net", "guess", 403, ""},
		{"no program at all", ra.Home, "acasa.tailnet.ts.net", "", 403, ""},
		{"another name", ra.Home, "evil.example.org", token, 421, ""},
		{"the name of acasa at an app", "app-photos", "acasa.tailnet.ts.net", token, 421, ""},
	} {
		status, text := n.visit(t, c.id, c.host, c.token)
		if status != c.status || c.text != "" && text != c.text {
			t.Errorf("%s: %d %q, want %d %q", c.what, status, text, c.status, c.text)
		}
	}
	// Such as one with a tag, or from another network.
	n.identify = func() *v1alpha1.IdentifyPeerResponse {
		return &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY, DisplayName: "Maria"}
	}
	if status, _ := n.visit(t, ra.Home, "acasa.tailnet.ts.net", token); status != 403 {
		t.Error("a stranger came in:", status)
	}
}

func TestTurningItOffSaysGoodbye(t *testing.T) {
	h := newHomeWith(t, shortDir(t))
	n := newNetwork(v1alpha1.State_STATE_READY)
	said := make(chan struct{})
	n.disconnect = func(context.Context) error { close(said); return nil }
	defer n.serve(t, h.SocketOf("tailscale"))()
	h.connect()
	eventually(t, "a connection", func() bool { return h.said().State == ra.StateConnected })
	if err := h.Disconnect(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-said:
	default:
		t.Error("the program doesn't know it")
	}
	var d net.Dialer
	if _, err := d.DialContext(t.Context(), "unix", n.target(ra.Home)); err == nil {
		t.Error("its way in is still open")
	}
}

// An admin who visits from outside turns it off, and their own request is still open.
func TestTurningItOffFromOutsideDoesntWaitForItself(t *testing.T) {
	h := newHomeWith(t, shortDir(t))
	n := newNetwork(v1alpha1.State_STATE_READY)
	n.disconnect = func(context.Context) error { return nil }
	defer n.serve(t, h.SocketOf("tailscale"))()
	took := make(chan time.Duration, 1)
	h.Ways = func(context.Context) ([]ra.Way, error) {
		return []ra.Way{{ID: ra.Home, Name: ra.Home, Serve: func(w http.ResponseWriter, r *http.Request, _ ra.Visitor) {
			start := time.Now()
			if err := h.Disconnect(r.Context()); err != nil {
				t.Error(err)
			}
			took <- time.Since(start)
			_, _ = io.WriteString(w, "off")
		}}}, nil
	}
	h.connect()
	eventually(t, "a connection", func() bool { return h.said().State == ra.StateConnected })
	token, _ := n.gotTokens()
	if status, text := n.visit(t, ra.Home, "acasa.tailnet.ts.net", token); status != 200 || text != "off" {
		t.Errorf("%d %q", status, text)
	}
	if d := <-took; d > 3*time.Second {
		t.Errorf("it took %s", d)
	}
}

func TestAProgramThatIsGoneIsAnError(t *testing.T) {
	h := newHomeWith(t, shortDir(t))
	n := newNetwork(v1alpha1.State_STATE_READY)
	stop := n.serve(t, h.SocketOf("tailscale"))
	h.connect()
	eventually(t, "a connection", func() bool { return h.said().State == ra.StateConnected })
	stop()
	eventually(t, "the page to say it", func() bool {
		return h.said().State == ra.StateError && h.said().ErrorCode == ra.ErrProviderSocketMissing.Code
	})
}

// shortDir is for sockets, whose path may only have 108 letters.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ra")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Clean(dir)
}
