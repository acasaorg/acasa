package gateway

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// checkOrigin enforces cross-app request isolation on state-changing HTTP
// methods and WebSocket upgrades (docs/design/2026-12-25-app-names-and-cookies.md).
// Requests without an Origin header pass (non-browser tools). "Origin: null"
// is always refused.
func checkOrigin(r *http.Request, allowedOrigins []string) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	isWS := strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
	if !isWS && (r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions) {
		return true
	}
	if strings.EqualFold(origin, "null") {
		return false
	}
	got, ok := canonicalOrigin(origin)
	if !ok {
		return false
	}
	isTLS := r.TLS != nil
	reqHost, reqPort, ok := splitCanonicalHost(r.Host, isTLS)
	if !ok {
		return false
	}
	scheme := "http"
	if isTLS {
		scheme = "https"
	}
	want := formatOrigin(scheme, reqHost, reqPort)
	if got == want {
		return true
	}
	for _, ex := range allowedOrigins {
		if exCanon, ok := canonicalOrigin(ex); ok && got == exCanon {
			return true
		}
	}
	return false
}

func canonicalOrigin(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	if u.Path != "" && u.Path != "/" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	host, port, ok := splitCanonicalHost(u.Host, scheme == "https")
	if !ok {
		return "", false
	}
	return formatOrigin(scheme, host, port), true
}

func formatOrigin(scheme, host string, port uint16) string {
	isTLS := scheme == "https"
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port == defaultPortForScheme(isTLS) {
		return scheme + "://" + host
	}
	return scheme + "://" + host + ":" + strconv.Itoa(int(port))
}
