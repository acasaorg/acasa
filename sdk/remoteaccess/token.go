// SPDX-License-Identifier: AGPL-3.0-or-later

package remoteaccess

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
)

const (
	// HeaderGatewayToken proves that a request came through the provider.
	HeaderGatewayToken = "X-Acasa-Gateway-Token" //nolint:gosec // an HTTP header name, not a secret
	// HeaderPeerRef carries the provider's opaque reference to the caller.
	HeaderPeerRef = "X-Acasa-Peer-Ref"
)

var (
	// ErrEmptyGatewayToken is returned when Set is called with an empty token.
	ErrEmptyGatewayToken = errors.New("remoteaccess: gateway token must not be empty")
	// ErrNoGatewayToken is returned when forwarding is tried before Set.
	ErrNoGatewayToken = errors.New("remoteaccess: no gateway token is set")
)

// GatewayToken keeps the shared gateway secret in memory only. A new token
// replaces the old one. It is safe for concurrent use.
type GatewayToken struct {
	mu sync.RWMutex
	// A function, because fmt prints everything in private fields, but never
	// calls a function there.
	token func() []byte
}

// Set replaces the gateway token. An empty token is refused.
func (g *GatewayToken) Set(token string) error {
	if token == "" {
		return ErrEmptyGatewayToken
	}
	next := []byte(token)
	g.mu.Lock()
	if g.token != nil {
		clear(g.token())
	}
	g.token = func() []byte { return next }
	g.mu.Unlock()
	return nil
}

// Clear forgets the gateway token, so forwarding is refused until a new one is
// set.
func (g *GatewayToken) Clear() {
	g.mu.Lock()
	if g.token != nil {
		clear(g.token())
	}
	g.token = nil
	g.mu.Unlock()
}

// Has reports whether a gateway token is set.
func (g *GatewayToken) Has() bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.token != nil
}

// Check compares a token with the configured one in constant time.
func (g *GatewayToken) Check(token string) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.token == nil || token == "" {
		return false
	}
	return subtle.ConstantTimeCompare(g.token(), []byte(token)) == 1
}

// ForwardHeaders removes untrusted forwarding and identity headers from h,
// then adds the gateway token and the opaque caller reference. It refuses
// before a token has been set.
func (g *GatewayToken) ForwardHeaders(h http.Header, peerRef string) error {
	g.mu.RLock()
	if g.token == nil {
		g.mu.RUnlock()
		return ErrNoGatewayToken
	}
	token := string(g.token())
	g.mu.RUnlock()
	StripForwardHeaders(h)
	h.Set(HeaderGatewayToken, token)
	if peerRef == "" {
		h.Del(HeaderPeerRef)
	} else {
		h.Set(HeaderPeerRef, peerRef)
	}
	return nil
}

// VerifyForwardHeaders checks the gateway token on a request to acasad and
// returns the opaque caller reference. Duplicate token or peer-ref headers are
// refused. The caller must strip these headers before forwarding to an app.
func (g *GatewayToken) VerifyForwardHeaders(h http.Header) (peerRef string, ok bool) {
	tokens := h.Values(HeaderGatewayToken)
	if len(tokens) != 1 || !g.Check(tokens[0]) {
		return "", false
	}
	refs := h.Values(HeaderPeerRef)
	if len(refs) > 1 {
		return "", false
	}
	if len(refs) == 1 {
		return refs[0], true
	}
	return "", true
}

// Headers in which proxies name the address of a visitor, besides Forwarded and
// X-Forwarded-*.
var addressHeaders = []string{
	"X-Real-Ip", "X-Client-Ip", "True-Client-Ip", "X-Cluster-Client-Ip", "Fastly-Client-Ip", "Fly-Client-Ip",
	"Cf-Connecting-Ip", "Cf-Connecting-Ipv6", "Forwarded-For", "X-Original-Forwarded-For",
	"X-Envoy-External-Address", "Proxy-Client-Ip", "Wl-Proxy-Client-Ip",
}

// VisitorAddressHeaders lists the headers in which proxies name the address of a
// visitor. The visitor can send each of them too, so a provider never asks one
// who somebody is, unless its own proxy has replaced it.
func VisitorAddressHeaders() []string {
	return append([]string{"Forwarded", "X-Forwarded-For"}, addressHeaders...)
}

// IsVisitorAddressHeader reports whether a proxy could name the address of a
// visitor in this header. An underscore counts as a dash.
func IsVisitorAddressHeader(name string) bool {
	name = strings.ReplaceAll(strings.ToLower(name), "_", "-")
	return name == "forwarded" || name == "x-forwarded" || strings.HasPrefix(name, "x-forwarded-") ||
		slices.ContainsFunc(addressHeaders, func(known string) bool { return strings.EqualFold(known, name) })
}

// StripForwardHeaders removes headers from outside that could pretend to be a
// proxy, a signed-in identity or acasad itself. An underscore counts as a dash,
// because many app servers read both as the same header.
func StripForwardHeaders(h http.Header) {
	for key := range h {
		lower := strings.ReplaceAll(strings.ToLower(key), "_", "-")
		if IsVisitorAddressHeader(key) ||
			strings.HasPrefix(lower, "remote-") ||
			strings.HasPrefix(lower, "x-acasa-") ||
			lower == "proxy-authorization" {
			delete(h, key)
		}
	}
}
