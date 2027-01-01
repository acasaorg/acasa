package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"tailscale.com/envknob"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

func findHeadscaleBin(t *testing.T) string {
	t.Helper()
	if env := strings.TrimSpace(os.Getenv("ACASA_HEADSCALE_BIN")); env != "" {
		if fi, err := os.Stat(env); err == nil && !fi.IsDir() {
			return env
		}
		t.Fatalf("ACASA_HEADSCALE_BIN=%q not found", env)
	}
	var candidates []string
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates,
			filepath.Join(home, "go", "bin", "headscale"),
			filepath.Join(home, ".local", "share", "mise", "shims", "headscale"),
		)
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir != "" {
			candidates = append(candidates, filepath.Join(dir, "headscale"))
		}
	}
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return c
		}
	}
	t.Fatal("headscale binary not found (install github.com/juanfont/headscale/cmd/headscale@v0.29.9 or set ACASA_HEADSCALE_BIN)")
	return ""
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func freeUDPPort(t *testing.T) int {
	t.Helper()
	var lc net.ListenConfig
	pc, err := lc.ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := pc.LocalAddr().(*net.UDPAddr).Port
	_ = pc.Close()
	return port
}

// realHeadscale is a headscale server on this computer. Its config spares the
// tests three waits that prove nothing: "ipv6: none", because nodes otherwise
// look for the relay on an address it doesn't have, and two short times to
// collect changes before headscale sends them to the nodes.
type realHeadscale struct {
	t          *testing.T
	bin        string
	dir        string
	configPath string
	httpPort   int
	grpcPort   int
	stunPort   int
	serverURL  string
	proc       *os.Process
}

func startRealHeadscale(t *testing.T, bin, dir string, httpPort int) *realHeadscale {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	grpcPort := freeTCPPort(t)
	stunPort := freeUDPPort(t)
	serverURL := fmt.Sprintf("http://127.0.0.1:%d", httpPort)
	cfgPath := filepath.Join(dir, "config.yaml")
	sockPath := filepath.Join(dir, "headscale.sock")
	dbPath := filepath.Join(dir, "db.sqlite")
	noiseKey := filepath.Join(dir, "noise_private.key")
	derpKey := filepath.Join(dir, "derp_server_private.key")
	policyPath := filepath.Join(dir, "policy.hujson")

	policy := `{
  "tagOwners": {
    "tag:bot": ["maria@", "acasa@"]
  },
  "acls": [
    {"action": "accept", "src": ["*"], "dst": ["*:*"]}
  ]
}
`
	if err := os.WriteFile(policyPath, []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := fmt.Sprintf(`server_url: %s
listen_addr: 127.0.0.1:%d
metrics_listen_addr: ""
grpc_listen_addr: 127.0.0.1:%d
grpc_allow_insecure: false
noise:
  private_key_path: %s
prefixes:
  v4: 100.64.0.0/10
  v6: fd7a:115c:a1e0::/48
  allocation: sequential
derp:
  server:
    enabled: true
    region_id: 999
    region_code: "local"
    region_name: "Local Embedded DERP"
    verify_clients: false
    stun_listen_addr: "127.0.0.1:%d"
    private_key_path: %s
    automatically_add_embedded_derp_region: true
    ipv4: 127.0.0.1
    ipv6: none
  urls: []
  paths: []
  auto_update_enabled: false
disable_check_updates: true
database:
  type: sqlite
  sqlite:
    path: %s
    write_ahead_log: true
dns:
  magic_dns: true
  base_domain: hs.local.test
  override_local_dns: false
  nameservers:
    global: []
policy:
  mode: file
  path: %s
log:
  level: warn
  format: text
tuning:
  batch_change_delay: 20ms
  node_store_batch_timeout: 20ms
unix_socket: %s
unix_socket_permission: "0700"
`, serverURL, httpPort, grpcPort, noiseKey, stunPort, derpKey, dbPath, policyPath, sockPath)

	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	logFile, err := os.CreateTemp(dir, "headscale-*.log")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logFile.Close() })

	hs := &realHeadscale{
		t:          t,
		bin:        bin,
		dir:        dir,
		configPath: cfgPath,
		httpPort:   httpPort,
		grpcPort:   grpcPort,
		stunPort:   stunPort,
		serverURL:  serverURL,
	}

	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = devNull.Close() }()

	proc, err := os.StartProcess(bin, []string{bin, "serve", "-c", cfgPath}, &os.ProcAttr{
		Dir:   dir,
		Env:   os.Environ(),
		Files: []*os.File{devNull, logFile, logFile},
	})
	if err != nil {
		t.Fatalf("start headscale: %v", err)
	}
	hs.proc = proc
	t.Cleanup(hs.stop)

	hs.waitReady(logFile.Name())
	return hs
}

func (hs *realHeadscale) stop() {
	if hs.proc == nil {
		return
	}
	_ = hs.proc.Signal(syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		_, _ = hs.proc.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = hs.proc.Kill()
		<-done
	}
	hs.proc = nil
}

func (hs *realHeadscale) waitReady(logPath string) {
	hs.t.Helper()
	hc := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		keyURL := fmt.Sprintf("%s/key?v=%d", hs.serverURL, tailcfg.CurrentCapabilityVersion)
		req, err := http.NewRequestWithContext(hs.t.Context(), http.MethodGet, keyURL, nil)
		if err == nil {
			if resp, rErr := hc.Do(req); rErr == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	logs, _ := os.ReadFile(logPath)
	hs.t.Fatalf("headscale did not become ready at %s\nlogs:\n%s", hs.serverURL, string(logs))
}

func (hs *realHeadscale) cli(args ...string) string {
	hs.t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		hs.t.Fatal(err)
	}
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		_ = r.Close()
		_ = w.Close()
		hs.t.Fatal(err)
	}
	argv := append([]string{hs.bin, "-c", hs.configPath, "-o", "json"}, args...)
	proc, err := os.StartProcess(hs.bin, argv, &os.ProcAttr{
		Dir:   hs.dir,
		Env:   os.Environ(),
		Files: []*os.File{devNull, w, w},
	})
	_ = devNull.Close()
	_ = w.Close()
	if err != nil {
		_ = r.Close()
		hs.t.Fatalf("headscale %v: %v", args, err)
	}
	out, _ := io.ReadAll(r)
	_ = r.Close()
	ps, err := proc.Wait()
	if err != nil || !ps.Success() {
		hs.t.Fatalf("headscale %v failed (%v, %v): %s", args, ps, err, string(out))
	}
	return string(out)
}

func (hs *realHeadscale) createUser(name string) uint64 {
	hs.t.Helper()
	out := hs.cli("users", "create", name)
	var u struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(out), &u); err == nil && u.ID != "" {
		id, err := strconv.ParseUint(u.ID, 10, 64)
		if err == nil {
			return id
		}
	}
	// Fallback: parse numeric ID from users list.
	listOut := hs.cli("users", "list")
	var users []struct {
		ID   any    `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(listOut), &users); err != nil {
		hs.t.Fatalf("parse users list %q: %v", listOut, err)
	}
	for _, entry := range users {
		if entry.Name == name {
			id, err := strconv.ParseUint(fmt.Sprint(entry.ID), 10, 64)
			if err == nil {
				return id
			}
		}
	}
	hs.t.Fatalf("could not find created headscale user %q in %q / %q", name, out, listOut)
	return 0
}

func (hs *realHeadscale) createPreAuthKey(userID uint64, reusable bool, tags ...string) string {
	hs.t.Helper()
	args := []string{"preauthkeys", "create", "--user", strconv.FormatUint(userID, 10), "--expiration", "1h"}
	if reusable {
		args = append(args, "--reusable")
	}
	if len(tags) > 0 {
		args = append(args, "--tags", strings.Join(tags, ","))
	}
	out := hs.cli(args...)
	var k struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal([]byte(out), &k); err != nil || k.Key == "" {
		hs.t.Fatalf("parse preauthkey %q: %v", out, err)
	}
	return k.Key
}

func (hs *realHeadscale) nodeIP(hostname string) string {
	hs.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		out := hs.cli("nodes", "list")
		var nodes []struct {
			Name        string   `json:"name"`
			GivenName   string   `json:"given_name"`
			IPAddresses []string `json:"ip_addresses"`
		}
		if err := json.Unmarshal([]byte(out), &nodes); err == nil {
			for _, n := range nodes {
				if (n.GivenName == hostname || n.Name == hostname) && len(n.IPAddresses) > 0 {
					return n.IPAddresses[0]
				}
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	hs.t.Fatalf("node %q not found in headscale", hostname)
	return ""
}

func TestHeadscaleRealServerAndRebuild(t *testing.T) {
	// The relay of this headscale speaks plain HTTP, and nodes expect TLS. Without
	// this the relay never answered, and the first contact between two nodes waited
	// 10 seconds for a later try of their handshake. It counts for the whole
	// process, so this test may not run at the same time as another one.
	envknob.SetenvForTest(t, "TS_DEBUG_USE_DERP_HTTP", "true")
	bin := findHeadscaleBin(t)
	port := freeTCPPort(t)
	hsDir := filepath.Join(t.TempDir(), "hs1")
	hs := startRealHeadscale(t, bin, hsDir, port)

	acasaUserID := hs.createUser("acasa")
	mariaID := hs.createUser("maria")
	acasaKey := hs.createPreAuthKey(acasaUserID, true)
	mariaKey := hs.createPreAuthKey(mariaID, true)
	taggedKey := hs.createPreAuthKey(mariaID, false, "tag:bot")

	// End-to-end test on real headscale v0.29.9: maria, visitor-address header
	// rejection, tagged device, shared_outside refusal, live node revocation,
	// and server rebuild isolation. (Headscale conformance.Run + Guests is
	// covered by TestConformanceHeadscale in provider_test.go.)
	stateDir := filepath.Join(t.TempDir(), "hs-main-state")
	backend, err := NewTSNetBackend(TSNetConfig{
		Mode:              ModeHeadscale,
		StateDir:          stateDir,
		AllowLoopbackHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(Config{
		Mode:                  ModeHeadscale,
		Backend:               backend,
		StateDir:              stateDir,
		HostTailscaledSockets: []string{},
		AllowLoopbackHTTP:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()

	// Refuse shared_outside on Headscale.
	if _, err := p.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "pub-outside", Name: "outside", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Target: "/tmp/unused.sock", Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK, SharedOutside: true,
	}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("shared_outside on Headscale code = %v, want InvalidArgument", status.Code(err))
	}

	var token remoteaccess.GatewayToken
	if err := token.Set("hs-gw-secret"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SetGatewayToken(t.Context(), &v1alpha1.SetGatewayTokenRequest{Token: "hs-gw-secret"}); err != nil {
		t.Fatal(err)
	}
	refs := make(chan string, 16)
	hdrsCh := make(chan http.Header, 16)
	gwSock := startGatewayUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref, ok := token.VerifyForwardHeaders(r.Header)
		if !ok {
			http.Error(w, "bad token", http.StatusForbidden)
			return
		}
		refs <- ref
		hdrsCh <- r.Header.Clone()
		_, _ = io.WriteString(w, "HS-OK")
	}))

	settings1 := fmt.Sprintf(`{"control_url":%q,"auth_key":%q,"hostname":"acasa-hs"}`, hs.serverURL, acasaKey)
	if _, err := p.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: settings1}); err != nil {
		t.Fatalf("Connect server 1: %v", err)
	}
	st1 := waitWatchCondition(t, func(ctx context.Context, send func(*v1alpha1.WatchStatusResponse) error) error {
		return p.WatchStatus(ctx, &v1alpha1.WatchStatusRequest{}, send)
	}, "STATE_READY on headscale 1", func(r *v1alpha1.WatchStatusResponse) bool {
		if r.GetState() == v1alpha1.State_STATE_FAILED {
			t.Fatalf("headscale 1 failed: %s", r.GetErrorCode())
		}
		return r.GetState() == v1alpha1.State_STATE_READY
	})
	realm1 := st1.GetRealm()
	if !strings.HasPrefix(realm1, "hs|"+hs.serverURL+"|") {
		t.Fatalf("unexpected realm1 = %q", realm1)
	}

	if _, err := p.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "pub-hs", Name: "app", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Target: gwSock, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	acasaIP1 := hs.nodeIP("acasa-hs")
	mariaNode := startClientNode(t, hs.serverURL, "maria-phone", mariaKey, nil)
	taggedNode := startClientNode(t, hs.serverURL, "bot-node", taggedKey, nil)

	httpGetHeaders := func(client *tsnet.Server, ip string, extra http.Header) string {
		t.Helper()
		hc := client.HTTPClient()
		hc.Timeout = 15 * time.Second
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+ip+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		for k, vs := range extra {
			req.Header[k] = vs
		}
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", ip, err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", ip, resp.StatusCode, b)
		}
		return string(b)
	}
	httpGet := func(client *tsnet.Server, ip string) string {
		t.Helper()
		return httpGetHeaders(client, ip, nil)
	}

	if got := httpGet(mariaNode, acasaIP1); got != "HS-OK" {
		t.Fatalf("maria GET = %q, want HS-OK", got)
	}
	mariaRef := <-refs
	<-hdrsCh
	idMaria, err := p.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-hs", PeerRef: mariaRef})
	if err != nil || idMaria.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_USER ||
		idMaria.GetSubject() != strconv.FormatUint(mariaID, 10) ||
		idMaria.GetMustMatch() != "maria" ||
		idMaria.GetRealm() != realm1 {
		t.Fatalf("IdentifyPeer(maria) = %+v, err=%v", idMaria, err)
	}

	// Visitor-address headers from the caller must be stripped and yield no identity.
	for _, hdrName := range []string{"X-Envoy-External-Address", "X-Forwarded-For"} {
		_ = httpGetHeaders(mariaNode, acasaIP1, http.Header{hdrName: {"100.64.0.99"}})
		gotRef := <-refs
		gotHdrs := <-hdrsCh
		if gotRef != "" {
			t.Fatalf("request with %s got peer_ref=%q, want empty", hdrName, gotRef)
		}
		if gotHdrs.Get(hdrName) != "" {
			t.Fatalf("visitor address header %s was not stripped", hdrName)
		}
	}

	// Tagged Headscale node gets NO identity!
	_ = httpGet(taggedNode, acasaIP1)
	taggedRef := <-refs
	<-hdrsCh
	if taggedRef != "" {
		t.Fatalf("tagged Headscale node got peer_ref=%q, want empty", taggedRef)
	}

	// Delete maria's node on Headscale: her existing peer_ref must fail live WhoIs re-check.
	var mariaNodeID string
	listOut := hs.cli("nodes", "list")
	var hsNodes []struct {
		ID        any    `json:"id"`
		Name      string `json:"name"`
		GivenName string `json:"given_name"`
	}
	if err := json.Unmarshal([]byte(listOut), &hsNodes); err != nil {
		t.Fatalf("parse nodes list %q: %v", listOut, err)
	}
	for _, n := range hsNodes {
		if n.GivenName == "maria-phone" || n.Name == "maria-phone" {
			mariaNodeID = fmt.Sprint(n.ID)
			break
		}
	}
	if mariaNodeID == "" {
		t.Fatalf("maria-phone not found in headscale nodes list: %s", listOut)
	}
	hs.cli("nodes", "delete", "-i", mariaNodeID, "--force")
	revokeDeadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(revokeDeadline) {
		if res, _ := p.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-hs", PeerRef: mariaRef}); res.GetKind() == v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if res, _ := p.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-hs", PeerRef: mariaRef}); res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("deleted headscale node still identified: %+v", res)
	}

	// Rebuild Headscale server on the SAME URL (127.0.0.1:port): wiped DB + new noise key!
	_, _ = p.Disconnect(t.Context(), &v1alpha1.DisconnectRequest{})
	_ = mariaNode.Close()
	_ = taggedNode.Close()
	hs.stop()

	hs2Dir := filepath.Join(t.TempDir(), "hs2")
	hs2 := startRealHeadscale(t, bin, hs2Dir, port)
	eveID := hs2.createUser("eve") // gets user ID 1 on rebuilt server!
	eveKey := hs2.createPreAuthKey(eveID, true)
	acasaKey2 := hs2.createPreAuthKey(eveID, false)

	// Fresh state dir for rebuilt server connection.
	stateDir2 := filepath.Join(t.TempDir(), "hs-main-state-2")
	backend2, err := NewTSNetBackend(TSNetConfig{
		Mode:              ModeHeadscale,
		StateDir:          stateDir2,
		AllowLoopbackHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := New(Config{
		Mode:                  ModeHeadscale,
		Backend:               backend2,
		StateDir:              stateDir2,
		HostTailscaledSockets: []string{},
		AllowLoopbackHTTP:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p2.Close() }()
	if _, err := p2.SetGatewayToken(t.Context(), &v1alpha1.SetGatewayTokenRequest{Token: "hs-gw-secret"}); err != nil {
		t.Fatal(err)
	}
	settings2 := fmt.Sprintf(`{"control_url":%q,"auth_key":%q,"hostname":"acasa-hs-rebuilt"}`, hs2.serverURL, acasaKey2)
	if _, err := p2.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: settings2}); err != nil {
		t.Fatalf("Connect server 2: %v", err)
	}
	st2 := waitWatchCondition(t, func(ctx context.Context, send func(*v1alpha1.WatchStatusResponse) error) error {
		return p2.WatchStatus(ctx, &v1alpha1.WatchStatusRequest{}, send)
	}, "STATE_READY on rebuilt headscale 2", func(r *v1alpha1.WatchStatusResponse) bool {
		if r.GetState() == v1alpha1.State_STATE_FAILED {
			t.Fatalf("rebuilt headscale 2 failed: %s", r.GetErrorCode())
		}
		return r.GetState() == v1alpha1.State_STATE_READY
	})
	realm2 := st2.GetRealm()
	if realm2 == "" || realm2 == realm1 {
		t.Fatalf("rebuilt Headscale realm did not change: realm1=%q realm2=%q", realm1, realm2)
	}
	if _, err := p2.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "pub-hs", Name: "app", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Target: gwSock, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatalf("Publish on rebuilt server: %v", err)
	}
	eveNode := startClientNode(t, hs2.serverURL, "eve-laptop", eveKey, nil)
	if got := httpGet(eveNode, hs2.nodeIP("acasa-hs-rebuilt")); got != "HS-OK" {
		t.Fatalf("eve GET = %q, want HS-OK", got)
	}
	eveRef := <-refs
	idEve, err := p2.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-hs", PeerRef: eveRef})
	if err != nil || idEve.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_USER ||
		idEve.GetSubject() != strconv.FormatUint(eveID, 10) ||
		idEve.GetMustMatch() != "eve" ||
		idEve.GetRealm() != realm2 {
		t.Fatalf("IdentifyPeer(eve) = %+v, err=%v", idEve, err)
	}
	// Old maria peer_ref must return NONE on both old disconnected provider and rebuilt provider.
	if res, _ := p.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-hs", PeerRef: mariaRef}); res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("old maria ref survived disconnect: %+v", res)
	}
	if res, _ := p2.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: "pub-hs", PeerRef: mariaRef}); res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("old maria ref worked on rebuilt Headscale: %+v", res)
	}
}
