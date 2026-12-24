package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/acasaorg/acasa/internal/network"
)

func TestHostNetwork(t *testing.T) {
	s, ana, ion, _ := family(t)

	// Unauthenticated callers are refused.
	if a := s.send(request{method: http.MethodGet, path: "/api/v1/network"}); a.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: %d %s", a.Code, a.Body)
	}
	// Members are refused; host network details are for admins only.
	if a := s.send(request{method: http.MethodGet, path: "/api/v1/network", token: ion}); a.Code != http.StatusForbidden {
		t.Fatalf("member: %d %s", a.Code, a.Body)
	}

	a := s.send(request{method: http.MethodGet, path: "/api/v1/network", token: ana})
	if a.Code != http.StatusOK {
		t.Fatalf("admin: %d %s", a.Code, a.Body)
	}
	var got HostNetwork
	if err := json.Unmarshal(a.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode %s: %v", a.Body, err)
	}
	if got.Interfaces == nil || got.Gateways == nil || got.DNS == nil || got.SearchDomains == nil {
		t.Errorf("lists must never be null: %s", a.Body)
	}
}

func TestHostNetworkWireShapeAndErrors(t *testing.T) {
	s, ana, _, _ := family(t)
	speed := 2500
	mux := http.NewServeMux()
	Register(mux, Services{
		Accounts: s.routes.Accounts,
		Network: func(context.Context) (network.Status, error) {
			return network.Status{
				Interfaces: []network.Interface{
					{
						Name:      "enp3s0",
						Kind:      "ethernet",
						State:     "up",
						LinkUp:    true,
						MAC:       "aa:bb:cc:dd:ee:ff",
						MTU:       1500,
						SpeedMbps: &speed,
						IPv4:      []netip.Prefix{netip.MustParsePrefix("192.168.1.50/24")},
						IPv6:      []netip.Prefix{},
					},
					{
						// Unknown optional fields (MTU 0, nil speed, empty MAC) must be omitted, not 0.
						Name:   "wg0",
						Kind:   "wireguard",
						State:  "unknown",
						LinkUp: true,
					},
				},
				Gateways: []network.Gateway{
					{Family: "ipv4", Address: netip.MustParseAddr("192.168.1.1"), Interface: "enp3s0", Metric: 3_000_000_000},
				},
				DNS:           []netip.Addr{netip.MustParseAddr("1.1.1.1")},
				SearchDomains: []string{},
			}, nil
		},
	})

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/network", nil)
	req.Header.Set("Authorization", "Bearer "+ana)
	rec := httptest.NewRecorder()
	Protect(mux).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}

	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw: %v", err)
	}
	for _, omitted := range []string{"hostname", "mdns_hostname"} {
		if _, exists := raw[omitted]; exists {
			t.Errorf("empty %q should be omitted: %s", omitted, rec.Body)
		}
	}
	ifaces, _ := raw["interfaces"].([]any)
	if len(ifaces) != 2 {
		t.Fatalf("interfaces = %v", raw["interfaces"])
	}
	eth := ifaces[0].(map[string]any)
	if eth["mtu"] != float64(1500) || eth["speed_mbps"] != float64(2500) {
		t.Errorf("eth = %v", eth)
	}
	if v6, ok := eth["ipv6"].([]any); !ok || len(v6) != 0 {
		t.Errorf("eth ipv6 should be []: %v", eth["ipv6"])
	}
	wg := ifaces[1].(map[string]any)
	for _, omitted := range []string{"mac", "mtu", "speed_mbps"} {
		if _, exists := wg[omitted]; exists {
			t.Errorf("unknown wg0 %q should be omitted: %v", omitted, wg)
		}
	}
	if v4, ok := wg["ipv4"].([]any); !ok || len(v4) != 0 {
		t.Errorf("wg0 ipv4 should be []: %v", wg["ipv4"])
	}
	gateways := raw["gateways"].([]any)
	gw := gateways[0].(map[string]any)
	if gw["metric"] != float64(3_000_000_000) {
		t.Errorf("high uint32 metric = %v, want 3000000000", gw["metric"])
	}

	// Verify unexpected errors become structured problem responses.
	errMux := http.NewServeMux()
	Register(errMux, Services{
		Accounts: s.routes.Accounts,
		Network:  func(context.Context) (network.Status, error) { return network.Status{}, errors.New("boom") },
	})
	errReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/network", nil)
	errReq.Header.Set("Authorization", "Bearer "+ana)
	errRec := httptest.NewRecorder()
	Protect(errMux).ServeHTTP(errRec, errReq)
	if errRec.Code != http.StatusInternalServerError {
		t.Fatalf("error status = %d: %s", errRec.Code, errRec.Body)
	}
}
