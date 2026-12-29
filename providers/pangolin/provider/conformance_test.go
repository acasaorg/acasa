package provider

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	"github.com/acasaorg/acasa/sdk/remoteaccess/conformance"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

type breakableResource struct {
	id        string
	protocol  v1alpha1.Protocol
	audience  v1alpha1.Audience
	localPort uint16
	url       string
}

// breakablePangolinAPI simulates a Pangolin control plane + Newt site for the
// conformance.Guests suite: live API access checks, Break/LoseAnswer fault
// injection, and real loopback forwarding through the provider's LocalPeerAuth
// listeners.
type breakablePangolinAPI struct {
	mu          sync.Mutex
	connected   bool
	resources   map[string]breakableResource
	lastPort    map[string]uint16
	lastProto   map[string]v1alpha1.Protocol
	revokedAddr map[netip.Addr]bool
	broken      atomic.Bool
	loseAnswer  atomic.Bool
}

func newBreakablePangolinAPI() *breakablePangolinAPI {
	return &breakablePangolinAPI{
		resources:   make(map[string]breakableResource),
		lastPort:    make(map[string]uint16),
		lastProto:   make(map[string]v1alpha1.Protocol),
		revokedAddr: make(map[netip.Addr]bool),
	}
}

func (b *breakablePangolinAPI) Connect(context.Context, string, string, string, string, string) (string, error) {
	if b.broken.Load() {
		return "", errors.New("pangolin unreachable")
	}
	b.mu.Lock()
	b.connected = true
	b.mu.Unlock()
	if b.loseAnswer.Load() {
		return "", errors.New("answer lost")
	}
	return "1.22.2", nil
}

func (b *breakablePangolinAPI) Disconnect(context.Context) error {
	if b.broken.Load() {
		return errors.New("pangolin unreachable")
	}
	b.mu.Lock()
	b.connected = false
	clear(b.resources)
	b.mu.Unlock()
	if b.loseAnswer.Load() {
		return errors.New("answer lost")
	}
	return nil
}

func (b *breakablePangolinAPI) EnsureResource(_ context.Context, pubID, name string, proto v1alpha1.Protocol, aud v1alpha1.Audience, localPort uint16) (ResourceStatus, error) {
	if b.broken.Load() {
		return ResourceStatus{}, errors.New("pangolin unreachable")
	}
	res := breakableResource{
		id:        "res-" + pubID,
		protocol:  proto,
		audience:  aud,
		localPort: localPort,
		url:       "https://" + name + ".example.internal",
	}
	b.mu.Lock()
	b.resources[pubID] = res
	b.lastPort[pubID] = localPort
	b.lastProto[pubID] = proto
	b.mu.Unlock()
	if b.loseAnswer.Load() {
		return ResourceStatus{}, errors.New("answer lost")
	}
	return ResourceStatus{ResourceID: res.id, URL: res.url}, nil
}

func (b *breakablePangolinAPI) DeleteResource(_ context.Context, pubID, _ string) error {
	if b.broken.Load() {
		return errors.New("pangolin unreachable")
	}
	b.mu.Lock()
	delete(b.resources, pubID)
	b.mu.Unlock()
	if b.loseAnswer.Load() {
		return errors.New("answer lost")
	}
	return nil
}

func (b *breakablePangolinAPI) VerifyAccess(_ context.Context, _, resourceID string, localPort uint16, userID string, clientAddr netip.Addr) (AccessCheck, error) {
	if b.broken.Load() || b.loseAnswer.Load() {
		return AccessCheck{}, errors.New("pangolin API unavailable")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.connected || b.revokedAddr[clientAddr.Unmap()] {
		return AccessCheck{Allowed: false}, nil
	}
	if userID != "usr-maria-01" {
		return AccessCheck{Allowed: false}, nil
	}
	matched := 0
	onlyExpected := false
	for _, res := range b.resources {
		if res.localPort == localPort {
			matched++
			if res.id == resourceID && res.protocol == v1alpha1.Protocol_PROTOCOL_HTTP && res.audience == v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK {
				onlyExpected = true
			}
		}
	}
	if matched != 1 || !onlyExpected {
		return AccessCheck{Allowed: true, OnlyExpectedPrivate: false}, nil
	}
	return AccessCheck{
		Allowed:             true,
		OnlyExpectedPrivate: true,
		NativeAccount:       true,
		DisplayName:         "Maria",
		Email:               "maria@example.internal",
	}, nil
}

func (b *breakablePangolinAPI) hasPub(pubID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.resources[pubID]
	return ok
}

func (b *breakablePangolinAPI) localAddr(pubID string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if res, ok := b.resources[pubID]; ok && res.localPort != 0 {
		return fmt.Sprintf("127.0.0.1:%d", res.localPort)
	}
	return ""
}

func (b *breakablePangolinAPI) addrAndProto(pubID string) (string, v1alpha1.Protocol) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if res, ok := b.resources[pubID]; ok && res.localPort != 0 {
		return fmt.Sprintf("127.0.0.1:%d", res.localPort), res.protocol
	}
	if port := b.lastPort[pubID]; port != 0 {
		return fmt.Sprintf("127.0.0.1:%d", port), b.lastProto[pubID]
	}
	return "", v1alpha1.Protocol_PROTOCOL_UNSPECIFIED
}

// injectNewtHeaders models how Newt forwards an incoming HTTP request to the
// local target port: it keeps other visitor headers, overwrites X-Real-Ip and
// Remote-* with what Newt believes about the tunnel peer, and appends the
// tunnel address to X-Forwarded-For if present.
func injectNewtHeaders(dst http.Header, tunnelAddr string) {
	dst.Set("X-Real-Ip", tunnelAddr)
	if existing := dst.Values("X-Forwarded-For"); len(existing) > 0 {
		dst.Set("X-Forwarded-For", strings.Join(existing, ", ")+", "+tunnelAddr)
	}
	dst.Set("Remote-User-Id", "usr-maria-01")
	dst.Set("Remote-Name", "Maria")
	dst.Set("Remote-Email", "maria@example.internal")
}

// dialNewtHTTP opens a loopback connection to addr and injects Newt's headers
// into the first HTTP/1.1 request (such as a WebSocket upgrade), then pipes
// both directions transparently.
func dialNewtHTTP(ctx context.Context, addr, tunnelAddr string) (net.Conn, error) {
	var d net.Dialer
	d.Timeout = time.Second
	raw, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	guestSide, proxySide := net.Pipe()
	go func() {
		defer func() {
			_ = raw.Close()
			_ = proxySide.Close()
		}()
		br := bufio.NewReader(proxySide)
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		injectNewtHeaders(req.Header, tunnelAddr)
		if err := req.Write(raw); err != nil {
			return
		}
		done := make(chan struct{}, 2)
		go func() {
			_, _ = io.Copy(raw, br)
			_ = raw.Close()
			done <- struct{}{}
		}()
		go func() {
			_, _ = io.Copy(proxySide, raw)
			_ = proxySide.Close()
			done <- struct{}{}
		}()
		<-done
	}()
	return guestSide, nil
}

func TestConformancePangolin(t *testing.T) {
	const (
		guestAddr = "10.77.0.10"
		otherAddr = "10.77.0.20"
	)
	var cur *breakablePangolinAPI

	visitAs := func(t *testing.T, pubID, tunnelAddr string, headers http.Header) error {
		t.Helper()
		addr, _ := cur.addrAndProto(pubID)
		if addr == "" {
			return errors.New("publication has no address")
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/", nil)
		if err != nil {
			return err
		}
		if headers != nil {
			req.Header = headers.Clone()
		}
		injectNewtHeaders(req.Header, tunnelAddr)
		client := &http.Client{
			Timeout: time.Second,
			Transport: &http.Transport{
				DisableKeepAlives: true,
			},
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		return resp.Body.Close()
	}

	conformance.Run(t, func(t *testing.T) remoteaccess.Provider {
		cur = newBreakablePangolinAPI()
		p, err := New(Config{
			API:                    cur,
			AllowInsecureServerURL: true,
			AllowUnknownSettings:   true,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			cur.broken.Store(false)
			cur.loseAnswer.Store(false)
			_, _ = p.Disconnect(context.Background(), &v1alpha1.DisconnectRequest{})
		})
		return p
	}, &conformance.Guests{
		Visit: func(t *testing.T, _ *remoteaccess.Client, pubID string, headers http.Header) error {
			return visitAs(t, pubID, guestAddr, headers)
		},
		Dial: func(t *testing.T, _ *remoteaccess.Client, pubID string) (net.Conn, error) {
			addr, proto := cur.addrAndProto(pubID)
			if addr == "" {
				return nil, errors.New("publication has no address")
			}
			if proto == v1alpha1.Protocol_PROTOCOL_HTTP {
				return dialNewtHTTP(t.Context(), addr, guestAddr)
			}
			var d net.Dialer
			d.Timeout = time.Second
			return d.DialContext(t.Context(), "tcp", addr)
		},
		Revoke: func(*testing.T, *remoteaccess.Client) {
			cur.mu.Lock()
			cur.revokedAddr[netip.MustParseAddr(guestAddr)] = true
			cur.mu.Unlock()
		},
		OtherAddress: otherAddr,
		VisitOther: func(t *testing.T, _ *remoteaccess.Client, pubID string) error {
			return visitAs(t, pubID, otherAddr, nil)
		},
		Break: func(*testing.T) func() {
			cur.broken.Store(true)
			return func() { cur.broken.Store(false) }
		},
		LoseAnswer: func(*testing.T) func() {
			cur.loseAnswer.Store(true)
			return func() { cur.loseAnswer.Store(false) }
		},
		Exists: func(_ *testing.T, pubID string) bool {
			return cur.hasPub(pubID)
		},
		LocalAddress: func(_ *testing.T, pubID string) string {
			return cur.localAddr(pubID)
		},
	})
}
