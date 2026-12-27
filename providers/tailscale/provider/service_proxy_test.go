package provider

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"tailscale.com/tstest/integration/testcontrol"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

func buildProxyV2IPv4(srcIP, dstIP [4]byte, srcPort, dstPort uint16) []byte {
	hdr := make([]byte, 28)
	copy(hdr[:12], []byte{0x0d, 0x0a, 0x0d, 0x0a, 0x00, 0x0d, 0x0a, 0x51, 0x55, 0x49, 0x54, 0x0a})
	hdr[12] = 0x21 // version 2, PROXY
	hdr[13] = 0x11 // AF_INET, STREAM
	binary.BigEndian.PutUint16(hdr[14:16], 12)
	copy(hdr[16:20], srcIP[:])
	copy(hdr[20:24], dstIP[:])
	binary.BigEndian.PutUint16(hdr[24:26], srcPort)
	binary.BigEndian.PutUint16(hdr[26:28], dstPort)
	return hdr
}

func TestTailscaleServicesUntaggedAndTaggedListenService(t *testing.T) {
	// Invalid tag syntax rejected before connecting.
	pInvalid, err := New(Config{
		Mode:                  ModeTailscale,
		Backend:               NewFakeBackend(ModeTailscale),
		HostTailscaledSockets: []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pInvalid.Connect(t.Context(), &v1alpha1.ConnectRequest{
		Settings: `{"use_services":true,"advertise_tags":["badtag"]}`,
	}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("invalid tag code = %v, want InvalidArgument", status.Code(err))
	}

	env := startTestControl(t, func(s *testcontrol.Server) {
		s.TagOwners = map[string][]string{"tag:acasa": {"tag:acasa"}}
	})

	// 1. Untagged node attempting ListenService MUST fail with untagged_service_host.
	untaggedDir := filepath.Join(t.TempDir(), "untagged")
	untaggedBackend, err := NewTSNetBackend(TSNetConfig{
		Mode:                  ModeTailscale,
		StateDir:              untaggedDir,
		AllowLoopbackHTTP:     true,
		AllowInsecureTestHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	pUntagged, err := New(Config{
		Mode:                  ModeTailscale,
		Backend:               untaggedBackend,
		StateDir:              untaggedDir,
		HostTailscaledSockets: []string{},
		AllowLoopbackHTTP:     true,
		TestControlURL:        env.baseURL,
		AllowInsecureTestHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pUntagged.Close() }()

	if _, err := pUntagged.Connect(t.Context(), &v1alpha1.ConnectRequest{
		Settings: `{"hostname":"acasa-untagged","use_services":true}`,
	}); err != nil {
		t.Fatalf("Connect untagged: %v", err)
	}
	waitStatusState(t, pUntagged, v1alpha1.State_STATE_READY)

	_, err = pUntagged.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "svc-fail", Name: "photos", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Target: "/tmp/unused.sock", Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	})
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "untagged_service_host") {
		t.Fatalf("untagged ListenService err = %v, want FailedPrecondition untagged_service_host", err)
	}

	// 2. Tagged node with use_services=true registers multiple Services on distinct names
	// and refuses duplicate Service names.
	taggedDir := filepath.Join(t.TempDir(), "tagged")
	taggedBackend, err := NewTSNetBackend(TSNetConfig{
		Mode:                  ModeTailscale,
		StateDir:              taggedDir,
		AllowLoopbackHTTP:     true,
		AllowInsecureTestHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	pTagged, err := New(Config{
		Mode:                  ModeTailscale,
		Backend:               taggedBackend,
		StateDir:              taggedDir,
		HostTailscaledSockets: []string{},
		AllowLoopbackHTTP:     true,
		TestControlURL:        env.baseURL,
		AllowInsecureTestHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pTagged.Close() }()

	if _, err := pTagged.Connect(t.Context(), &v1alpha1.ConnectRequest{
		Settings: `{"hostname":"acasa-tagged","use_services":true,"advertise_tags":["tag:acasa"]}`,
	}); err != nil {
		t.Fatalf("Connect tagged: %v", err)
	}
	waitWatchCondition(t, func(ctx context.Context, send func(*v1alpha1.WatchStatusResponse) error) error {
		return pTagged.WatchStatus(ctx, &v1alpha1.WatchStatusRequest{}, send)
	}, "tagged STATE_READY", func(r *v1alpha1.WatchStatusResponse) bool {
		return r.GetState() == v1alpha1.State_STATE_READY
	})

	gwSock := startGatewayUnix(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "SVC-OK")
	}))
	for _, tc := range []struct{ id, name string }{
		{"svc-1", "photos"},
		{"svc-2", "notes"},
	} {
		if _, err := pTagged.Publish(t.Context(), &v1alpha1.PublishRequest{
			Id: tc.id, Name: tc.name, Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
			Target: gwSock, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
		}); err != nil {
			t.Fatalf("Publish service %s: %v", tc.name, err)
		}
		if pl, ok := pTagged.PlacementOf(tc.id); !ok || pl != PlacementService {
			t.Fatalf("service %s placement = %q, want PlacementService", tc.id, pl)
		}
	}
	// Duplicate Service name refused.
	if _, err := pTagged.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "svc-dup", Name: "photos", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Target: gwSock, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); status.Code(err) != codes.AlreadyExists {
		t.Fatalf("duplicate service name code = %v, want AlreadyExists", status.Code(err))
	}
}

type serviceFakeBackend struct {
	*fakeBackend
	ln net.Listener
}

func (b *serviceFakeBackend) ListenApp(_ context.Context, pubID, name string, placement Placement, protocol v1alpha1.Protocol, port uint32, _ func(NodeStatus)) (NodeStatus, net.Listener, error) {
	st, err := b.PublishApp(context.Background(), pubID, name, placement, protocol, port)
	if err != nil {
		return NodeStatus{}, nil, err
	}
	return st, b.ln, nil
}

// WhoIs mirrors real TSNetBackend.WhoIs: a loopback ProxyMapper local address is
// never in who.Node.Addresses, so plain WhoIs sets ViaSubnetRouter=true.
func (b *serviceFakeBackend) WhoIs(ctx context.Context, pubID string, remoteAddr netip.AddrPort) (WhoIsInfo, error) {
	info, err := b.fakeBackend.WhoIs(ctx, pubID, remoteAddr)
	if err != nil {
		return WhoIsInfo{}, err
	}
	if remoteAddr.Addr().IsLoopback() {
		info.ViaSubnetRouter = true
	}
	return info, nil
}

func (b *serviceFakeBackend) WhoIsLocal(ctx context.Context, pubID string, localConnAddr netip.AddrPort) (WhoIsInfo, error) {
	return b.fakeBackend.WhoIs(ctx, pubID, localConnAddr)
}

func TestServiceProxyLoopbackAuthProxyProtoAndDoubleWhoIs(t *testing.T) {
	ctx := t.Context()
	fb := newFakeBackend()
	fb.mainStatus = NodeStatus{
		ControlURL: OfficialTailscaleControlURL,
		NodeID:     "node-acasa",
		DNSName:    "acasa.tailnet.ts.net",
	}

	var lc net.ListenConfig
	httpLn, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	httpAddr := httpLn.Addr().String()

	sfb := &serviceFakeBackend{fakeBackend: fb, ln: httpLn}
	p, err := New(Config{
		Mode:                  ModeTailscale,
		Backend:               sfb,
		HostTailscaledSockets: []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()

	if _, err := p.Connect(ctx, &v1alpha1.ConnectRequest{Settings: `{"use_services":true}`}); err != nil {
		t.Fatal(err)
	}
	waitStatusState(t, p, v1alpha1.State_STATE_READY)

	var gwHits atomic.Int64
	lastRef := make(chan string, 8)
	lastFwd := make(chan string, 8)
	var token remoteaccess.GatewayToken
	if err := token.Set("svc-gw-secret"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SetGatewayToken(ctx, &v1alpha1.SetGatewayTokenRequest{Token: "svc-gw-secret"}); err != nil {
		t.Fatal(err)
	}

	gwSock := startGatewayUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gwHits.Add(1)
		ref, ok := token.VerifyForwardHeaders(r.Header)
		if !ok {
			http.Error(w, "bad token", http.StatusForbidden)
			return
		}
		lastRef <- ref
		lastFwd <- r.Header.Get("X-Forwarded-For")
		_, _ = io.WriteString(w, "FROM-SERVICE")
	}))

	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "svc-photos", Name: "photos", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Target: gwSock, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatalf("Publish svc-photos: %v", err)
	}

	sendRaw := func(prefix []byte, rawHTTP string) (string, error) {
		var d net.Dialer
		conn, dErr := d.DialContext(ctx, "tcp", httpAddr)
		if dErr != nil {
			return "", dErr
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		// Match localConnAddr inside WhoIs map for valid/mismatched cases.
		localIP := conn.LocalAddr().String()
		fb.mu.Lock()
		if _, ok := fb.whoByAddr[localIP]; !ok {
			fb.whoByAddr[localIP] = WhoIsInfo{
				NodeID: "node-maria", UserID: "42", DisplayName: "Maria",
				ControlURL: OfficialTailscaleControlURL,
			}
		}
		fb.mu.Unlock()
		if _, wErr := conn.Write(prefix); wErr != nil {
			return "", wErr
		}
		if _, wErr := io.WriteString(conn, rawHTTP); wErr != nil {
			return "", wErr
		}
		resp, rErr := http.ReadResponse(bufio.NewReader(conn), nil)
		if rErr != nil {
			return "", rErr
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.Status + " " + string(body), nil
	}

	mariaSender := netip.MustParseAddrPort("100.64.0.42:40000")
	spoofSender := netip.MustParseAddrPort("100.64.0.99:40000")
	fb.whoByAddr[mariaSender.String()] = WhoIsInfo{
		NodeID: "node-maria", UserID: "42", DisplayName: "Maria",
		ControlURL: OfficialTailscaleControlURL,
	}
	fb.whoByAddr[spoofSender.String()] = WhoIsInfo{
		NodeID: "node-attacker", UserID: "99", DisplayName: "Eve",
		ControlURL: OfficialTailscaleControlURL,
	}

	// 1. Valid same-process loopback conn + single PROXY v2 + matching double-WhoIs.
	hdrMaria := buildProxyV2IPv4([4]byte{100, 64, 0, 42}, [4]byte{100, 64, 0, 1}, 40000, 443)
	res, err := sendRaw(hdrMaria, "GET / HTTP/1.1\r\nHost: photos.tailnet.ts.net\r\nConnection: close\r\n\r\n")
	if err != nil || !strings.HasPrefix(res, "200 OK") || !strings.Contains(res, "FROM-SERVICE") {
		t.Fatalf("valid service request got %q, err=%v", res, err)
	}
	ref := <-lastRef
	<-lastFwd
	idRes, err := p.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: "svc-photos", PeerRef: ref})
	if err != nil || idRes.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_USER || idRes.GetSubject() != "42" {
		t.Fatalf("IdentifyPeer(maria service) = %+v, err=%v", idRes, err)
	}

	// 2. Forwarding header on valid Service conn -> stripped, empty peer_ref.
	res, err = sendRaw(hdrMaria, "GET / HTTP/1.1\r\nHost: photos.tailnet.ts.net\r\nX-Forwarded-For: 203.0.113.1\r\nConnection: close\r\n\r\n")
	if err != nil || !strings.HasPrefix(res, "200 OK") {
		t.Fatalf("forwarded service request got %q, err=%v", res, err)
	}
	if fwdRef := <-lastRef; fwdRef != "" {
		t.Fatalf("forwarded service request got peer_ref=%q, want empty", fwdRef)
	}
	if fwdHdr := <-lastFwd; fwdHdr != "" {
		t.Fatalf("X-Forwarded-For leaked: %q", fwdHdr)
	}

	// 3. Mismatched double-WhoIs (spoofed sender IP) -> 403, gateway receives 0 hits!
	hitsBefore := gwHits.Load()
	hdrSpoof := buildProxyV2IPv4([4]byte{100, 64, 0, 99}, [4]byte{100, 64, 0, 1}, 40000, 443)
	res, err = sendRaw(hdrSpoof, "GET / HTTP/1.1\r\nHost: photos.tailnet.ts.net\r\nConnection: close\r\n\r\n")
	if err != nil || !strings.HasPrefix(res, "403 Forbidden") {
		t.Fatalf("spoofed double-WhoIs got %q, err=%v", res, err)
	}
	if gwHits.Load() != hitsBefore {
		t.Fatal("spoofed double-WhoIs reached gateway")
	}

	// 4. Missing PROXY header, malformed header, and smuggled second PROXY header rejected!
	if _, err := sendRaw(nil, "GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"); err == nil {
		t.Fatal("missing PROXY header was accepted")
	}
	if _, err := sendRaw([]byte("PROXY BAD\r\n"), "GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"); err == nil {
		t.Fatal("malformed PROXY header was accepted")
	}
	doubleHdr := append(append([]byte{}, hdrMaria...), hdrSpoof...)
	res, err = sendRaw(doubleHdr, "GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	if err == nil && strings.HasPrefix(res, "200 OK") {
		t.Fatalf("smuggled second PROXY header was accepted: %q", res)
	}
	if gwHits.Load() != hitsBefore {
		t.Fatal("invalid PROXY header request reached gateway")
	}

	// 5. TCP Service strips exactly one PROXY v2 header and pipes payload to Unix socket.
	tcpLn, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tcpAddr := tcpLn.Addr().String()
	tcpTarget := filepath.Join(t.TempDir(), "svc-tcp.sock")
	tcpBackendLn, err := lc.Listen(ctx, "unix", tcpTarget)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tcpBackendLn.Close() })
	gotPayload := make(chan string, 1)
	go func() {
		c, aErr := tcpBackendLn.Accept()
		if aErr != nil {
			return
		}
		defer func() { _ = c.Close() }()
		buf := make([]byte, 64)
		n, _ := c.Read(buf)
		gotPayload <- string(buf[:n])
		_, _ = io.WriteString(c, "ACK")
	}()

	sfb.ln = tcpLn
	if _, err := p.Publish(ctx, &v1alpha1.PublishRequest{
		Id: "svc-tcp", Name: "ssh", Protocol: v1alpha1.Protocol_PROTOCOL_TCP,
		Target: tcpTarget, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatalf("Publish svc-tcp: %v", err)
	}
	var d net.Dialer
	tc, err := d.DialContext(ctx, "tcp", tcpAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tc.Close() }()
	_ = tc.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = tc.Write(hdrMaria)
	_, _ = io.WriteString(tc, "HELLO-TCP")
	ack := make([]byte, 16)
	n, err := tc.Read(ack)
	if err != nil || string(ack[:n]) != "ACK" {
		t.Fatalf("TCP service ack = %q, err=%v", string(ack[:n]), err)
	}
	select {
	case got := <-gotPayload:
		if got != "HELLO-TCP" {
			t.Fatalf("TCP service payload = %q, want HELLO-TCP", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for TCP service payload")
	}

	// 6. TSNetBackend.WhoIsLocal refuses non-loopback addresses (fail closed).
	tsb, err := NewTSNetBackend(TSNetConfig{Mode: ModeTailscale, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tsb.WhoIsLocal(ctx, "svc-http", netip.MustParseAddrPort("100.64.0.7:12345")); err == nil {
		t.Fatal("TSNetBackend.WhoIsLocal accepted non-loopback address")
	}

	// 7. RegisterServicePeer still strips identity when PROXY sender is behind a subnet router.
	subnetSender := netip.MustParseAddrPort("192.168.1.50:55555")
	subnetLocal := netip.MustParseAddrPort("127.0.0.1:44444")
	fb.whoByAddr[subnetSender.String()] = WhoIsInfo{
		NodeID: "node-maria", UserID: "7", LoginName: "maria@example.org",
		ControlURL: OfficialTailscaleControlURL, ViaSubnetRouter: true,
	}
	fb.whoByAddr[subnetLocal.String()] = WhoIsInfo{
		NodeID: "node-maria", UserID: "7", LoginName: "maria@example.org",
		ControlURL: OfficialTailscaleControlURL,
	}
	if ref, err := p.RegisterServicePeer(ctx, "svc-photos", subnetSender, subnetLocal, http.Header{}); err != nil || ref != "" {
		t.Fatalf("subnet-routed PROXY sender got ref=%q err=%v, want empty ref", ref, err)
	}
}
