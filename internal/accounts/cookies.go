package accounts

import (
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"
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

// maxTokens is more than browsers keep for one address, so that nobody can make
// acasa look for thousands of sessions.
const maxTokens = 200

// CookieTokens returns the sessions that a browser sent. acasa sets only one, but
// a script in the page of an app can add more, for a path or a whole domain.
func CookieTokens(r *http.Request) ([]string, error) {
	var tokens []string
	for _, c := range r.CookiesNamed(CookieName(r.TLS != nil)) {
		if !strings.HasPrefix(c.Value, TokenPrefix) || slices.Contains(tokens, c.Value) {
			continue
		}
		if len(tokens) == maxTokens {
			return nil, ErrTooManyCookies
		}
		tokens = append(tokens, c.Value)
	}
	return tokens, nil
}

// OnlySession finds the session among the tokens of one request. Those that mean
// nothing don't count. When two people are signed in, one of them was added, and
// nobody can tell which, so it returns ErrTwoPeople and never guesses.
func OnlySession(tokens []string, check func(token string) (Session, error)) (token string, only Session, err error) {
	for _, t := range tokens {
		session, err := check(t)
		switch {
		case errors.Is(err, ErrSignedOut):
		case err != nil:
			return "", Session{}, err
		case token == "":
			token, only = t, session
		case session.Account.ID != only.Account.ID:
			return "", Session{}, ErrTwoPeople
		}
	}
	if token == "" {
		return "", Session{}, ErrSignedOut
	}
	return token, only, nil
}

// ForgetAdded removes from the browser the cookies that a script can have added,
// and never the real one, which has Path=/ and no Domain. It is for ErrTwoPeople.
// Browsers don't say which path and domain a cookie has, so it names all that this
// request can have, the longest path first.
func ForgetAdded(answer http.Header, r *http.Request) {
	const longest, most = 1024, 16 << 10 // browsers ignore longer paths. The second is for all lines together
	path := r.URL.EscapedPath()
	if r.TLS != nil || !strings.HasPrefix(path, "/") {
		return // over HTTPS, the name of the cookie allows only the real one
	}
	domains := append([]string{""}, domainsOf(r.Host)...)
	size := 0
	for end := min(len(path), longest); end > 0; end-- {
		if end != len(path) && path[end-1] != '/' && path[end] != '/' || !plain(path[:end], "") {
			continue
		}
		for _, domain := range domains {
			where := "; Path=" + path[:end]
			if domain != "" {
				where += "; Domain=" + domain
			}
			// A cookie without a name, "=acasa_session=x", is sent like a real one.
			for _, cookie := range []string{PlainCookie + "=", "=gone"} {
				line := cookie + where + "; Max-Age=0"
				if line == PlainCookie+"=; Path=/; Max-Age=0" {
					continue // the real one
				}
				if size += len(line); size > most {
					return
				}
				answer.Add("Set-Cookie", line)
			}
		}
	}
}

// domainsOf returns the domains for which a page on this host can set cookies.
// An address, and a name that is a public suffix, have none: a browser would take
// a line with such a domain for the real cookie.
func domainsOf(host string) []string {
	host = strings.ToLower((&url.URL{Host: host}).Hostname())
	if _, err := netip.ParseAddr(host); err == nil || len(host) > 253 || !plain(host, "abcdefghijklmnopqrstuvwxyz0123456789-_.") {
		return nil
	}
	site, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return nil
	}
	var domains []string
	for ; len(host) >= len(site); _, host, _ = strings.Cut(host, ".") {
		domains = append(domains, host)
	}
	return domains
}

// plain says whether text can be part of a Set-Cookie line as it is.
func plain(text, only string) bool {
	return !strings.ContainsFunc(text, func(c rune) bool {
		return c <= ' ' || c > '~' || c == ';' || only != "" && !strings.ContainsRune(only, c)
	})
}
