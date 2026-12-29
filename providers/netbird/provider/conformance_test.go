package provider

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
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

type breakableNetBirdBackend struct {
	mu           sync.Mutex
	connected    bool
	mgmtURL      string
	apps         map[string]string // pubID -> listener addr
	lastAddr     map[string]string
	peerByIP     map[netip.Addr]RemotePeerIdentity
	broken       atomic.Bool
	loseAnswer   atomic.Bool
	revokedGuest atomic.Bool
}

func newBreakableNetBirdBackend() *breakableNetBirdBackend {
	return &breakableNetBirdBackend{
		apps:     make(map[string]string),
		lastAddr: make(map[string]string),
		peerByIP: map[netip.Addr]RemotePeerIdentity{
			netip.MustParseAddr("127.0.0.1"): {PubKey: "guest-wg-pubkey-1", FQDN: "laptop.netbird.internal."},
			netip.MustParseAddr("127.0.0.2"): {PubKey: "other-wg-pubkey-2", FQDN: "phone.netbird.internal."},
		},
	}
}

func (b *breakableNetBirdBackend) ConnectMain(_ context.Context, mgmtURL, deviceName, _ string) (PeerInfo, error) {
	if b.broken.Load() {
		return PeerInfo{}, errors.New("netbird management unreachable")
	}
	b.mu.Lock()
	b.connected = true
	b.mgmtURL = mgmtURL
	b.mu.Unlock()
	if b.loseAnswer.Load() {
		return PeerInfo{}, errors.New("answer lost")
	}
	return PeerInfo{
		ManagementURL: mgmtURL,
		PubKey:        "acasa-main-pubkey-1",
		FQDN:          deviceName + ".netbird.internal.",
		IP:            "100.64.0.1",
	}, nil
}

func (b *breakableNetBirdBackend) DisconnectMain(context.Context) error {
	if b.broken.Load() {
		return errors.New("netbird management unreachable")
	}
	b.mu.Lock()
	b.connected = false
	clear(b.apps)
	b.mu.Unlock()
	if b.loseAnswer.Load() {
		return errors.New("answer lost")
	}
	return nil
}

func (b *breakableNetBirdBackend) StartAppPeer(ctx context.Context, pubID, deviceName string, proto v1alpha1.Protocol, aud v1alpha1.Audience, _ uint16, _ string) (PeerInfo, net.Listener, error) {
	if b.broken.Load() {
		return PeerInfo{}, nil, errors.New("netbird management unreachable")
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return PeerInfo{}, nil, err
	}
	addr := ln.Addr().String()
	b.mu.Lock()
	b.apps[pubID] = addr
	b.lastAddr[pubID] = addr
	mgmt := b.mgmtURL
	b.mu.Unlock()
	if b.loseAnswer.Load() {
		_ = ln.Close()
		return PeerInfo{}, nil, errors.New("answer lost")
	}
	info := PeerInfo{
		ManagementURL: mgmt,
		PubKey:        "app-pubkey-" + pubID,
		FQDN:          deviceName + ".netbird.internal.",
		IP:            "100.64.0.10",
	}
	if aud == v1alpha1.Audience_AUDIENCE_INTERNET {
		if proto == v1alpha1.Protocol_PROTOCOL_HTTP {
			info.PublicURL = "https://" + deviceName + ".netbird.cloud"
		} else {
			info.PublicURL = "tcp://" + deviceName + ".netbird.cloud:8080"
		}
	}
	return info, ln, nil
}

func (b *breakableNetBirdBackend) StopAppPeer(_ context.Context, pubID string) error {
	if b.broken.Load() {
		return errors.New("netbird management unreachable")
	}
	b.mu.Lock()
	delete(b.apps, pubID)
	b.mu.Unlock()
	if b.loseAnswer.Load() {
		return errors.New("answer lost")
	}
	return nil
}

func (b *breakableNetBirdBackend) PeerIdentityForIP(_ string, ip netip.Addr) (RemotePeerIdentity, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	id, ok := b.peerByIP[ip.Unmap()]
	return id, ok
}

func (b *breakableNetBirdBackend) hasPub(pubID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.apps[pubID]
	return ok
}

func (b *breakableNetBirdBackend) addrOrLast(pubID string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if addr := b.apps[pubID]; addr != "" {
		return addr
	}
	return b.lastAddr[pubID]
}

func newLocalClient(localIP string, timeout time.Duration) *http.Client {
	d := &net.Dialer{
		Timeout:   timeout,
		LocalAddr: &net.TCPAddr{IP: net.ParseIP(localIP)},
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext:       d.DialContext,
			DisableKeepAlives: true,
		},
	}
}

func runNetBirdConformance(t *testing.T, withAPIToken bool) {
	t.Helper()
	var cur *breakableNetBirdBackend
	var apiSrv *httptest.Server

	visitFrom := func(t *testing.T, pubID, localIP string, headers http.Header) error {
		t.Helper()
		addr := cur.addrOrLast(pubID)
		if addr == "" {
			return errors.New("publication has no address")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/", nil)
		if err != nil {
			return err
		}
		if headers != nil {
			req.Header = headers.Clone()
		}
		resp, err := newLocalClient(localIP, 500*time.Millisecond).Do(req)
		if err != nil {
			return err
		}
		return resp.Body.Close()
	}

	conformance.Run(t, func(t *testing.T) remoteaccess.Provider {
		cur = newBreakableNetBirdBackend()
		var apiURL, apiTok string
		if withAPIToken {
			apiSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if cur.broken.Load() || cur.loseAnswer.Load() {
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				if r.Header.Get("Authorization") != "Token ro-test-token" {
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				switch r.URL.Path {
				case "/api/peers":
					peers := []apiPeer{
						{
							ID:        "peer-1",
							IP:        "127.0.0.1",
							Name:      "laptop.netbird.internal",
							DNSLabel:  "laptop",
							Connected: !cur.revokedGuest.Load(),
							UserID:    "usr-maria-001",
						},
						{
							ID:        "peer-2",
							IP:        "127.0.0.2",
							Name:      "phone.netbird.internal",
							DNSLabel:  "phone",
							Connected: true,
							UserID:    "usr-maria-001",
						},
					}
					if q := r.URL.Query().Get("ip"); q != "" {
						var filtered []apiPeer
						for _, peer := range peers {
							if strings.Contains(peer.IP, q) {
								filtered = append(filtered, peer)
							}
						}
						peers = filtered
					}
					_ = json.NewEncoder(w).Encode(peers)
				case "/api/routes":
					_ = json.NewEncoder(w).Encode([]apiRoute{})
				case "/api/networks/routers":
					_ = json.NewEncoder(w).Encode([]apiNetworkRouter{})
				case "/api/users":
					_ = json.NewEncoder(w).Encode([]apiUser{
						{ID: "usr-maria-001", Name: "Maria", Email: "maria@example.internal"},
					})
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(apiSrv.Close)
			apiURL = apiSrv.URL
			apiTok = "ro-test-token"
		}

		p, err := New(Config{
			Backend:              cur,
			API:                  &HTTPManagementAPI{Client: &http.Client{Timeout: 2 * time.Second}},
			AllowInsecureURLs:    true,
			AllowUnknownSettings: true,
			AllowLoopbackPeers:   true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if withAPIToken {
			// Wrap provider so conformance's Connect(Settings: "{}") exercises API token mode.
			wp := &defaultSettingsProvider{
				Provider: p,
				settings: `{"management_url":"` + apiURL + `","api_url":"` + apiURL + `","api_token":"` + apiTok + `","confirm_immutable_user_ids":true}`,
			}
			t.Cleanup(func() {
				cur.broken.Store(false)
				cur.loseAnswer.Store(false)
				_ = p.Close()
			})
			return wp
		}
		t.Cleanup(func() {
			cur.broken.Store(false)
			cur.loseAnswer.Store(false)
			_ = p.Close()
		})
		return p
	}, &conformance.Guests{
		Visit: func(t *testing.T, _ *remoteaccess.Client, pubID string, headers http.Header) error {
			return visitFrom(t, pubID, "127.0.0.1", headers)
		},
		Dial: func(t *testing.T, _ *remoteaccess.Client, pubID string) (net.Conn, error) {
			addr := cur.addrOrLast(pubID)
			if addr == "" {
				return nil, errors.New("publication has no address")
			}
			d := net.Dialer{
				Timeout:   time.Second,
				LocalAddr: &net.TCPAddr{IP: net.ParseIP("127.0.0.1")},
			}
			return d.DialContext(t.Context(), "tcp", addr)
		},
		Revoke: func(*testing.T, *remoteaccess.Client) {
			if withAPIToken {
				// Revoke only on management API server (overlay peer stays connected),
				// proving live uncached API re-verification on IdentifyPeer.
				cur.revokedGuest.Store(true)
			} else {
				cur.mu.Lock()
				delete(cur.peerByIP, netip.MustParseAddr("127.0.0.1"))
				cur.mu.Unlock()
			}
		},
		OtherAddress: "127.0.0.2",
		VisitOther: func(t *testing.T, _ *remoteaccess.Client, pubID string) error {
			return visitFrom(t, pubID, "127.0.0.2", http.Header{})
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
		LocalAddress: func(*testing.T, string) string {
			return ""
		},
	})
}

type defaultSettingsProvider struct {
	*Provider
	settings string
}

func (d *defaultSettingsProvider) Connect(ctx context.Context, req *v1alpha1.ConnectRequest) (*v1alpha1.ConnectResponse, error) {
	if strings.TrimSpace(req.GetSettings()) == "{}" {
		return d.Provider.Connect(ctx, &v1alpha1.ConnectRequest{Settings: d.settings})
	}
	return d.Provider.Connect(ctx, req)
}

func TestConformanceNetBirdWithAPIToken(t *testing.T) {
	runNetBirdConformance(t, true)
}

func TestConformanceNetBirdWithoutAPIToken(t *testing.T) {
	runNetBirdConformance(t, false)
}
