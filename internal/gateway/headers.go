package gateway

import (
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/acasaorg/acasa/internal/accounts"
)

// ownHeader begins the headers between acasa and its remote access providers.
const ownHeader = "X-Acasa-"

// Other proxies tell an app in these headers who asks and from where. An app that
// trusts the gateway would believe a visitor who writes them. Each name stands
// also for everything that begins with it and a dash. The list can't be complete,
// because an app can choose any name, so apps must not use sign-in by a header.
var fromProxies = []string{
	// Where a request comes from.
	"X-Forwarded", "X-Original", "X-Envoy", "X-Proxy", "X-Proxyuser", "X-Arr", "Cf", "Tailscale",
	"X-Real-Ip", "X-Client-Ip", "X-Cluster-Client-Ip", "True-Client-Ip", "Fastly-Client-Ip", "Client-Ip",
	"X-Rewrite-Url", "X-Host", "X-Scheme", "X-Url-Scheme", "Front-End-Https",
	// Who asks, by the program that says so.
	"Remote", "X-Remote", "Http", "X-Auth-Request", "X-Authenticated", "X-Webauth", "X-Authentik", "X-Authelia", "X-Pomerium", "X-Vouch",
	"X-Token-Subject", "X-Token-User", "X-Goog-Authenticated-User", "X-Goog-Iap", "X-Ms-Client-Principal", "X-Ms-Token", "X-Amzn-Oidc", "X-Amzn-Mtls",
	"X-Consumer", "X-Jwt-Assertion", "Teleport", "Oidc", "X-Oidc", "Shib",
	// Certificates of visitors.
	"Ssl", "X-Ssl", "Client-Cert", "X-Client-Cert", "X-Client-Dn", "X-Client-Verify", "X-Tls-Client",
	"Proxy", // PHP and others would send their own requests through it
}

// person finds plain names for who asks, such as X-User and X-Auth-Email.
// X-User-Id and X-Auth-Token aren't among them, because apps use them themselves.
var person = regexp.MustCompile(`^(X-)?(Auth-|Sso-)?(User|Username|User-Name|User-Email|User-Groups|User-Roles|Email|Groups?|Roles?)$`)

func fromProxy(name string) bool {
	return strings.HasPrefix(name, ownHeader) || person.MatchString(name) || slices.ContainsFunc(fromProxies, func(known string) bool {
		rest, ok := strings.CutPrefix(name, known)
		return ok && (rest == "" || rest[0] == '-')
	})
}

// unusual finds the names that some apps can't tell from others, such as
// X_Forwarded_For from X-Forwarded-For. nginx drops these too.
func unusual(name string) bool {
	return strings.ContainsFunc(name, func(c rune) bool {
		return (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-'
	})
}

// cleanRequest takes out what an app must not see, and what a visitor could
// write to look like somebody else. The proxy has removed the X-Forwarded headers.
func cleanRequest(h http.Header) {
	for name := range h {
		if unusual(name) || fromProxy(name) {
			delete(h, name)
		}
	}
	// In any other protocol, a visitor could write these headers again.
	if h.Get("Upgrade") != "" && !strings.EqualFold(h.Get("Upgrade"), "websocket") {
		h.Del("Upgrade")
		h.Del("Connection")
	}
	if own := slices.DeleteFunc(h.Values("Authorization"), isSession); len(own) > 0 {
		h["Authorization"] = own
	} else {
		h.Del("Authorization")
	}
	var kept []string
	for _, line := range h.Values("Cookie") {
		for part := range strings.SplitSeq(line, ";") {
			if part = strings.TrimSpace(part); part != "" && !ownCookie(part) {
				kept = append(kept, part)
			}
		}
	}
	h.Del("Cookie")
	if kept != nil {
		h.Set("Cookie", strings.Join(kept, "; "))
	}
}

// isSession says whether an Authorization header holds a session of acasa.
func isSession(authorization string) bool {
	_, token, _ := strings.Cut(authorization, " ")
	return strings.HasPrefix(strings.TrimSpace(token), accounts.TokenPrefix)
}

// cleanAnswer takes out what would change more than the app itself. Browsers
// use these for every port of an address, so also for acasa.
func cleanAnswer(h http.Header) {
	for name := range h {
		if strings.HasPrefix(name, ownHeader) {
			delete(h, name)
		}
	}
	h.Del("Clear-Site-Data")           // would sign out of acasa
	h.Del("Strict-Transport-Security") // would lock out plain HTTP
	h.Del("Alt-Svc")                   // would lead past the gateway
	if cookies := slices.DeleteFunc(slices.Clone(h.Values("Set-Cookie")), ownCookie); len(cookies) > 0 {
		h["Set-Cookie"] = cookies
	} else {
		h.Del("Set-Cookie")
	}
}

// ownCookie says whether a cookie is the session of acasa, or could pass for it:
// browsers send the cookie "=acasa_session=x", which has no name, without the
// first "=".
func ownCookie(cookie string) bool {
	first, _, _ := strings.Cut(cookie, ";")
	name, _, found := strings.Cut(first, "=")
	name = strings.TrimSpace(name)
	return !found || name == "" || strings.EqualFold(name, accounts.PlainCookie) || strings.EqualFold(name, accounts.SecureCookie)
}
