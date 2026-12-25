package accounts

import (
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// The names of the cookie that holds a session. Browsers refuse to replace one
// that came over HTTPS from plain HTTP, so each has a name of its own.
const (
	PlainCookie  = "acasa_session"
	SecureCookie = "__Host-acasa_session"
)

// CookieName is the name on a connection that is HTTPS, or isn't.
func CookieName(secure bool) string {
	if secure {
		return SecureCookie
	}
	return PlainCookie
}

// SessionCookie returns the session that a browser sent, or nothing. acasa sets
// only one. If there are more, a script in the page of an app added them, and
// nobody can tell which one is real, so none counts.
func SessionCookie(r *http.Request) string {
	sent := r.CookiesNamed(CookieName(r.TLS != nil))
	if len(sent) != 1 {
		return ""
	}
	return sent[0].Value
}

// ForgetAdded removes the added cookies from the browser when there is more than
// one, and leaves the real one. Browsers don't say which path and domain a cookie
// has, so it names all that this request can have.
func ForgetAdded(answer http.Header, r *http.Request) {
	const most = 10 // of each, or a long address would make a huge answer
	name := CookieName(r.TLS != nil)
	if len(r.CookiesNamed(name)) < 2 {
		return
	}
	domains := []string{""}
	host := (&url.URL{Host: r.Host}).Hostname()
	if _, err := netip.ParseAddr(host); err != nil {
		for strings.Contains(host, ".") && len(domains) < most {
			domains = append(domains, host)
			_, host, _ = strings.Cut(host, ".")
		}
	}
	paths := []string{"/"}
	whole := strings.TrimSuffix(r.URL.EscapedPath(), "/") + "/"
	for i := 1; i < len(whole) && len(paths) < most; i++ {
		if whole[i] == '/' {
			paths = append(paths, whole[:i], whole[:i+1])
		}
	}
	for _, path := range paths {
		for _, domain := range domains {
			gone := http.Cookie{Name: name, Path: path, Domain: domain, MaxAge: -1} //nolint:gosec // it has no value
			if path != "/" || domain != "" {                                        // the real one
				answer.Add("Set-Cookie", gone.String())
			}
			// A cookie without a name, "=acasa_session=x", is sent like a real one.
			gone.Name = "x"
			answer.Add("Set-Cookie", strings.Replace(gone.String(), "x=", "=gone", 1))
		}
	}
}
