package https

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestEvaluatePostureCertReadinessAndNoSelfSignedBrowserWarning(t *testing.T) {
	// Day-one home network: plain HTTP, no passkeys/PWA, warning shown, never self-signed in browser.
	p := EvaluatePosture(Config{PinnedMobileCert: true})
	if p.Mode != ModePlainHTTP || p.BrowserTrustedTLS || p.PasskeysSupported || p.PWAInstallable {
		t.Fatalf("unexpected day-one posture: %+v", p)
	}
	if !p.ShowPlainHTTPWarning || p.SelfSignedBrowserAllowed || !p.PinnedMobileCertReady {
		t.Fatalf("unexpected flags on day-one posture: %+v", p)
	}

	// Custom domain configured WITHOUT CertReady MUST remain ModePlainHTTP (no broken redirect / cert warning).
	pPending := EvaluatePosture(Config{CustomDomain: "home.mydomain.ro", CustomDomainCertReady: false})
	if pPending.Mode != ModePlainHTTP || pPending.BrowserTrustedTLS || !pPending.ShowPlainHTTPWarning {
		t.Fatalf("unissued custom domain should stay ModePlainHTTP, got %+v", pPending)
	}

	// Tailscale HTTPS with CertReady enables passkeys + PWA and clears plain HTTP warning.
	pTS := EvaluatePosture(Config{TailscaleDomain: "acasa.tail1234.ts.net", TailscaleCertReady: true})
	if pTS.Mode != ModeTailscale || !pTS.BrowserTrustedTLS || !pTS.PasskeysSupported || !pTS.PWAInstallable || pTS.ShowPlainHTTPWarning {
		t.Fatalf("unexpected Tailscale posture: %+v", pTS)
	}
	if pTS.SelfSignedBrowserAllowed {
		t.Fatalf("SelfSignedBrowserAllowed must ALWAYS be false")
	}

	// Private/local domain must NEVER be accepted as custom browser-trusted HTTPS even if CertReady=true.
	pBad := EvaluatePosture(Config{CustomDomain: "acasa.local", CustomDomainCertReady: true})
	if pBad.Mode != ModePlainHTTP || pBad.BrowserTrustedTLS {
		t.Fatalf("acasa.local should stay ModePlainHTTP, got %+v", pBad)
	}
}

func TestValidatePublicAndTailscaleDomains(t *testing.T) {
	good := []string{"home.example.org", "sub.acasa.mydomain.ro", "acasa.tail999.ts.net", "xn--bcher-kva.example.com"}
	for _, d := range good {
		got, err := ValidatePublicDomain(d)
		if err != nil || got != d {
			t.Errorf("ValidatePublicDomain(%q) = (%q, %v), want (%q, nil)", d, got, err, d)
		}
	}

	bad := []string{
		"",
		"acasa",
		"acasa.local",
		"acasa.localhost",
		"acasa.lan",
		"acasa.home",
		"acasa.home.arpa",
		"acasa.internal",
		"secret.onion",
		"home.alt",
		"192.168.1.10",
		"127.0.0.0x1",    // hex IPv4 bypass attempt
		"192.168.1.0x0a", // mixed-radix IPv4 bypass attempt
		"0x7f.0x1",       // hex IPv4
		"::1",
		"*.example.org",
		"home.example.org:8443",
		"https://home.example.org",
		"-bad.example.org",
		"bad_.example.org",
		"ab--cd.example.org", // invalid R-LDH
		"\u212a.example.org", // Kelvin sign Unicode fold attempt
		"home.1234",
	}
	for _, d := range bad {
		if _, err := ValidatePublicDomain(d); !errors.Is(err, ErrInvalidDomain) {
			t.Errorf("ValidatePublicDomain(%q) err = %v, want ErrInvalidDomain", d, err)
		}
	}

	// Tailscale requires exact 4 labels: <machine>.<tailnet>.ts.net.
	if _, err := ValidateTailscaleDomain("acasa.tail1234.ts.net"); err != nil {
		t.Fatalf("ValidateTailscaleDomain valid failed: %v", err)
	}
	for _, badTS := range []string{"ts.net", "tail1234.ts.net", "a.b.tail1234.ts.net", "acasa.example.com"} {
		if _, err := ValidateTailscaleDomain(badTS); !errors.Is(err, ErrInvalidDomain) {
			t.Errorf("ValidateTailscaleDomain(%q) err = %v, want ErrInvalidDomain", badTS, err)
		}
	}
}

func TestInspectRequestAntiSpoofingSNIAndTrailingDotSafety(t *testing.T) {
	posture := EvaluatePosture(Config{
		TailscaleDomain:    "acasa.tail1234.ts.net",
		TailscaleCertReady: true,
	})

	// Untrusted caller spoofing X-Forwarded-Proto: https MUST NOT be treated as secure.
	reqSpoof := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://acasa.tail1234.ts.net/", nil)
	reqSpoof.Header.Set("X-Forwarded-Proto", "https")
	stSpoof := InspectRequest(reqSpoof, posture, InspectOptions{})
	if stSpoof.IsSecure || stSpoof.PasskeysAvailable || !stSpoof.ShowPlainHTTPWarning {
		t.Fatalf("spoofed X-Forwarded-Proto trusted: %+v", stSpoof)
	}
	if !stSpoof.ShouldRedirectHTTPS {
		t.Fatalf("expected ShouldRedirectHTTPS for trusted domain on plain HTTP")
	}

	// Plain HTTP on acasa.local MUST NEVER redirect to HTTPS.
	reqLAN := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://acasa.local/", nil)
	stLAN := InspectRequest(reqLAN, posture, InspectOptions{})
	if stLAN.IsSecure || stLAN.ShouldRedirectHTTPS || !stLAN.ShowPlainHTTPWarning {
		t.Fatalf("LAN plain HTTP status wrong: %+v", stLAN)
	}

	// Pinned self-signed mobile listener (BrowserTrustedListener=false) MUST NEVER count as browser HTTPS!
	reqMobile := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "https://acasa.tail1234.ts.net/", nil)
	reqMobile.TLS = &tls.ConnectionState{HandshakeComplete: true, ServerName: "acasa.tail1234.ts.net"}
	stMobile := InspectRequest(reqMobile, posture, InspectOptions{BrowserTrustedListener: false})
	if stMobile.IsSecure || stMobile.PasskeysAvailable {
		t.Fatalf("mobile self-signed TLS listener counted as browser HTTPS: %+v", stMobile)
	}

	// Direct browser-trusted TLS with mismatched SNI MUST NOT count as secure.
	reqBadSNI := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "https://acasa.tail1234.ts.net/", nil)
	reqBadSNI.TLS = &tls.ConnectionState{HandshakeComplete: true, ServerName: "other.tail1234.ts.net"}
	stBadSNI := InspectRequest(reqBadSNI, posture, InspectOptions{BrowserTrustedListener: true})
	if stBadSNI.IsSecure || stBadSNI.PasskeysAvailable {
		t.Fatalf("SNI mismatch counted as secure: %+v", stBadSNI)
	}

	// Direct browser-trusted TLS with matching SNI IS secure.
	stTLS := InspectRequest(reqMobile, posture, InspectOptions{BrowserTrustedListener: true})
	if !stTLS.IsSecure || !stTLS.PasskeysAvailable || !stTLS.PWAInstallable || stTLS.ShowPlainHTTPWarning {
		t.Fatalf("direct trusted TLS status wrong: %+v", stTLS)
	}

	// Trusted proxy matching exact domain with single X-Forwarded-Proto: https IS secure.
	stProxy := InspectRequest(reqSpoof, posture, InspectOptions{
		TrustedProxyDomain: func(*http.Request) string { return "acasa.tail1234.ts.net" },
	})
	if !stProxy.IsSecure || !stProxy.PasskeysAvailable {
		t.Fatalf("trusted proxy HTTPS status wrong: %+v", stProxy)
	}
	// Trusted proxy for a DIFFERENT domain MUST NOT authenticate this Host.
	stWrongProxy := InspectRequest(reqSpoof, posture, InspectOptions{
		TrustedProxyDomain: func(*http.Request) string { return "other.example.org" },
	})
	if stWrongProxy.IsSecure {
		t.Fatalf("cross-domain proxy trusted: %+v", stWrongProxy)
	}

	// Malformed Host headers & trailing dot MUST NOT get passkeys or redirect.
	for _, badHost := range []string{
		"acasa.tail1234.ts.net.",
		"[acasa.tail1234.ts.net]",
		"[acasa.tail1234.ts.net]:443",
		"acasa.tail1234.ts.net:notaport",
		"acasa.tail1234.ts.net:99999",
		"evil.com/path",
	} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://placeholder/", nil)
		req.Host = badHost
		st := InspectRequest(req, posture, InspectOptions{BrowserTrustedListener: true})
		if st.IsSecure || st.PasskeysAvailable || st.ShouldRedirectHTTPS {
			t.Errorf("bad Host %q got secure/redirect: %+v", badHost, st)
		}
	}

	// Passkey RP ID matching rejects IPs, .local, trailing dots, and mismatched origins.
	if !PasskeyMatchesHost("acasa.tail1234.ts.net:443", "acasa.tail1234.ts.net") {
		t.Fatalf("expected matching passkey RP ID")
	}
	for _, pair := range [][2]string{
		{"acasa.local", "acasa.tail1234.ts.net"},
		{"acasa.local", "acasa.local"},
		{"192.168.1.10:443", "192.168.1.10"},
		{"[::1]:443", "::1"},
		{"acasa.tail1234.ts.net.", "acasa.tail1234.ts.net"},
		{"acasa.tail1234.ts.net", "acasa.tail1234.ts.net."},
	} {
		if PasskeyMatchesHost(pair[0], pair[1]) {
			t.Errorf("PasskeyMatchesHost(%q, %q) = true, want false", pair[0], pair[1])
		}
	}
}

func TestPortAllocatorPersistenceStrictJSONPermissionsAndRace(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	busy := map[int]bool{18001: true}
	alloc, err := NewPortAllocator(18000, 18005,
		WithReservedPorts(18002),
		WithBusyProbe(func(p int) bool { return busy[p] }),
	)
	if err != nil {
		t.Fatalf("NewPortAllocator: %v", err)
	}

	// Trailing hyphen app ID MUST be rejected.
	if _, err := alloc.Allocate("bad-app-"); !errors.Is(err, ErrInvalidAppID) {
		t.Fatalf("trailing hyphen appID err = %v, want ErrInvalidAppID", err)
	}

	p1, err := alloc.Allocate("immich")
	if err != nil || p1 != 18000 {
		t.Fatalf("Allocate(immich) = (%d, %v), want (18000, nil)", p1, err)
	}
	p2, err := alloc.Allocate("jellyfin")
	if err != nil || p2 != 18003 {
		t.Fatalf("Allocate(jellyfin) = (%d, %v), want (18003, nil)", p2, err)
	}

	// Concurrent SaveState / Allocate / Release under -race.
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				_ = alloc.SaveState(dir, "ports.json")
			} else {
				_, _ = alloc.Allocate("vaultwarden")
				_, _ = alloc.ListenAddr("vaultwarden")
			}
		}(i)
	}
	wg.Wait()
	if err := alloc.SaveState(dir, "ports.json"); err != nil {
		t.Fatalf("final SaveState: %v", err)
	}

	alloc2, err := NewPortAllocator(18000, 18005, WithReservedPorts(18002))
	if err != nil {
		t.Fatalf("NewPortAllocator(2): %v", err)
	}
	if err := alloc2.LoadState(dir, "ports.json"); err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if a2, ok := alloc2.ListenAddr("jellyfin"); !ok || a2 != "127.0.0.1:18003" {
		t.Fatalf("reloaded ListenAddr(jellyfin) = (%q, %v)", a2, ok)
	}

	// Adversarial state files MUST be rejected:
	// 1. Permissive file mode (0644)
	badFile := filepath.Join(dir, "loose.json")
	if err := os.WriteFile(badFile, []byte(`{"version":1,"assignments":{"immich":18000}}`), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := alloc2.LoadState(dir, "loose.json"); !errors.Is(err, ErrInsecurePermissions) {
		t.Fatalf("loose mode LoadState err = %v, want ErrInsecurePermissions", err)
	}

	// 2. Duplicate JSON keys, null assignments, unknown keys, uppercase keys
	for name, content := range map[string]string{
		"dup.json":     `{"version":1,"assignments":{"immich":18000,"immich":18001}}`,
		"null.json":    `{"version":1,"assignments":null}`,
		"unknown.json": `{"version":1,"assignment":{"immich":18000}}`,
		"case.json":    `{"VERSION":1,"assignments":{"immich":18000}}`,
	} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatalf("WriteFile(%s): %v", name, err)
		}
		if err := alloc2.LoadState(dir, name); err == nil {
			t.Errorf("LoadState(%s) succeeded, want error", name)
		}
	}

	// 3. Relative in-root symlink MUST be refused.
	if err := os.Symlink("ports.json", filepath.Join(dir, "link.json")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if err := alloc2.LoadState(dir, "link.json"); !errors.Is(err, ErrInsecurePermissions) {
		t.Fatalf("symlink LoadState err = %v, want ErrInsecurePermissions", err)
	}
}
