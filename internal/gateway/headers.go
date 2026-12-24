package gateway

import (
	"net/http"
	"slices"
	"strings"

	"github.com/acasaorg/acasa/internal/accounts"
)

// ownHeader begins the headers between acasa and its remote access providers.
const ownHeader = "X-Acasa-"

// cleanRequest takes out what an app must not see, and what a visitor could
// write to look like somebody else. The proxy has removed the X-Forwarded headers.
func cleanRequest(h http.Header) {
	for name := range h {
		// Many apps can't tell X_Forwarded_For from X-Forwarded-For. nginx drops these too.
		if strings.HasPrefix(name, ownHeader) || strings.Contains(name, "_") {
			delete(h, name)
		}
	}
	for _, name := range []string{"X-Real-Ip", "X-Client-Ip", "True-Client-Ip", "Cf-Connecting-Ip", "X-Original-Url", "X-Rewrite-Url"} {
		h.Del(name)
	}
	if _, token, _ := strings.Cut(h.Get("Authorization"), " "); strings.HasPrefix(strings.TrimSpace(token), accounts.TokenPrefix) {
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
