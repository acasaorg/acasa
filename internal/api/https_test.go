package api

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/acasaorg/acasa/internal/https"
)

func TestHTTPSPostureEndpointPlainHTTPAndAntiSpoofing(t *testing.T) {
	s := newServer(t)

	// Unauthenticated callers (setup / sign-in screens) can read HTTPS posture.
	// Spoofed X-Forwarded-Proto headers must never make plain HTTP look secure.
	res := s.send(request{
		method: http.MethodGet,
		path:   "/api/v1/system/https",
		host:   "acasa.local",
		headers: map[string]string{
			"X-Forwarded-Proto": "https",
		},
	})
	s.want(res, http.StatusOK, "")

	var got HTTPSStatus
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Posture != string(https.ModePlainHTTP) || got.HTTPSReady || got.Domain != "" {
		t.Fatalf("unexpected posture: %+v", got)
	}
	if got.RequestSecure || got.PasskeysAvailable || got.PWAInstallable || !got.ShowPlainHTTPWarning {
		t.Fatalf("spoofed X-Forwarded-Proto fooled HTTPS check: %+v", got)
	}
	wantOpts := []string{"tailscale", "remote_provider", "custom_domain"}
	if !slices.Equal(got.AvailableOptions, wantOpts) {
		t.Fatalf("available_options = %v, want %v", got.AvailableOptions, wantOpts)
	}
}

func TestHTTPSPostureEndpointBrowserTrustedAndMobileListenerSeparation(t *testing.T) {
	posture := https.EvaluatePosture(https.Config{
		CustomDomain:          "home.example.org",
		CustomDomainCertReady: true,
		PinnedMobileCert:      true,
	})

	newHandler := func(browserTrustedListener bool) http.Handler {
		mux := http.NewServeMux()
		Register(mux, Services{
			HTTPS: func(r *http.Request) (https.Posture, https.RequestStatus) {
				return posture, https.InspectRequest(r, posture, https.InspectOptions{
					BrowserTrustedListener: browserTrustedListener,
				})
			},
		})
		return Protect(mux)
	}

	call := func(h http.Handler, host string, withTLS bool) HTTPSStatus {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+host+"/api/v1/system/https", http.NoBody)
		req.Host = host
		if withTLS {
			req.TLS = &tls.ConnectionState{
				HandshakeComplete: true,
				ServerName:        host,
			}
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		var out HTTPSStatus
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// Browser-trusted TLS listener on configured domain -> fully secure.
	secure := call(newHandler(true), "home.example.org", true)
	if secure.Posture != string(https.ModeCustomDomain) || !secure.HTTPSReady || secure.Domain != "home.example.org" {
		t.Fatalf("unexpected secure posture: %+v", secure)
	}
	if !secure.RequestSecure || !secure.PasskeysAvailable || !secure.PWAInstallable || secure.ShowPlainHTTPWarning {
		t.Fatalf("expected secure browser TLS request: %+v", secure)
	}

	// Plain HTTP visit to acasa.local while custom domain is ready -> HTTPSReady is true,
	// but this request is still plain HTTP and shows the warning.
	localHTTP := call(newHandler(true), "acasa.local", false)
	if !localHTTP.HTTPSReady || localHTTP.RequestSecure || localHTTP.PasskeysAvailable || !localHTTP.ShowPlainHTTPWarning {
		t.Fatalf("plain HTTP request must stay insecure: %+v", localHTTP)
	}

	// Pinned mobile self-signed TLS listener must NEVER count as browser-trusted HTTPS.
	mobileTLS := call(newHandler(false), "home.example.org", true)
	if !mobileTLS.HTTPSReady || mobileTLS.RequestSecure || mobileTLS.PasskeysAvailable || !mobileTLS.ShowPlainHTTPWarning {
		t.Fatalf("mobile self-signed listener must not count as browser HTTPS: %+v", mobileTLS)
	}
}
