package pairing

import (
	"crypto/x509"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestServerCertSecurityPersistenceSANsPermissionsAndExpiry(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ips := []netip.Addr{
		netip.MustParseAddr("192.168.1.50"),
		netip.MustParseAddr("0.0.0.0"),   // unspecified -> filtered
		netip.MustParseAddr("224.0.0.1"), // multicast -> filtered
		netip.MustParseAddr("127.0.0.1"), // duplicate loopback -> deduped
	}
	c1, err := LoadOrCreateServerCert(dir, "HomeBox.LOCAL.", ips)
	if err != nil {
		t.Fatalf("LoadOrCreateServerCert create: %v", err)
	}
	if !hexSHA256Re.MatchString(c1.FingerprintSHA256) {
		t.Fatalf("invalid fingerprint %q", c1.FingerprintSHA256)
	}
	// ECDSA key usage MUST NOT include KeyEncipherment (RFC 5480 §3).
	if c1.TLSCert.Leaf.KeyUsage&x509.KeyUsageKeyEncipherment != 0 {
		t.Error("ECDSA cert must not set KeyUsageKeyEncipherment")
	}
	if c1.TLSCert.Leaf.KeyUsage&x509.KeyUsageDigitalSignature == 0 {
		t.Error("ECDSA cert must set KeyUsageDigitalSignature")
	}
	// SANs normalized cleanly and unspecified/multicast IPs excluded.
	if len(c1.TLSCert.Leaf.DNSNames) != 2 || c1.TLSCert.Leaf.DNSNames[1] != "homebox.local" {
		t.Errorf("unexpected DNSNames: %v", c1.TLSCert.Leaf.DNSNames)
	}
	if len(c1.TLSCert.Leaf.IPAddresses) != 3 { // 127.0.0.1, ::1, 192.168.1.50
		t.Errorf("unexpected IPAddresses: %v", c1.TLSCert.Leaf.IPAddresses)
	}
	// Redaction check.
	if strings.Contains(c1.String(), "PRIVATE") || !strings.Contains(c1.String(), c1.FingerprintSHA256) {
		t.Errorf("unexpected ServerCert.String(): %s", c1.String())
	}

	// Reloading returns the exact same certificate and fingerprint.
	c2, err := LoadOrCreateServerCert(dir, "homebox", ips)
	if err != nil || c1.FingerprintSHA256 != c2.FingerprintSHA256 {
		t.Fatalf("reload mismatch: %v != %v (err=%v)", c1.FingerprintSHA256, c2.FingerprintSHA256, err)
	}

	// Expired cert MUST be refused on reload.
	futureNow := func() time.Time { return time.Now().AddDate(5, 0, 0) }
	if _, err := loadOrCreateServerCertAt(dir, "homebox", ips, futureNow); !errors.Is(err, ErrCertExpired) {
		t.Fatalf("expired reload err = %v, want ErrCertExpired", err)
	}

	// Loose key permissions (0644) MUST be refused.
	if err := os.Chmod(filepath.Join(dir, keyFileName), 0o644); err != nil { //nolint:gosec // intentional test fixture
		t.Fatal(err)
	}
	if _, err := LoadOrCreateServerCert(dir, "homebox", ips); !errors.Is(err, ErrKeyPermissions) {
		t.Fatalf("loose key perm err = %v, want ErrKeyPermissions", err)
	}
	_ = os.Chmod(filepath.Join(dir, keyFileName), 0o600)

	// Partial pair (cert without key) MUST fail with ErrCertPartial instead of silently overwriting.
	if err := os.Remove(filepath.Join(dir, keyFileName)); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateServerCert(dir, "homebox", ips); !errors.Is(err, ErrCertPartial) {
		t.Fatalf("partial pair err = %v, want ErrCertPartial", err)
	}

	// Wildcard / invalid hostnames are ignored cleanly without crashing x509.
	dir2 := filepath.Join(t.TempDir(), "certs2")
	c3, err := LoadOrCreateServerCert(dir2, "*.evil.com", nil)
	if err != nil || len(c3.TLSCert.Leaf.DNSNames) != 1 || c3.TLSCert.Leaf.DNSNames[0] != "localhost" {
		t.Fatalf("wildcard hostname SAN = %v, err=%v", c3.TLSCert.Leaf.DNSNames, err)
	}
}

func TestPairingQRFlowHTTPSOnlySingleUseConcurrencyAndRevocation(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "certs")
	cert, err := LoadOrCreateServerCert(dir, "acasa", nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManager(cert.FingerprintSHA256)
	if err != nil {
		t.Fatal(err)
	}
	baseNow := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	mgr.now = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return baseNow
	}

	// Plain http://, queries, paths, credentials, bad ports MUST be rejected.
	for _, badURL := range []string{
		"http://acasa.local:8080",
		"https://:8443",
		"https://acasa.local:99999",
		"https://" + "alice@" + "acasa.local:8443",
		"https://acasa.local:8443/extra",
		"https://acasa.local:8443?q=1",
	} {
		if _, err := mgr.StartPairing("alice", badURL, ""); !errors.Is(err, ErrInvalidURL) {
			t.Errorf("StartPairing(%q) err = %v, want ErrInvalidURL", badURL, err)
		}
	}

	// Start pairing for Alice with local + remote HTTPS URLs.
	sess, err := mgr.StartPairing("alice", "https://acasa.local:8443/", "https://home.ts.net")
	if err != nil {
		t.Fatalf("StartPairing: %v", err)
	}
	if sess.QR.CertFingerprintSHA256 != cert.FingerprintSHA256 || sess.QR.LocalURL != "https://acasa.local:8443" || sess.QR.RemoteURL != "https://home.ts.net" {
		t.Fatalf("unexpected QR payload: %+v", sess.QR)
	}
	// Secret pairing code MUST be redacted in String/GoString!
	if strings.Contains(sess.String(), sess.QR.Code) || strings.Contains(sess.QR.GoString(), sess.QR.Code) {
		t.Error("pairing code leaked in String/GoString")
	}

	// Cross-account PollPairing must be refused.
	if _, err := mgr.PollPairing(sess.SessionID, "bob"); !errors.Is(err, ErrPairingNotFound) {
		t.Fatalf("cross-account poll err = %v, want ErrPairingNotFound", err)
	}

	// 10 concurrent ClaimPairing goroutines racing on the SAME single-use code: EXACTLY 1 wins!
	var (
		wg    sync.WaitGroup
		wins  atomic.Int32
		winMu sync.Mutex
		dev1  Device
		tok1  string
	)
	start := make(chan struct{})
	for range 10 {
		wg.Go(func() {
			<-start
			d, tok, cerr := mgr.ClaimPairing(sess.QR.Code, "Alice's Pixel\u202e")
			if cerr == nil {
				wins.Add(1)
				winMu.Lock()
				dev1, tok1 = d, tok
				winMu.Unlock()
			}
		})
	}
	close(start)
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("concurrent ClaimPairing wins = %d, want exactly 1", wins.Load())
	}
	if strings.ContainsRune(dev1.Name, '\u202e') || dev1.Name != "Alice's Pixel" {
		t.Errorf("BiDi override was not stripped from device name: %q", dev1.Name)
	}
	// Token must be 256-bit (prefix + 52 base32 chars).
	if !strings.HasPrefix(tok1, "acasa_dev_") || len(tok1) < len("acasa_dev_")+52 {
		t.Errorf("device token too short or wrong prefix: len=%d", len(tok1))
	}

	// Poll observes claimed state and cleans up session.
	poll, err := mgr.PollPairing(sess.SessionID, "alice")
	if err != nil || poll.State != "claimed" || poll.Device == nil || poll.Device.ID != dev1.ID {
		t.Fatalf("claimed poll = %+v, %v", poll, err)
	}

	// Pair a second phone for Alice.
	sess2, err := mgr.StartPairing("alice", "https://acasa.local:8443", "")
	if err != nil {
		t.Fatal(err)
	}
	dev2, tok2, err := mgr.ClaimPairing(sess2.QR.Code, "Alice's iPad")
	if err != nil {
		t.Fatal(err)
	}
	if len(mgr.ListDevices("alice")) != 2 {
		t.Fatalf("expected 2 paired devices, got %d", len(mgr.ListDevices("alice")))
	}

	// Revoking lost phone (dev1) immediately blocks tok1 while dev2 keeps working!
	if err := mgr.RevokeDevice("bob", dev1.ID); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("cross-account revoke err = %v, want ErrDeviceNotFound", err)
	}
	if err := mgr.RevokeDevice("alice", dev1.ID); err != nil {
		t.Fatalf("RevokeDevice: %v", err)
	}
	if _, err := mgr.AuthenticateDevice(tok1); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked phone auth err = %v, want ErrUnauthorized", err)
	}
	if authDev, err := mgr.AuthenticateDevice(tok2); err != nil || authDev.ID != dev2.ID {
		t.Fatalf("second device should stay authenticated: %+v, %v", authDev, err)
	}

	// Expired pairing code is refused.
	sess3, err := mgr.StartPairing("alice", "https://acasa.local:8443", "")
	if err != nil {
		t.Fatal(err)
	}
	nowMu.Lock()
	baseNow = baseNow.Add(PairingLifetime + time.Second)
	nowMu.Unlock()
	if _, _, err := mgr.ClaimPairing(sess3.QR.Code, "Late Phone"); !errors.Is(err, ErrPairingExpired) {
		t.Fatalf("expired claim err = %v, want ErrPairingExpired", err)
	}
}
