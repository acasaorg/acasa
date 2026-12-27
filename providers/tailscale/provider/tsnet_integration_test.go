package provider

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	"github.com/acasaorg/acasa/sdk/remoteaccess/conformance"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

type testControlEnv struct {
	ctrl    *testcontrol.Server
	baseURL string
}

func startTestControl(t *testing.T, opts func(*testcontrol.Server)) *testControlEnv {
	t.Helper()
	derpMap := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
	ctrl := &testcontrol.Server{
		Logf:           logger.Discard,
		DERPMap:        derpMap,
		MagicDNSDomain: "test.ts.net",
		DNSConfig: &tailcfg.DNSConfig{
			Proxied: true,
			Domains: []string{"test.ts.net"},
		},
		AllOnline: true,
	}
	if opts != nil {
		opts(ctrl)
	}
	httpSrv := httptest.NewServer(ctrl)
	t.Cleanup(httpSrv.Close)
	ctrl.HTTPTestServer = httpSrv
	return &testControlEnv{ctrl: ctrl, baseURL: httpSrv.URL}
}

func startClientNode(t *testing.T, ctrlURL, hostname string, authKey string, tags []string) *tsnet.Server {
	t.Helper()
	srv := &tsnet.Server{
		Dir:           t.TempDir(),
		Hostname:      hostname,
		AuthKey:       authKey,
		ControlURL:    ctrlURL,
		AdvertiseTags: tags,
		Logf:          logger.Discard,
		UserLogf:      logger.Discard,
	}
	t.Cleanup(func() { _ = srv.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := srv.Up(ctx); err != nil {
		t.Fatalf("client node %s Up: %v", hostname, err)
	}
	return srv
}

func startGatewayUnix(t *testing.T, handler http.Handler) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "gw.sock")
	ln, err := remoteaccess.ListenUnix(t.Context(), sock, 0o600)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return sock
}

func waitWatchCondition(t *testing.T, watch func(context.Context, func(*v1alpha1.WatchStatusResponse) error) error, what string, match func(*v1alpha1.WatchStatusResponse) bool) *v1alpha1.WatchStatusResponse {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var got *v1alpha1.WatchStatusResponse
	err := watch(ctx, func(resp *v1alpha1.WatchStatusResponse) error {
		if match(resp) {
			got = resp
			cancel()
		}
		return nil
	})
	if got == nil {
		t.Fatalf("timed out waiting for %s (err=%v)", what, err)
	}
	return got
}

func waitClientPubReady(t *testing.T, client *remoteaccess.Client, pubID string) *v1alpha1.Publication {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	stream, err := client.WatchStatus(ctx, &v1alpha1.WatchStatusRequest{})
	if err != nil {
		t.Fatalf("WatchStatus: %v", err)
	}
	for {
		resp, err := stream.Recv()
		if err != nil {
			t.Fatalf("WatchStatus recv waiting for %s: %v", pubID, err)
		}
		for _, pub := range resp.GetPublications() {
			if pub.GetId() == pubID && pub.GetState() == v1alpha1.State_STATE_READY && len(pub.GetUrls()) > 0 {
				return pub
			}
		}
	}
}

func nodeTargetIP(t *testing.T, ctrl *testcontrol.Server, hostname string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, n := range ctrl.AllNodes() {
			if n.Hostinfo.Valid() && n.Hostinfo.Hostname() == hostname && len(n.Addresses) > 0 {
				return n.Addresses[0].Addr().String()
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("node %q not found in testcontrol", hostname)
	return ""
}

type connectInjectProvider struct {
	*Provider
	settingsFn func() string
}

func (w *connectInjectProvider) Connect(ctx context.Context, req *v1alpha1.ConnectRequest) (*v1alpha1.ConnectResponse, error) {
	if s := strings.TrimSpace(req.GetSettings()); s == "" || s == "{}" {
		req = &v1alpha1.ConnectRequest{Settings: w.settingsFn()}
	}
	return w.Provider.Connect(ctx, req)
}

func TestConformanceTailscaleLive(t *testing.T) {
	env := startTestControl(t, func(s *testcontrol.Server) {
		s.AllNodesSameUser = true
	})
	other := startClientNode(t, env.baseURL, "other-peer", "", nil)
	otherIP := nodeTargetIP(t, env.ctrl, "other-peer")
	_ = other

	var (
		seq          atomic.Int64
		curBackend   *TSNetBackend
		curHostname  string
		curGuest     *tsnet.Server
		curGuestName string
		lastIP       string
		lastPort     string
	)
	ensureGuest := func(t *testing.T) *tsnet.Server {
		t.Helper()
		if curGuest != nil {
			return curGuest
		}
		curGuestName = fmt.Sprintf("conf-guest-%d", seq.Add(1))
		curGuest = startClientNode(t, env.baseURL, curGuestName, "", nil)
		return curGuest
	}

	conformance.Run(t, func(t *testing.T) remoteaccess.Provider {
		curGuest = nil
		curGuestName = ""
		lastIP = ""
		lastPort = ""
		curHostname = fmt.Sprintf("acasa-conf-%d", seq.Add(1))
		stateDir := filepath.Join(t.TempDir(), "state")
		backend, err := NewTSNetBackend(TSNetConfig{
			Mode:                  ModeTailscale,
			StateDir:              stateDir,
			AllowLoopbackHTTP:     true,
			AllowInsecureTestHTTP: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		p, err := New(Config{
			Mode:                  ModeTailscale,
			Backend:               backend,
			StateDir:              stateDir,
			HostTailscaledSockets: []string{},
			AllowLoopbackHTTP:     true,
			AllowUnknownSettings:  true,
			TestControlURL:        env.baseURL,
			AllowInsecureTestHTTP: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		curBackend = backend
		t.Cleanup(func() { _ = p.Close() })
		host := curHostname
		return &connectInjectProvider{
			Provider: p,
			settingsFn: func() string {
				return fmt.Sprintf(`{"hostname":%q}`, host)
			},
		}
	}, &conformance.Guests{
		Visit: func(t *testing.T, _ *remoteaccess.Client, _ string, headers http.Header) error {
			t.Helper()
			targetIP, err := curBackend.mainIP(t.Context())
			timeout := 3 * time.Second
			if err == nil {
				lastIP = targetIP
			} else if lastIP != "" {
				targetIP = lastIP
				timeout = time.Second
			} else {
				return err
			}
			guest := ensureGuest(t)
			hc := guest.HTTPClient()
			hc.Timeout = timeout
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+targetIP+"/", nil)
			if err != nil {
				return err
			}
			req.Header = headers.Clone()
			resp, err := hc.Do(req)
			if err != nil {
				return err
			}
			return resp.Body.Close()
		},
		Dial: func(t *testing.T, client *remoteaccess.Client, publicationID string) (net.Conn, error) {
			t.Helper()
			targetIP, err := curBackend.mainIP(t.Context())
			timeout := 3 * time.Second
			port := lastPort
			if err == nil {
				lastIP = targetIP
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				stream, sErr := client.WatchStatus(ctx, &v1alpha1.WatchStatusRequest{})
				if sErr == nil {
					for {
						now, rErr := stream.Recv()
						if rErr != nil {
							break
						}
						for _, pub := range now.GetPublications() {
							if pub.GetId() == publicationID && pub.GetState() == v1alpha1.State_STATE_READY && len(pub.GetUrls()) > 0 {
								if u, uErr := url.Parse(pub.GetUrls()[0]); uErr == nil {
									port = u.Port()
									if port == "" {
										if u.Scheme == "tcp" {
											port = "8080"
										} else {
											port = "80"
										}
									}
									lastPort = port
								}
								cancel()
								break
							}
						}
						if ctx.Err() != nil {
							break
						}
					}
				}
				cancel()
			} else if lastIP != "" {
				targetIP = lastIP
				timeout = time.Second
			} else {
				return nil, err
			}
			if port == "" {
				return nil, fmt.Errorf("publication %s has no port", publicationID)
			}
			guest := ensureGuest(t)
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			return guest.Dial(ctx, "tcp", net.JoinHostPort(targetIP, port))
		},
		Revoke: func(t *testing.T, _ *remoteaccess.Client) {
			t.Helper()
			if curGuest == nil {
				t.Fatal("Revoke called before guest visited")
			}
			var guestNodeID tailcfg.NodeID
			var hostNodeKey key.NodePublic
			var hasHostKey bool
			for _, n := range env.ctrl.AllNodes() {
				if n.Hostinfo.Valid() && n.Hostinfo.Hostname() == curGuestName {
					guestNodeID = n.ID
				}
				if n.Hostinfo.Valid() && n.Hostinfo.Hostname() == curHostname {
					hostNodeKey = n.Key
					hasHostKey = true
				}
			}
			if guestNodeID == 0 || !hasHostKey {
				t.Fatalf("missing node info in testcontrol (guest=%q id=%d, host=%q ok=%v)", curGuestName, guestNodeID, curHostname, hasHostKey)
			}
			env.ctrl.AddRawMapResponse(hostNodeKey, &tailcfg.MapResponse{
				PeersRemoved: []tailcfg.NodeID{guestNodeID},
			})
			guestIP := nodeTargetIP(t, env.ctrl, curGuestName)
			curBackend.mu.Lock()
			lc := curBackend.mainLC
			curBackend.mu.Unlock()
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := lc.WhoIs(t.Context(), net.JoinHostPort(guestIP, "12345")); err != nil {
					return
				}
				time.Sleep(50 * time.Millisecond)
			}
			t.Fatal("timed out waiting for revoked guest to disappear from WhoIs")
		},
		OtherAddress: otherIP,
		VisitOther: func(t *testing.T, _ *remoteaccess.Client, _ string) error {
			t.Helper()
			targetIP, err := curBackend.mainIP(t.Context())
			timeout := 3 * time.Second
			if err == nil {
				lastIP = targetIP
			} else if lastIP != "" {
				targetIP = lastIP
				timeout = time.Second
			} else {
				return err
			}
			hc := other.HTTPClient()
			hc.Timeout = timeout
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+targetIP+"/", nil)
			if err != nil {
				return err
			}
			resp, err := hc.Do(req)
			if err != nil {
				return err
			}
			return resp.Body.Close()
		},
		NothingOutside: "tsnet listeners and nodes run in-process, so Unpublish and Disconnect close them locally even when the control server is unreachable",
	})
}

func TestTSNetInteractiveSignInAuthKeyPermissionsAndRedaction(t *testing.T) {
	// Sign-in link flow: Connect returns immediately, WatchStatus emits ActionUrl.
	authEnv := startTestControl(t, func(s *testcontrol.Server) {
		s.RequireAuth = true
	})
	authKeyEnv := startTestControl(t, func(s *testcontrol.Server) {
		s.RequireAuthKey = "secret-auth-key-for-test-12345"
	})

	stateDir := filepath.Join(t.TempDir(), "ts-state")
	var notices bytes.Buffer
	backend, err := NewTSNetBackend(TSNetConfig{
		Mode:                  ModeTailscale,
		StateDir:              stateDir,
		AllowLoopbackHTTP:     true,
		AllowInsecureTestHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(Config{
		Mode:                  ModeTailscale,
		Backend:               backend,
		StateDir:              stateDir,
		HostTailscaledSockets: []string{},
		AllowLoopbackHTTP:     true,
		TestControlURL:        authEnv.baseURL,
		AllowInsecureTestHTTP: true,
		Out:                   &notices,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()

	start := time.Now()
	if _, err := p.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: `{"hostname":"acasa-login"}`}); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Connect blocked for %v; must return immediately", elapsed)
	}

	needsAdmin := waitWatchCondition(t, func(ctx context.Context, send func(*v1alpha1.WatchStatusResponse) error) error {
		return p.WatchStatus(ctx, &v1alpha1.WatchStatusRequest{}, send)
	}, "STATE_NEEDS_ADMIN with ActionUrl", func(r *v1alpha1.WatchStatusResponse) bool {
		return r.GetState() == v1alpha1.State_STATE_NEEDS_ADMIN && r.GetActionUrl() != ""
	})
	actionURL := needsAdmin.GetActionUrl()
	if strings.Contains(notices.String(), actionURL) {
		t.Fatalf("notices leaked sign-in link")
	}
	if strings.Contains(fmt.Sprintf("%+v", p), actionURL) {
		t.Fatalf("fmt.Sprintf leaked sign-in link")
	}
	if !authEnv.ctrl.CompleteAuth(actionURL) {
		t.Fatalf("CompleteAuth failed for %q", actionURL)
	}
	ready := waitWatchCondition(t, func(ctx context.Context, send func(*v1alpha1.WatchStatusResponse) error) error {
		return p.WatchStatus(ctx, &v1alpha1.WatchStatusRequest{}, send)
	}, "STATE_READY after sign-in", func(r *v1alpha1.WatchStatusResponse) bool {
		return r.GetState() == v1alpha1.State_STATE_READY && r.GetRealm() == "tailscale"
	})
	if ready.GetRealm() != "tailscale" {
		t.Fatalf("realm = %q, want tailscale", ready.GetRealm())
	}

	// Verify state directory (0700) and state files (0600).
	if err := filepath.WalkDir(stateDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		perm := info.Mode().Perm()
		if d.IsDir() && perm != 0o700 {
			t.Errorf("dir %s mode = %o, want 700", path, perm)
		}
		if d.Type().IsRegular() && perm != 0o600 {
			t.Errorf("file %s mode = %o, want 600", path, perm)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Auth key flow on separate control server.
	keyDir := filepath.Join(t.TempDir(), "key-state")
	var keyNotices bytes.Buffer
	keyBackend, err := NewTSNetBackend(TSNetConfig{
		Mode:                  ModeTailscale,
		StateDir:              keyDir,
		AllowLoopbackHTTP:     true,
		AllowInsecureTestHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	kp, err := New(Config{
		Mode:                  ModeTailscale,
		Backend:               keyBackend,
		StateDir:              keyDir,
		HostTailscaledSockets: []string{},
		AllowLoopbackHTTP:     true,
		TestControlURL:        authKeyEnv.baseURL,
		AllowInsecureTestHTTP: true,
		Out:                   &keyNotices,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = kp.Close() }()

	if _, err := kp.SetGatewayToken(t.Context(), &v1alpha1.SetGatewayTokenRequest{Token: "gw-top-secret-xyz"}); err != nil {
		t.Fatal(err)
	}
	if _, err := kp.Connect(t.Context(), &v1alpha1.ConnectRequest{
		Settings: `{"hostname":"acasa-key","auth_key":"secret-auth-key-for-test-12345"}`,
	}); err != nil {
		t.Fatalf("Connect auth key: %v", err)
	}
	waitWatchCondition(t, func(ctx context.Context, send func(*v1alpha1.WatchStatusResponse) error) error {
		return kp.WatchStatus(ctx, &v1alpha1.WatchStatusRequest{}, send)
	}, "STATE_READY with auth key", func(r *v1alpha1.WatchStatusResponse) bool {
		return r.GetState() == v1alpha1.State_STATE_READY
	})
	dump := fmt.Sprintf("%+v", kp) + keyNotices.String()
	for _, secret := range []string{"secret-auth-key-for-test-12345", "gw-top-secret-xyz"} {
		if strings.Contains(dump, secret) {
			t.Fatalf("secret leaked in provider dump/notices")
		}
	}
}

func TestTSNetIsolationAttacksAndTSControlURLIgnored(t *testing.T) {
	env := startTestControl(t, func(s *testcontrol.Server) {
		s.TagOwners = map[string][]string{"tag:bot": {"tag:bot"}}
	})

	// Decoy server: TS_CONTROL_URL points here and must receive zero requests.
	var decoyHits atomic.Int64
	decoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		decoyHits.Add(1)
		http.Error(w, "decoy", http.StatusForbidden)
	}))
	defer decoy.Close()
	t.Setenv("TS_CONTROL_URL", decoy.URL)

	stateDir := filepath.Join(t.TempDir(), "state")
	backend, err := NewTSNetBackend(TSNetConfig{
		Mode:                  ModeTailscale,
		StateDir:              stateDir,
		AllowLoopbackHTTP:     true,
		AllowInsecureTestHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(Config{
		Mode:                  ModeTailscale,
		Backend:               backend,
		StateDir:              stateDir,
		HostTailscaledSockets: []string{},
		AllowLoopbackHTTP:     true,
		TestControlURL:        env.baseURL,
		AllowInsecureTestHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()

	if _, err := p.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: `{"hostname":"acasa-main"}`}); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	waitStatusState(t, p, v1alpha1.State_STATE_READY)

	if decoyHits.Load() != 0 {
		t.Fatalf("TS_CONTROL_URL decoy received %d hits, want 0", decoyHits.Load())
	}

	// Refuse AUDIENCE_INTERNET.
	if _, err := p.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "pub-inet", Name: "public", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Target: "/tmp/unused.sock", Audience: v1alpha1.Audience_AUDIENCE_INTERNET,
	}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("AUDIENCE_INTERNET code = %v, want InvalidArgument", status.Code(err))
	}

	// Capture headers & peer_refs arriving at each app's gateway socket.
	var token remoteaccess.GatewayToken
	const secret = "real-gateway-secret-999"
	if err := token.Set(secret); err != nil {
		t.Fatal(err)
	}

	lastRefA := make(chan string, 16)
	lastHdrsA := make(chan http.Header, 16)
	sockA := startGatewayUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref, ok := token.VerifyForwardHeaders(r.Header)
		if !ok {
			http.Error(w, "bad token", http.StatusForbidden)
			return
		}
		lastRefA <- ref
		lastHdrsA <- r.Header.Clone()
		_, _ = io.WriteString(w, "APP-A")
	}))
	sockB := startGatewayUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := token.VerifyForwardHeaders(r.Header); !ok {
			http.Error(w, "bad token", http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, "APP-B")
	}))

	// Publish dedicated outside-shared app A (before gateway token is set).
	if _, err := p.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "pub-a", Name: "app-a", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Target: sockA, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK, SharedOutside: true,
	}); err != nil {
		t.Fatalf("Publish app-a: %v", err)
	}
	if _, err := p.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "pub-b", Name: "app-b", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Target: sockB, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK, SharedOutside: true,
	}); err != nil {
		t.Fatalf("Publish app-b: %v", err)
	}

	// Main node accepts ONE household HTTP app, refuses a second (shared_hostname_cookies).
	sockHome := startGatewayUnix(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "HOME")
	}))
	if _, err := p.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "pub-home-1", Name: "home-one", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Port: 8081, Target: sockHome, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatalf("Publish home-1: %v", err)
	}
	if _, err := p.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "pub-home-2", Name: "home-two", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Port: 8082, Target: sockHome, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "shared_hostname_cookies") {
		t.Fatalf("second main-node HTTP app err = %v, want FailedPrecondition shared_hostname_cookies", err)
	}

	// TCP publication refuses before gateway token is set, works after.
	tcpSock := filepath.Join(t.TempDir(), "tcp.sock")
	var lc net.ListenConfig
	tcpLn, err := lc.Listen(t.Context(), "unix", tcpSock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tcpLn.Close() })
	go func() {
		for {
			c, aErr := tcpLn.Accept()
			if aErr != nil {
				return
			}
			_, _ = io.WriteString(c, "TCP-OK")
			_ = c.Close()
		}
	}()
	if _, err := p.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "pub-tcp", Name: "ssh-app", Protocol: v1alpha1.Protocol_PROTOCOL_TCP,
		Port: 9090, Target: tcpSock, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK, SharedOutside: true,
	}); err != nil {
		t.Fatalf("Publish tcp: %v", err)
	}

	ipA := nodeTargetIP(t, env.ctrl, "app-a")
	ipB := nodeTargetIP(t, env.ctrl, "app-b")
	ipTCP := nodeTargetIP(t, env.ctrl, "ssh-app")
	alice := startClientNode(t, env.baseURL, "alice-laptop", "", nil)
	tagged := startClientNode(t, env.baseURL, "tagged-bot", "", []string{"tag:bot"})

	// Before SetGatewayToken: forwarding is refused!
	aliceHTTP := alice.HTTPClient()
	aliceHTTP.Timeout = 10 * time.Second
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+ipA+"/", nil)
	resp, err := aliceHTTP.Do(req)
	if err != nil {
		t.Fatalf("GET before token: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("GET before SetGatewayToken status = %d, want 503", resp.StatusCode)
	}
	if conn, dErr := alice.Dial(t.Context(), "tcp", net.JoinHostPort(ipTCP, "9090")); dErr == nil {
		buf := make([]byte, 16)
		n, _ := conn.Read(buf)
		_ = conn.Close()
		if n > 0 {
			t.Fatalf("TCP forwarded %q before SetGatewayToken", string(buf[:n]))
		}
	}

	// Set gateway token.
	if _, err := p.SetGatewayToken(t.Context(), &v1alpha1.SetGatewayTokenRequest{Token: secret}); err != nil {
		t.Fatal(err)
	}

	// TCP works after SetGatewayToken.
	tconn, err := alice.Dial(t.Context(), "tcp", net.JoinHostPort(ipTCP, "9090"))
	if err != nil {
		t.Fatalf("TCP dial after token: %v", err)
	}
	data, _ := io.ReadAll(tconn)
	_ = tconn.Close()
	if string(data) != "TCP-OK" {
		t.Fatalf("TCP got %q, want TCP-OK", string(data))
	}

	// Dedicated node isolation: app-a serves APP-A, app-b serves APP-B.
	doGet := func(client *tsnet.Server, urlStr string, extra http.Header) string {
		t.Helper()
		hc := client.HTTPClient()
		hc.Timeout = 10 * time.Second
		r, rErr := http.NewRequestWithContext(t.Context(), http.MethodGet, urlStr, nil)
		if rErr != nil {
			t.Fatal(rErr)
		}
		for k, vs := range extra {
			r.Header[k] = vs
		}
		res, dErr := hc.Do(r)
		if dErr != nil {
			t.Fatalf("GET %s: %v", urlStr, dErr)
		}
		defer func() { _ = res.Body.Close() }()
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", urlStr, res.StatusCode, b)
		}
		return string(b)
	}
	if body := doGet(alice, "http://"+ipA+"/", http.Header{
		"X-Acasa-User": {"forged"},
		"Remote-User":  {"forged-admin"},
	}); body != "APP-A" {
		t.Fatalf("app-a body = %q, want APP-A", body)
	}
	aliceRef := <-lastRefA
	aliceHdrs := <-lastHdrsA
	if aliceRef == "" {
		t.Fatal("alice got empty peer_ref")
	}
	if aliceHdrs.Get("X-Acasa-User") != "" || aliceHdrs.Get("Remote-User") != "" {
		t.Fatalf("forged headers were not stripped: %v", aliceHdrs)
	}
	idAlice, err := p.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-a", PeerRef: aliceRef})
	if err != nil || idAlice.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_USER || idAlice.GetRealm() != "tailscale" {
		t.Fatalf("IdentifyPeer(alice) = %+v, err=%v", idAlice, err)
	}
	if body := doGet(alice, "http://"+ipB+"/", nil); body != "APP-B" {
		t.Fatalf("app-b body = %q, want APP-B", body)
	}
	// app-a peer_ref MUST NOT work for app-b.
	if res, _ := p.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-b", PeerRef: aliceRef}); res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("peer_ref from app-a worked on app-b: %+v", res)
	}

	// Forwarding header attack: request arrives with X_Forwarded_For -> NO identity!
	_ = doGet(alice, "http://"+ipA+"/", http.Header{"X_Forwarded_For": {"198.51.100.7"}})
	fwdRef := <-lastRefA
	fwdHdrs := <-lastHdrsA
	if fwdRef != "" {
		t.Fatalf("request with X_Forwarded_For got peer_ref=%q, want empty", fwdRef)
	}
	if fwdHdrs.Get("X_Forwarded_For") != "" {
		t.Fatalf("X_Forwarded_For not stripped")
	}

	// Tagged device attack: NO identity!
	_ = doGet(tagged, "http://"+ipA+"/", nil)
	taggedRef := <-lastRefA
	<-lastHdrsA
	if taggedRef != "" {
		t.Fatalf("tagged device got peer_ref=%q, want empty", taggedRef)
	}

	// Simulate peer node removal on testcontrol: old peer_ref must fail live re-check!
	var aliceNodeID tailcfg.NodeID
	appANodeKey := env.ctrl.AllNodes()[0].Key
	for _, n := range env.ctrl.AllNodes() {
		if n.Hostinfo.Valid() && n.Hostinfo.Hostname() == "alice-laptop" {
			aliceNodeID = n.ID
		}
		if n.Hostinfo.Valid() && n.Hostinfo.Hostname() == "app-a" {
			appANodeKey = n.Key
		}
	}
	if aliceNodeID == 0 {
		t.Fatal("alice node ID not found")
	}
	env.ctrl.AddRawMapResponse(appANodeKey, &tailcfg.MapResponse{
		PeersRemoved: []tailcfg.NodeID{aliceNodeID},
	})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		res, _ := p.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-a", PeerRef: aliceRef})
		if res.GetKind() == v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if res, _ := p.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-a", PeerRef: aliceRef}); res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("removed peer still identified: %+v", res)
	}

	// Re-publishing invalidates any old ref immediately.
	if _, err := p.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "pub-a", Name: "app-a", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Target: sockA, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK, SharedOutside: true,
	}); err != nil {
		t.Fatal(err)
	}
	if res, _ := p.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-a", PeerRef: aliceRef}); res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("stale peer_ref survived re-Publish: %+v", res)
	}

	// Subnet-router IP check helper rejects non-assigned source IPs.
	if ipBelongsToNode(netip.MustParseAddr("192.168.1.50"), []netip.Prefix{netip.MustParsePrefix("100.64.0.5/32")}) {
		t.Fatal("subnet-routed IP matched node's own prefix")
	}
}
