package provider_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/providers/wireguard/provider"
	"github.com/acasaorg/acasa/sdk/remoteaccess"
	"github.com/acasaorg/acasa/sdk/remoteaccess/conformance"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// guest is a person with a phone and a laptop in the tunnel of a provider.
type guest struct {
	devices []*v1alpha1.Device
	phone   *http.Client
	laptop  *http.Client
	url     string // that the app had last
}

func (g *guest) setUp(t *testing.T, client *remoteaccess.Client, id string) {
	t.Helper()
	if g.phone != nil {
		return
	}
	for i, at := range []**http.Client{&g.phone, &g.laptop} {
		number := uint32(i) + 1
		made, err := client.MakeDevice(t.Context(), &v1alpha1.MakeDeviceRequest{Number: number})
		if err != nil {
			t.Fatal(err)
		}
		g.devices = append(g.devices, &v1alpha1.Device{Subject: made.GetSubject(), Number: number, PublicationIds: []string{id}})
		*at = newClientFromSettings(t, made.GetSettings())
	}
	if _, err := client.SetDevices(t.Context(), &v1alpha1.SetDevicesRequest{Devices: g.devices}); err != nil {
		t.Fatal(err)
	}
}

// find returns the address of the app, or its last one once it is stopped. The
// tunnel doesn't say no, so then nobody waits long for it.
func (g *guest) find(t *testing.T, client *remoteaccess.Client, id string) (context.Context, context.CancelFunc) {
	t.Helper()
	g.setUp(t, client, id)
	stream, err := client.WatchStatus(t.Context(), &v1alpha1.WatchStatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	now, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	for _, app := range now.GetPublications() {
		if app.GetId() == id && len(app.GetUrls()) > 0 {
			g.url = app.GetUrls()[0]
			return context.WithTimeout(t.Context(), 2*time.Second)
		}
	}
	return context.WithTimeout(t.Context(), 500*time.Millisecond)
}

func (g *guest) visit(t *testing.T, client *remoteaccess.Client, id string, from **http.Client, headers http.Header) error {
	t.Helper()
	ctx, cancel := g.find(t, client, id)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.url, nil)
	if err != nil {
		return err
	}
	req.Header = headers.Clone()
	res, err := (*from).Do(req)
	if err != nil {
		return err
	}
	return res.Body.Close()
}

func TestConformance(t *testing.T) {
	var g *guest // of the newest provider
	conformance.Run(t, func(t *testing.T) remoteaccess.Provider {
		t.Helper()
		g = &guest{}
		p, err := provider.New(provider.Config{
			DefaultEndpoint: "127.0.0.1",
			DefaultPort:     0,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = p.Close() })
		return p
	}, &conformance.Guests{
		Visit: func(t *testing.T, client *remoteaccess.Client, id string, headers http.Header) error {
			t.Helper()
			return g.visit(t, client, id, &g.phone, headers)
		},
		Dial: func(t *testing.T, client *remoteaccess.Client, id string) (net.Conn, error) {
			t.Helper()
			ctx, cancel := g.find(t, client, id)
			defer cancel()
			app, err := url.Parse(g.url)
			if err != nil {
				return nil, err
			}
			address := app.Host
			if app.Port() == "" {
				address += ":80"
			}
			return g.phone.Transport.(*http.Transport).DialContext(ctx, "tcp", address)
		},
		Revoke: func(t *testing.T, client *remoteaccess.Client) {
			t.Helper()
			if _, err := client.SetDevices(t.Context(), &v1alpha1.SetDevicesRequest{Devices: g.devices[1:]}); err != nil {
				t.Fatal(err)
			}
		},
		OtherAddress: "10.199.0.2", // of the laptop
		VisitOther: func(t *testing.T, client *remoteaccess.Client, id string) error {
			t.Helper()
			return g.visit(t, client, id, &g.laptop, http.Header{})
		},
		NothingOutside: "the tunnel runs inside the provider, and there is no server of the network",
	})
}

func startProviderServer(t *testing.T, p *provider.Provider) *remoteaccess.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	socket := filepath.Join(t.TempDir(), "wireguard.sock")
	ln, err := remoteaccess.ListenUnix(ctx, socket, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	remoteaccess.Register(srv, p)
	go func() { _ = srv.Serve(ln) }()
	client, err := remoteaccess.DialUnix(ctx, socket)
	if err != nil {
		srv.Stop()
		_ = ln.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = client.Close()
		srv.Stop()
		_ = ln.Close()
	})
	return client
}

type seenRequest struct {
	Token   string            `json:"token"`
	PeerRef string            `json:"peer_ref"`
	Headers map[string]string `json:"headers"`
	App     string            `json:"app"`
}

func startMockAppGateway(t *testing.T, appName string) (string, func() (seenRequest, bool)) {
	t.Helper()
	socket := filepath.Join(t.TempDir(), appName+".sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu   sync.Mutex
		last seenRequest
		seen bool
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		hdrs := map[string]string{}
		for k := range r.Header {
			hdrs[strings.ToLower(k)] = r.Header.Get(k)
		}
		rec := seenRequest{
			Token:   r.Header.Get(remoteaccess.HeaderGatewayToken),
			PeerRef: r.Header.Get(remoteaccess.HeaderPeerRef),
			Headers: hdrs,
			App:     appName,
		}
		mu.Lock()
		last = rec
		seen = true
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rec)
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return socket, func() (seenRequest, bool) {
		mu.Lock()
		defer mu.Unlock()
		return last, seen
	}
}

func newClientFromSettings(t *testing.T, settings string) *http.Client {
	t.Helper()
	v := map[string]string{}
	for line := range strings.Lines(settings) {
		if k, val, ok := strings.Cut(strings.TrimSpace(line), " = "); ok {
			v[k] = val
		}
	}
	toHex := func(text string) string {
		raw, err := base64.StdEncoding.DecodeString(text)
		if err != nil {
			t.Fatalf("decode key: %v", err)
		}
		return hex.EncodeToString(raw)
	}
	addrPrefix, err := netip.ParsePrefix(v["Address"])
	if err != nil {
		t.Fatalf("parse Address %q: %v", v["Address"], err)
	}
	tun, ns, err := netstack.CreateNetTUN([]netip.Addr{addrPrefix.Addr()}, nil, 1280)
	if err != nil {
		t.Fatalf("CreateNetTUN: %v", err)
	}
	wg := device.NewDevice(tun, conn.NewDefaultBind(), &device.Logger{
		Verbosef: device.DiscardLogf,
		Errorf:   device.DiscardLogf,
	})
	t.Cleanup(wg.Close)
	ipc := fmt.Sprintf("private_key=%s\npublic_key=%s\nendpoint=%s\nallowed_ip=%s\n",
		toHex(v["PrivateKey"]), toHex(v["PublicKey"]), v["Endpoint"], v["AllowedIPs"])
	if err := wg.IpcSet(ipc); err != nil {
		t.Fatalf("IpcSet: %v", err)
	}
	if err := wg.Up(); err != nil {
		t.Fatalf("wg.Up: %v", err)
	}
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext:       ns.DialContext,
		},
	}
}

func waitForURLs(t *testing.T, client *remoteaccess.Client, pubID string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stream, err := client.WatchStatus(ctx, &v1alpha1.WatchStatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for {
		msg, err := stream.Recv()
		if err != nil {
			t.Fatalf("WatchStatus ended before %s was ready: %v", pubID, err)
		}
		for _, pub := range msg.GetPublications() {
			if pub.GetId() == pubID && pub.GetState() == v1alpha1.State_STATE_READY && len(pub.GetUrls()) > 0 {
				return pub.GetUrls()[0]
			}
		}
	}
}

func doGet(t *testing.T, client *http.Client, rawURL string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	return client.Do(req)
}

func TestTwoDevicesIsolationRevocationAndHeaderStripping(t *testing.T) {
	p, err := provider.New(provider.Config{
		DefaultEndpoint: "127.0.0.1",
		DefaultPort:     0,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	client := startProviderServer(t, p)

	if _, err := client.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: `{}`}); err != nil {
		t.Fatal(err)
	}

	photosSock, _ := startMockAppGateway(t, "photos")
	notesSock, _ := startMockAppGateway(t, "notes")

	for _, pub := range []struct{ id, sock string }{
		{"photos", photosSock},
		{"notes", notesSock},
	} {
		if _, err := client.Publish(t.Context(), &v1alpha1.PublishRequest{
			Id:       pub.id,
			Name:     pub.id,
			Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
			Target:   pub.sock,
			Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
		}); err != nil {
			t.Fatal(err)
		}
	}
	photosURL := waitForURLs(t, client, "photos")
	notesURL := waitForURLs(t, client, "notes")

	devA, err := client.MakeDevice(t.Context(), &v1alpha1.MakeDeviceRequest{Number: 1})
	if err != nil {
		t.Fatal(err)
	}
	devB, err := client.MakeDevice(t.Context(), &v1alpha1.MakeDeviceRequest{Number: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.SetDevices(t.Context(), &v1alpha1.SetDevicesRequest{
		Devices: []*v1alpha1.Device{
			{Subject: devA.GetSubject(), Number: 1, PublicationIds: []string{"photos"}},
			{Subject: devB.GetSubject(), Number: 2, PublicationIds: []string{"notes"}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	phoneA := newClientFromSettings(t, devA.GetSettings())
	phoneB := newClientFromSettings(t, devB.GetSettings())

	// Before SetGatewayToken, forwarding must be refused with 503.
	resp, err := doGet(t, phoneA, photosURL)
	if err != nil {
		t.Fatalf("phoneA before token: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 before SetGatewayToken, got %d", resp.StatusCode)
	}

	gwToken := rand.Text()
	if _, err := client.SetGatewayToken(t.Context(), &v1alpha1.SetGatewayTokenRequest{Token: gwToken}); err != nil {
		t.Fatal(err)
	}

	// Phone A reaches photos; forged identity/forwarding headers must be stripped.
	reqA, err := http.NewRequestWithContext(t.Context(), http.MethodGet, photosURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	reqA.Header.Set("X-Forwarded-For", "1.2.3.4")
	reqA.Header.Set("Forwarded", "for=1.2.3.4")
	reqA.Header.Set("Remote-User-Id", "admin")
	reqA.Header.Set(remoteaccess.HeaderGatewayToken, "forged-token")
	reqA.Header.Set(remoteaccess.HeaderPeerRef, "forged-ref")

	resp, err = phoneA.Do(reqA)
	if err != nil {
		t.Fatalf("phoneA -> photos failed: %v", err)
	}
	var gotA seenRequest
	if err := json.NewDecoder(resp.Body).Decode(&gotA); err != nil {
		_ = resp.Body.Close()
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || gotA.App != "photos" {
		t.Fatalf("phoneA -> photos unexpected response: %d %+v", resp.StatusCode, gotA)
	}
	if gotA.Token != gwToken {
		t.Fatalf("gateway token mismatch: got %q, want %q", gotA.Token, gwToken)
	}
	if gotA.PeerRef == "" || gotA.PeerRef == "forged-ref" {
		t.Fatalf("unexpected peer_ref: %q", gotA.PeerRef)
	}
	for _, h := range []string{"x-forwarded-for", "forwarded", "remote-user-id"} {
		if gotA.Headers[h] != "" {
			t.Errorf("forged header %s survived: %q", h, gotA.Headers[h])
		}
	}

	idA, err := client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{
		PublicationId: "photos", PeerRef: gotA.PeerRef,
	})
	if err != nil {
		t.Fatal(err)
	}
	if idA.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE ||
		idA.GetSubject() != devA.GetSubject() ||
		idA.GetRealm() != p.Realm() {
		t.Fatalf("unexpected IdentifyPeer for phoneA: %v", idA)
	}

	// Phone A must not reach notes.
	shortClientA := &http.Client{Timeout: 800 * time.Millisecond, Transport: phoneA.Transport}
	if badResp, err := doGet(t, shortClientA, notesURL); err == nil {
		_ = badResp.Body.Close()
		t.Fatal("phoneA reached notes, which it may not use")
	}

	// Phone B reaches notes and is identified as Phone B.
	resp, err = doGet(t, phoneB, notesURL)
	if err != nil {
		t.Fatalf("phoneB -> notes failed: %v", err)
	}
	var gotB seenRequest
	if err := json.NewDecoder(resp.Body).Decode(&gotB); err != nil {
		_ = resp.Body.Close()
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if gotB.App != "notes" || gotB.Token != gwToken {
		t.Fatalf("phoneB -> notes unexpected: %+v", gotB)
	}
	idB, err := client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{
		PublicationId: "notes", PeerRef: gotB.PeerRef,
	})
	if err != nil {
		t.Fatal(err)
	}
	if idB.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE || idB.GetSubject() != devB.GetSubject() {
		t.Fatalf("unexpected IdentifyPeer for phoneB: %v", idB)
	}

	// Phone B must not reach photos.
	shortClientB := &http.Client{Timeout: 800 * time.Millisecond, Transport: phoneB.Transport}
	if badResp, err := doGet(t, shortClientB, photosURL); err == nil {
		_ = badResp.Body.Close()
		t.Fatal("phoneB reached photos, which it may not use")
	}

	// Removing Phone A cuts off access immediately and invalidates its peerRef.
	if _, err := client.SetDevices(t.Context(), &v1alpha1.SetDevicesRequest{
		Devices: []*v1alpha1.Device{
			{Subject: devB.GetSubject(), Number: 2, PublicationIds: []string{"notes"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if badResp, err := doGet(t, shortClientA, photosURL); err == nil {
		_ = badResp.Body.Close()
		t.Fatal("removed phoneA still reached photos")
	}
	idAAfter, err := client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{
		PublicationId: "photos", PeerRef: gotA.PeerRef,
	})
	if err != nil {
		t.Fatal(err)
	}
	if idAAfter.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Fatalf("removed phoneA peerRef still identified: %v", idAAfter)
	}
}

func TestServerKeyPersistenceAndReachabilityCheck(t *testing.T) {
	dir := t.TempDir()
	p1, err := provider.New(provider.Config{StateDir: dir, DefaultEndpoint: "vpn.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p1.Close() }()
	info, err := os.Stat(filepath.Join(dir, "server.key"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("server.key stat = %v, %v; want mode 0600", info, err)
	}

	p2, err := provider.New(provider.Config{StateDir: dir, DefaultEndpoint: "vpn.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p2.Close() }()
	if p1.Realm() != p2.Realm() {
		t.Fatalf("realm changed across restart: %q != %q", p1.Realm(), p2.Realm())
	}

	// Failing external UDP reachability check refuses Connect and marks FAILED.
	p3, err := provider.New(provider.Config{
		DefaultEndpoint: "vpn.example.com",
		DefaultPort:     0,
		ReachabilityCheck: func(context.Context, string, uint16) error {
			return errors.New("port closed")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p3.Close() }()
	client := startProviderServer(t, p3)
	_, err = client.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: `{}`})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("expected FailedPrecondition, got %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	stream, err := client.WatchStatus(ctx, &v1alpha1.WatchStatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if snap.GetState() != v1alpha1.State_STATE_FAILED || snap.GetErrorCode() != "port_unreachable" {
		t.Fatalf("unexpected status after failed reachability check: %v", snap)
	}
}

func TestReachabilityFailureStopsActiveTunnelAndPublications(t *testing.T) {
	var (
		mu   sync.Mutex
		fail bool
	)
	p, err := provider.New(provider.Config{
		DefaultEndpoint: "127.0.0.1",
		DefaultPort:     0,
		ReachabilityCheck: func(context.Context, string, uint16) error {
			mu.Lock()
			defer mu.Unlock()
			if fail {
				return errors.New("port closed")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	client := startProviderServer(t, p)

	if _, err := client.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: `{}`}); err != nil {
		t.Fatal(err)
	}
	sock, _ := startMockAppGateway(t, "app")
	if _, err := client.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "app", Name: "app", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Target: sock, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}
	_ = waitForURLs(t, client, "app")

	mu.Lock()
	fail = true
	mu.Unlock()
	if _, err := client.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: `{}`}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("expected FailedPrecondition, got %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	stream, err := client.WatchStatus(ctx, &v1alpha1.WatchStatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if snap.GetState() != v1alpha1.State_STATE_FAILED || snap.GetErrorCode() != "port_unreachable" {
		t.Fatalf("unexpected provider state: %v", snap)
	}
	for _, pub := range snap.GetPublications() {
		if pub.GetState() == v1alpha1.State_STATE_READY || len(pub.GetUrls()) > 0 {
			t.Fatalf("publication remained READY with URLs after failed Connect: %v", pub)
		}
	}
}

func TestTCPUpdateClosesActiveConnection(t *testing.T) {
	p, err := provider.New(provider.Config{DefaultEndpoint: "127.0.0.1", DefaultPort: 0})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	client := startProviderServer(t, p)

	if _, err := client.SetGatewayToken(t.Context(), &v1alpha1.SetGatewayTokenRequest{Token: rand.Text()}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: `{}`}); err != nil {
		t.Fatal(err)
	}

	startEcho := func(name string) string {
		sock := filepath.Join(t.TempDir(), name+".sock")
		var lc net.ListenConfig
		ln, err := lc.Listen(t.Context(), "unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go func(conn net.Conn) {
					defer func() { _ = conn.Close() }()
					_, _ = conn.Write([]byte(name + "\n"))
					buf := make([]byte, 64)
					for {
						if _, err := conn.Read(buf); err != nil {
							return
						}
					}
				}(c)
			}
		}()
		return sock
	}

	oldSock := startEcho("old")
	newSock := startEcho("new")
	if _, err := client.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "tcpapp", Name: "tcpapp", Protocol: v1alpha1.Protocol_PROTOCOL_TCP,
		Port: 9000, Target: oldSock, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}
	rawURL := waitForURLs(t, client, "tcpapp")
	addrPort := strings.TrimPrefix(rawURL, "tcp://")

	dev, err := client.MakeDevice(t.Context(), &v1alpha1.MakeDeviceRequest{Number: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.SetDevices(t.Context(), &v1alpha1.SetDevicesRequest{
		Devices: []*v1alpha1.Device{{Subject: dev.GetSubject(), Number: 1, PublicationIds: []string{"tcpapp"}}},
	}); err != nil {
		t.Fatal(err)
	}
	httpCli := newClientFromSettings(t, dev.GetSettings())
	dial := httpCli.Transport.(*http.Transport).DialContext
	conn, err := dial(t.Context(), "tcp", addrPort)
	if err != nil {
		t.Fatalf("dial old tcpapp: %v", err)
	}
	defer func() { _ = conn.Close() }()
	buf := make([]byte, 16)
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	n, err := conn.Read(buf)
	if err != nil || string(buf[:n]) != "old\n" {
		t.Fatalf("expected old greeting, got %q %v", string(buf[:n]), err)
	}

	// Re-publishing with a new target must close the active TCP session.
	if _, err := client.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "tcpapp", Name: "tcpapp", Protocol: v1alpha1.Protocol_PROTOCOL_TCP,
		Port: 9000, Target: newSock, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Read(buf); err == nil {
		t.Fatal("active TCP connection stayed open after target update")
	}
}

func TestConcurrentLifecycleUnderRace(t *testing.T) {
	p, err := provider.New(provider.Config{DefaultEndpoint: "127.0.0.1", DefaultPort: 0})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	client := startProviderServer(t, p)
	sock, _ := startMockAppGateway(t, "race")

	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 5 {
				if i%2 == 0 {
					_, _ = client.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: `{}`})
				} else {
					_, _ = client.Disconnect(t.Context(), &v1alpha1.DisconnectRequest{})
				}
			}
		}()
	}
	for i := range 3 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			pubID := fmt.Sprintf("app-%d", id)
			for j := range 5 {
				_, _ = client.Publish(t.Context(), &v1alpha1.PublishRequest{
					Id: pubID, Name: pubID, Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
					Port: uint32(8000 + id*10 + j%2), Target: sock,
					Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
				})
			}
			_, _ = client.Unpublish(t.Context(), &v1alpha1.UnpublishRequest{Id: pubID})
		}(i)
	}
	wg.Wait()
}
