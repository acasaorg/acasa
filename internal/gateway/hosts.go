package gateway

import (
	"fmt"
	"html"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

// isAllowedHost checks whether r.Host matches one of the allowed host entries
// for this app, comparing case-insensitively without trailing dots or default
// ports (docs/design/2026-12-25-app-address.md).
func isAllowedHost(rawHost string, isTLS bool, appPort uint16, allowed []string) bool {
	reqHost, reqPort, ok := splitCanonicalHost(rawHost, isTLS)
	if !ok {
		return false
	}
	for _, entry := range allowed {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if strings.HasPrefix(entry, "*.") {
			suffix := strings.ToLower(strings.TrimSuffix(entry[1:], "."))
			if strings.HasSuffix(reqHost, suffix) && len(reqHost) > len(suffix) && portMatches(reqPort, appPort, isTLS) {
				return true
			}
			continue
		}
		allowHost, allowPort, hasExplicitPort, ok := splitAllowedEntry(entry, isTLS)
		if !ok {
			continue
		}
		if reqHost != allowHost {
			continue
		}
		if hasExplicitPort {
			if reqPort == allowPort {
				return true
			}
			continue
		}
		if portMatches(reqPort, appPort, isTLS) {
			return true
		}
	}
	return false
}

func portMatches(reqPort, appPort uint16, isTLS bool) bool {
	if appPort != 0 {
		return reqPort == appPort
	}
	return reqPort == defaultPortForScheme(isTLS)
}

func defaultPortForScheme(isTLS bool) uint16 {
	if isTLS {
		return 443
	}
	return 80
}

func splitCanonicalHost(raw string, isTLS bool) (host string, port uint16, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "/\\ \t\r\n@") {
		return "", 0, false
	}
	if strings.HasPrefix(raw, "[") {
		if strings.HasSuffix(raw, "]") {
			ip := raw[1 : len(raw)-1]
			addr, err := netip.ParseAddr(ip)
			if err != nil {
				return "", 0, false
			}
			return addr.Unmap().String(), defaultPortForScheme(isTLS), true
		}
		h, p, err := net.SplitHostPort(raw)
		if err != nil {
			return "", 0, false
		}
		addr, err := netip.ParseAddr(h)
		if err != nil {
			return "", 0, false
		}
		pNum, err := parsePort16(p)
		if err != nil {
			return "", 0, false
		}
		return addr.Unmap().String(), pNum, true
	}
	if strings.Count(raw, ":") == 1 {
		h, p, err := net.SplitHostPort(raw)
		if err != nil || h == "" {
			return "", 0, false
		}
		pNum, err := parsePort16(p)
		if err != nil {
			return "", 0, false
		}
		return canonicalHostName(h), pNum, true
	}
	if strings.Contains(raw, ":") {
		// Bare IPv6 literal without brackets is invalid in Host header.
		return "", 0, false
	}
	h := canonicalHostName(raw)
	if h == "" {
		return "", 0, false
	}
	return h, defaultPortForScheme(isTLS), true
}

func splitAllowedEntry(entry string, isTLS bool) (host string, port uint16, explicitPort bool, ok bool) {
	entry = strings.TrimSpace(entry)
	// Strip scheme if a provider URL such as "https://photos.example.org:8443" was passed.
	if idx := strings.Index(entry, "://"); idx >= 0 {
		scheme := strings.ToLower(entry[:idx])
		isTLS = scheme == "https"
		entry = entry[idx+3:]
		if slash := strings.IndexByte(entry, '/'); slash >= 0 {
			entry = entry[:slash]
		}
	}
	if strings.HasPrefix(entry, "[") {
		if strings.HasSuffix(entry, "]") {
			addr, err := netip.ParseAddr(entry[1 : len(entry)-1])
			if err != nil {
				return "", 0, false, false
			}
			return addr.Unmap().String(), 0, false, true
		}
		h, p, err := net.SplitHostPort(entry)
		if err != nil {
			return "", 0, false, false
		}
		addr, err := netip.ParseAddr(h)
		if err != nil {
			return "", 0, false, false
		}
		pNum, err := parsePort16(p)
		if err != nil {
			return "", 0, false, false
		}
		return addr.Unmap().String(), pNum, true, true
	}
	if addr, err := netip.ParseAddr(entry); err == nil {
		return addr.Unmap().String(), 0, false, true
	}
	if strings.Count(entry, ":") == 1 {
		h, p, err := net.SplitHostPort(entry)
		if err != nil || h == "" {
			return "", 0, false, false
		}
		pNum, err := parsePort16(p)
		if err != nil {
			return "", 0, false, false
		}
		return canonicalHostName(h), pNum, true, true
	}
	h := canonicalHostName(entry)
	if h == "" {
		return "", 0, false, false
	}
	return h, defaultPortForScheme(isTLS), false, true
}

func canonicalHostName(h string) string {
	h = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), "."))
	if addr, err := netip.ParseAddr(h); err == nil {
		return addr.Unmap().String()
	}
	return h
}

func parsePort16(s string) (uint16, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 || n > 65535 {
		return 0, fmt.Errorf("invalid port %q", s)
	}
	return uint16(n), nil
}

// localAllowedHosts returns the server's currently known host names and IP
// addresses, read dynamically so updated DHCP addresses work immediately.
func localAllowedHosts(extra []string) []string {
	hosts := []string{"localhost", "*.localhost", "127.0.0.1", "::1"}
	if name, err := os.Hostname(); err == nil {
		name = canonicalHostName(name)
		if name != "" {
			hosts = append(hosts, name)
			if !strings.HasSuffix(name, ".local") {
				hosts = append(hosts, name+".local")
			}
		}
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if ipNet, ok := a.(*net.IPNet); ok {
				if addr, ok := netip.AddrFromSlice(ipNet.IP); ok {
					addr = addr.Unmap()
					if !addr.IsUnspecified() && !addr.IsMulticast() {
						hosts = append(hosts, addr.String())
					}
				}
			}
		}
	}
	hosts = append(hosts, extra...)
	return hosts
}

// refuseUnknownHost returns 421 Misdirected Request. Browsers get a link-free
// explanation naming the address; non-browsers get a JSON error code.
func refuseUnknownHost(w http.ResponseWriter, r *http.Request) {
	if !opensPage(r) {
		answer(w, http.StatusMisdirectedRequest, "unknown_host")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusMisdirectedRequest)
	safeHost := html.EscapeString(r.Host)
	_, _ = fmt.Fprintf(w, `<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Unknown address</title></head>
<body style="font-family:system-ui,sans-serif;max-width:34rem;margin:4rem auto;padding:0 1.25rem;line-height:1.5">
<h1>Unknown address</h1>
<p><code>%s</code></p>
<p>acasa doesn't know this address yet. An admin can add it in the settings.</p>
</body>
</html>
`, safeHost)
}
