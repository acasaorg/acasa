package wireguard

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"testing"
)

type fakeProber struct {
	err error
}

func (f fakeProber) ProbeUDP(_ context.Context, _ string) error { return f.err }

func extractPrivateKey(t *testing.T, settings string) string {
	t.Helper()
	for _, line := range strings.Split(settings, "\n") {
		if k, ok := strings.CutPrefix(line, "PrivateKey = "); ok {
			return strings.TrimSpace(k)
		}
	}
	t.Fatalf("PrivateKey line missing from settings")
	return ""
}

func TestWireGuardMakeDeviceRedactionAndStatelessness(t *testing.T) {
	caps := GetCapabilities()
	if caps.Provider != "wireguard" || !caps.ManagesDevices || !caps.SharesSingleApps || caps.ProvidesHTTPS {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}

	// Non-RFC1918 tunnel prefix or routing loop (endpoint inside prefix) MUST fail!
	for _, badPrefix := range []string{"8.8.0.0/16", "127.0.0.0/16", "169.254.0.0/16", "224.0.0.0/16", "10.200.0.0/24"} {
		if _, err := NewProvider(Config{TunnelPrefix: netip.MustParsePrefix(badPrefix), ExternalEndpoint: "home.example.org:51820"}); !errors.Is(err, ErrInvalidConfig) {
			t.Fatalf("bad TunnelPrefix %s err = %v, want ErrInvalidConfig", badPrefix, err)
		}
	}
	if _, err := NewProvider(Config{ExternalEndpoint: "10.200.0.1:51820"}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("routing loop endpoint inside tunnel prefix err = %v, want ErrInvalidConfig", err)
	}
	// Non-X25519 ServerPrivateKey MUST fail cleanly.
	p256Key, _ := ecdh.P256().GenerateKey(rand.Reader)
	if _, err := NewProvider(Config{ExternalEndpoint: "home.example.org:51820", ServerPrivateKey: p256Key}); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("P-256 server key err = %v, want ErrInvalidKey", err)
	}

	p, err := NewProvider(Config{ExternalEndpoint: "home.example.org:51820"})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	if !strings.HasPrefix(p.Realm(), "wg:") || p.ServerIP() != netip.MustParseAddr("10.200.0.1") {
		t.Fatalf("unexpected realm=%q serverIP=%s", p.Realm(), p.ServerIP())
	}

	// DeviceIP boundaries: 0, 1, 60001 fail; 2..60000 succeed cleanly without .0/.255 or app overlap.
	for _, badNum := range []uint32{0, 1, MaxDeviceNumber + 1} {
		if _, err := p.DeviceIP(badNum); !errors.Is(err, ErrInvalidDevice) {
			t.Fatalf("DeviceIP(%d) err = %v, want ErrInvalidDevice", badNum, err)
		}
	}
	for _, goodNum := range []uint32{2, 255, 256, 257, MaxDeviceNumber} {
		ip, err := p.DeviceIP(goodNum)
		if err != nil {
			t.Fatalf("DeviceIP(%d): %v", goodNum, err)
		}
		v4 := ip.As4()
		if v4[2] < 16 || v4[3] == 0 || v4[3] == 255 {
			t.Fatalf("DeviceIP(%d) = %s violates partitioning", goodNum, ip)
		}
	}

	dev, err := p.MakeDevice(2)
	if err != nil {
		t.Fatalf("MakeDevice(2): %v", err)
	}
	privB64 := extractPrivateKey(t, dev.Settings)
	if _, err := ValidatePublicKey(dev.Subject); err != nil {
		t.Fatalf("ValidatePublicKey(dev.Subject): %v", err)
	}
	if !strings.Contains(dev.Settings, "AllowedIPs = 10.200.0.0/16") || strings.Contains(dev.Settings, "0.0.0.0/0") {
		t.Fatalf("unexpected AllowedIPs in settings")
	}

	// Secret private key value MUST NEVER leak via String, GoString, json.Marshal, or slog (value & pointer)!
	var logBuf bytes.Buffer
	slog.New(slog.NewJSONHandler(&logBuf, nil)).Info("created", "val", dev, "ptr", &dev)
	jVal, _ := json.Marshal(dev)
	jPtr, _ := json.Marshal(&dev)
	for name, out := range map[string]string{
		"slog": logBuf.String(), "String": dev.String(), "GoString": dev.GoString(),
		"jsonVal": string(jVal), "jsonPtr": string(jPtr),
	} {
		if strings.Contains(out, privB64) || strings.Contains(out, "PrivateKey") {
			t.Fatalf("MakeDeviceResult leaked secret in %s", name)
		}
	}

	// Pre-SetDevices MUST fail closed with ErrNotInitialized!
	pub, err := p.Publish("pub-immich", "http", "private_network", 0)
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if _, _, err := p.AuthorizeTunnelConnection(dev.Address, pub.Address); !errors.Is(err, ErrNotInitialized) {
		t.Fatalf("pre-SetDevices authorize err = %v, want ErrNotInitialized", err)
	}
}

func TestValidatePublicKeyRejectsAllLowOrderMSBAndNonCanonicalPoints(t *testing.T) {
	// All 5 canonical low-order points AND their MSB-set variants AND p, p+1, p+2, plus MSB-flipped valid key!
	for i, pt := range canonicalLowOrderPoints {
		b64 := base64.StdEncoding.EncodeToString(pt[:])
		if _, err := ValidatePublicKey(b64); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("canonical low-order point[%d] passed!", i)
		}
		msb := pt
		msb[31] |= 0x80
		if _, err := ValidatePublicKey(base64.StdEncoding.EncodeToString(msb[:])); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("MSB-set low-order point[%d] passed!", i)
		}
	}
	// Non-canonical u >= p (p = 2^255-19 -> byte[0] = 0xed, 0xee, 0xef, 0xff).
	for _, b0 := range []byte{0xed, 0xee, 0xef, 0xff} {
		var u [32]byte
		for j := 1; j <= 30; j++ {
			u[j] = 0xff
		}
		u[31] = 0x7f
		u[0] = b0
		if _, err := ValidatePublicKey(base64.StdEncoding.EncodeToString(u[:])); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("non-canonical >= p (0x%02x) passed!", b0)
		}
	}
	// MSB-flipped real public key MUST be rejected (prevents duplicate-key & server-key aliasing!).
	k, _ := ecdh.X25519().GenerateKey(rand.Reader)
	aliased := append([]byte(nil), k.PublicKey().Bytes()...)
	aliased[31] |= 0x80
	if _, err := ValidatePublicKey(base64.StdEncoding.EncodeToString(aliased)); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("MSB-aliased valid public key passed!")
	}
}

func TestSetDevicesValidationIsolationUnpublishCutOffAndTCPNonIdentity(t *testing.T) {
	var (
		cutOffMu sync.Mutex
		cutOffs  []CutOffEvent
	)
	p, err := NewProvider(Config{
		ExternalEndpoint: "203.0.113.10:51820",
		OnCutOff: func(ev CutOffEvent) {
			cutOffMu.Lock()
			cutOffs = append(cutOffs, ev)
			cutOffMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}

	if _, err := p.Publish("pub-inet", "http", "internet", 0); !errors.Is(err, ErrUnsupportedAudience) {
		t.Fatalf("internet publish err = %v, want ErrUnsupportedAudience", err)
	}

	pubHTTP, err := p.Publish("pub-immich", "http", "private_network", 0)
	if err != nil {
		t.Fatalf("Publish HTTP: %v", err)
	}
	// Re-publishing the same ID updates in place without changing its IP (contract idempotency).
	pubHTTP2, err := p.Publish("pub-immich", "http", "private_network", 8080)
	if err != nil || pubHTTP2.Address != pubHTTP.Address || pubHTTP2.Port != 8080 {
		t.Fatalf("idempotent Publish mismatch: %+v vs %+v, err=%v", pubHTTP2, pubHTTP, err)
	}
	pubOther, _ := p.Publish("pub-files", "http", "private_network", 0)
	pubTCP, _ := p.Publish("pub-sync", "tcp", "private_network", 22000)

	d1, _ := p.MakeDevice(2)
	d2, _ := p.MakeDevice(3)
	dEmpty, _ := p.MakeDevice(4)

	// Invalid SetDevices lists MUST fail atomically without modifying state!
	if err := p.SetDevices([]DeviceEntry{{Subject: p.ServerPublicKey(), Number: 2}}); !errors.Is(err, ErrInvalidDevice) {
		t.Fatalf("server self-key err = %v, want ErrInvalidDevice", err)
	}
	if err := p.SetDevices([]DeviceEntry{
		{Subject: d1.Subject, Number: 2},
		{Subject: d1.Subject, Number: 3},
	}); !errors.Is(err, ErrInvalidDevice) {
		t.Fatalf("duplicate key err = %v, want ErrInvalidDevice", err)
	}
	if err := p.SetDevices([]DeviceEntry{
		{Subject: d1.Subject, Number: 2},
		{Subject: d2.Subject, Number: 2},
	}); !errors.Is(err, ErrInvalidDevice) {
		t.Fatalf("duplicate number err = %v, want ErrInvalidDevice", err)
	}

	// Valid SetDevices.
	if err := p.SetDevices([]DeviceEntry{
		{Subject: d1.Subject, Number: 2, PublicationIDs: []string{pubHTTP.ID, pubTCP.ID}},
		{Subject: d2.Subject, Number: 3, PublicationIDs: []string{pubOther.ID}},
		{Subject: dEmpty.Subject, Number: 4, PublicationIDs: nil},
	}); err != nil {
		t.Fatalf("SetDevices: %v", err)
	}

	// Valid HTTP identity (including unmapped 4-in-6 address).
	id, err := p.IdentifyTunnelPeer(d1.Address, pubHTTP.Address)
	if err != nil || id.Kind != "device" || id.Subject != d1.Subject || id.Realm != p.Realm() || id.PublicationID != pubHTTP.ID {
		t.Fatalf("IdentifyTunnelPeer(d1, pubHTTP) = %+v, err=%v", id, err)
	}
	// TCP connects, never identifies.
	if _, _, err := p.AuthorizeTunnelConnection(d1.Address, pubTCP.Address); err != nil {
		t.Fatalf("AuthorizeTunnelConnection(d1, pubTCP): %v", err)
	}
	if _, err := p.IdentifyTunnelPeer(d1.Address, pubTCP.Address); !errors.Is(err, ErrNoIdentityForTCP) {
		t.Fatalf("IdentifyTunnelPeer(TCP) err = %v, want ErrNoIdentityForTCP", err)
	}
	// Isolation: ungranted pub, lateral d1->d2, direct ServerIP, and empty PublicationIDs ALL denied!
	for _, dst := range []netip.Addr{pubOther.Address, d2.Address, p.ServerIP()} {
		if _, _, err := p.AuthorizeTunnelConnection(d1.Address, dst); !errors.Is(err, ErrAccessDenied) {
			t.Fatalf("d1 -> %s err = %v, want ErrAccessDenied", dst, err)
		}
	}
	if _, _, err := p.AuthorizeTunnelConnection(dEmpty.Address, pubHTTP.Address); !errors.Is(err, ErrAccessDenied) {
		t.Fatalf("dEmpty -> pubHTTP err = %v, want ErrAccessDenied", err)
	}

	// Unpublish fires synchronous CutOffEvent with Unpublished AND never recycles pubOther's IP!
	if err := p.Unpublish(pubOther.ID); err != nil {
		t.Fatalf("Unpublish: %v", err)
	}
	pubNew, err := p.Publish("pub-nextcloud", "http", "private_network", 0)
	if err != nil || pubNew.Address == pubOther.Address {
		t.Fatalf("Unpublish recycled old app IP %s -> %s (cross-origin cookie hazard!)", pubOther.Address, pubNew.Address)
	}

	// Remove d2 & dEmpty, change d1's pub allowlist: CutOffEvent includes old IP addresses!
	if err := p.SetDevices([]DeviceEntry{
		{Subject: d1.Subject, Number: 2, PublicationIDs: []string{pubHTTP.ID}},
	}); err != nil {
		t.Fatalf("SetDevices(2): %v", err)
	}
	cutOffMu.Lock()
	if len(cutOffs) != 2 {
		t.Fatalf("expected 2 CutOffEvents (Unpublish + SetDevices), got %d", len(cutOffs))
	}
	unpubEv := cutOffs[0]
	setEv := cutOffs[1]
	cutOffMu.Unlock()

	if len(unpubEv.Unpublished) != 1 || unpubEv.Unpublished[0].ID != pubOther.ID {
		t.Fatalf("unexpected Unpublish CutOffEvent: %+v", unpubEv)
	}
	if len(setEv.RemovedDevices) != 2 || len(setEv.RevokedAccess) != 1 || setEv.RevokedAccess[0].PublicationID != pubTCP.ID || setEv.RevokedAccess[0].DeviceAddress != d1.Address {
		t.Fatalf("unexpected SetDevices CutOffEvent: %+v", setEv)
	}
}

func TestEndpointValidationAndExternalPortProbe(t *testing.T) {
	badEndpoints := []string{
		"",
		"127.0.0.1:51820",
		"0.0.0.0:51820",
		"0.1.2.3:51820",
		"255.255.255.255:51820",
		"240.0.0.1:51820",
		"169.254.1.1:51820",
		"224.0.0.1:51820",
		"[::ffff:0.0.0.0]:51820",
		"[::ffff:203.0.113.10]:51820",
		"[home.example.org]:51820",
		"[203.0.113.10]:51820",
		"home.example.org:+51820",
		"home.example.org:051820",
		"home.example.org:0",
		"home.example.org:70000",
		"home.example.org:51820\nEvil",
		"home.example.org:51820;bad",
		"0x7f.0.0.1:51820",
		"0177.0.0.1:51820",
		"127.1:51820",
		"foo.localhost:51820",
		"acasa.local:51820",
		"box.home.arpa:51820",
		"localhost:51820",
	}
	for _, ep := range badEndpoints {
		if err := ValidateEndpoint(ep); err == nil {
			t.Fatalf("ValidateEndpoint(%q) succeeded, want error", ep)
		}
	}

	p, err := NewProvider(Config{ExternalEndpoint: "[2001:db8::1]:51820"})
	if err != nil {
		t.Fatalf("NewProvider IPv6: %v", err)
	}
	if err := p.VerifyExternalEndpoint(context.Background(), nil); !errors.Is(err, ErrEndpointUnreachable) {
		t.Fatalf("nil prober err = %v, want ErrEndpointUnreachable", err)
	}
	if err := p.VerifyExternalEndpoint(context.Background(), fakeProber{err: errors.New("timeout")}); !errors.Is(err, ErrEndpointUnreachable) {
		t.Fatalf("failed probe err = %v, want ErrEndpointUnreachable", err)
	}
	if err := p.VerifyExternalEndpoint(context.Background(), fakeProber{}); err != nil {
		t.Fatalf("healthy probe err = %v", err)
	}
}

func TestWireGuardConcurrentReadersAndWriters(t *testing.T) {
	p, err := NewProvider(Config{
		ExternalEndpoint: "home.example.org:51820",
		OnCutOff:         func(CutOffEvent) {},
	})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	pub, _ := p.Publish("pub-immich", "http", "private_network", 0)
	d1, _ := p.MakeDevice(2)
	d2, _ := p.MakeDevice(3)
	_ = p.SetDevices([]DeviceEntry{{Subject: d1.Subject, Number: 2, PublicationIDs: []string{pub.ID}}})

	var wg sync.WaitGroup
	// Concurrent readers + concurrent SetDevices + concurrent Publish/Unpublish!
	for i := range 8 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_, _ = p.MakeDevice(uint32(10 + n))
			_, _ = p.IdentifyTunnelPeer(d1.Address, pub.Address)
			_, _, _ = p.AuthorizeTunnelConnection(d1.Address, pub.Address)
			if n%2 == 0 {
				_ = p.SetDevices([]DeviceEntry{
					{Subject: d1.Subject, Number: 2, PublicationIDs: []string{pub.ID}},
					{Subject: d2.Subject, Number: 3, PublicationIDs: []string{pub.ID}},
				})
			} else {
				_ = p.SetDevices([]DeviceEntry{
					{Subject: d1.Subject, Number: 2, PublicationIDs: []string{pub.ID}},
				})
			}
			tmpID := fmt.Sprintf("pub-tmp-%d", n)
			_, _ = p.Publish(tmpID, "http", "private_network", 0)
			_ = p.Unpublish(tmpID)
		}(i)
	}
	wg.Wait()
}
