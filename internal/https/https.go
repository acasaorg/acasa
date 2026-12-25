// Package https evaluates acasa's browser HTTPS posture (plain HTTP on day one,
// Tailscale, remote access provider, or user's own public domain via CertMagic),
// validates public ACME domain names, inspects request transport security without
// trusting spoofed proxy headers or self-signed mobile certificates, and
// allocates per-app internal loopback ports for the gateway.
// See docs/architecture/https.md and docs/architecture/apps.md.
package https

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

const (
	// DefaultMinAppPort is the lower bound of the internal loopback port range for gateway apps.
	DefaultMinAppPort = 18000
	// DefaultMaxAppPort is the upper bound of the internal loopback port range for gateway apps.
	DefaultMaxAppPort = 18999

	maxDomainLen     = 253
	maxLabelLen      = 63
	maxPortStateSize = 256 << 10
	maxStateDepth    = 4
)

var (
	// ErrInvalidDomain is returned when a hostname is unsuitable for public ACME/CertMagic TLS.
	ErrInvalidDomain = errors.New("domain is not a valid public hostname for browser-trusted HTTPS")
	// ErrInvalidAppID is returned for malformed app identifiers.
	ErrInvalidAppID = errors.New("invalid app id")
	// ErrNoFreePorts is returned when the configured internal port range is exhausted.
	ErrNoFreePorts = errors.New("no free internal loopback ports available")
	// ErrInvalidPortRange is returned when a port allocator range is out of bounds.
	ErrInvalidPortRange = errors.New("invalid internal port range")
	// ErrInsecurePermissions is returned when state directory or file permissions are too permissive or symlinked.
	ErrInsecurePermissions = errors.New("port state directory or file permissions are insecure")

	labelRe      = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	alphaTLDRe   = regexp.MustCompile(`^[a-z]{2,63}$`)
	punycodeRe   = regexp.MustCompile(`^xn--[a-z0-9](?:[a-z0-9-]{0,57}[a-z0-9])?$`)
	appIDRe      = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	asciiDigitRe = regexp.MustCompile(`^[0-9]{1,5}$`)

	// Reserved/private TLDs that can never obtain a browser-trusted public ACME certificate.
	privateTLDs = map[string]bool{
		"local":       true,
		"localhost":   true,
		"lan":         true,
		"home":        true,
		"arpa":        true,
		"internal":    true,
		"intranet":    true,
		"corp":        true,
		"invalid":     true,
		"test":        true,
		"example":     true,
		"localdomain": true,
		"onion":       true,
		"alt":         true,
	}
)

// Mode identifies how browser HTTPS is currently provided for acasa.
type Mode string

const (
	// ModePlainHTTP is the day-one home network mode (no self-signed browser warning).
	ModePlainHTTP Mode = "plain_http"
	// ModeTailscale provides browser-trusted HTTPS via Tailscale (*.ts.net).
	ModeTailscale Mode = "tailscale"
	// ModeRemoteProvider provides browser-trusted HTTPS via another remote access provider.
	ModeRemoteProvider Mode = "remote_provider"
	// ModeCustomDomain provides browser-trusted HTTPS via CertMagic for a user's domain.
	ModeCustomDomain Mode = "custom_domain"
)

// Config describes the server's active HTTPS capabilities.
// Each browser-trusted source requires both a valid domain AND its corresponding
// CertReady flag to be true before acasa reports browser-trusted HTTPS or
// redirects HTTP -> HTTPS (ensuring offline servers or unissued domains stay on
// plain HTTP without showing a browser certificate warning).
type Config struct {
	TailscaleDomain         string // e.g. "acasa.tail1234.ts.net"
	TailscaleCertReady      bool
	RemoteProviderDomain    string // e.g. "home.example.org" via Pangolin
	RemoteProviderCertReady bool
	CustomDomain            string // e.g. "home.mydomain.com" via CertMagic
	CustomDomainCertReady   bool
	PinnedMobileCert        bool // Separate self-signed cert pinned via QR for companion app only.
}

// Posture reports machine-readable HTTPS capabilities and setup-screen codes
// (never English sentences; UI renders translations from acasa-translations).
type Posture struct {
	Mode                     Mode     `json:"mode"`
	ActiveDomain             string   `json:"active_domain,omitempty"`
	BrowserTrustedTLS        bool     `json:"browser_trusted_tls"`
	PasskeysSupported        bool     `json:"passkeys_supported"`
	PWAInstallable           bool     `json:"pwa_installable"`
	ShowPlainHTTPWarning     bool     `json:"show_plain_http_warning"`
	SelfSignedBrowserAllowed bool     `json:"self_signed_browser_allowed"` // Always false per docs/architecture/https.md.
	PinnedMobileCertReady    bool     `json:"pinned_mobile_cert_ready"`
	AvailableHTTPSOptions    []string `json:"available_https_options"`
	PasskeyTrustedDomains    []string `json:"passkey_trusted_domains,omitempty"`
}

// EvaluatePosture computes the server's browser HTTPS posture from Config.
// It always guarantees SelfSignedBrowserAllowed == false so browsers never see
// a frightening certificate warning, and only enables browser-trusted HTTPS when
// a domain has an active, issued certificate (CertReady == true).
func EvaluatePosture(cfg Config) Posture {
	var trustedDomains []string
	activeMode := ModePlainHTTP
	var activeDomain string

	if cfg.CustomDomainCertReady {
		if d, err := ValidatePublicDomain(cfg.CustomDomain); err == nil {
			trustedDomains = append(trustedDomains, d)
			activeMode = ModeCustomDomain
			activeDomain = d
		}
	}
	if cfg.RemoteProviderCertReady {
		if d, err := ValidatePublicDomain(cfg.RemoteProviderDomain); err == nil {
			if !slices.Contains(trustedDomains, d) {
				trustedDomains = append(trustedDomains, d)
			}
			if activeMode == ModePlainHTTP {
				activeMode = ModeRemoteProvider
				activeDomain = d
			}
		}
	}
	if cfg.TailscaleCertReady {
		if d, err := ValidateTailscaleDomain(cfg.TailscaleDomain); err == nil {
			if !slices.Contains(trustedDomains, d) {
				trustedDomains = append(trustedDomains, d)
			}
			if activeMode == ModePlainHTTP {
				activeMode = ModeTailscale
				activeDomain = d
			}
		}
	}

	trusted := activeMode != ModePlainHTTP
	return Posture{
		Mode:                     activeMode,
		ActiveDomain:             activeDomain,
		BrowserTrustedTLS:        trusted,
		PasskeysSupported:        trusted,
		PWAInstallable:           trusted,
		ShowPlainHTTPWarning:     !trusted,
		SelfSignedBrowserAllowed: false,
		PinnedMobileCertReady:    cfg.PinnedMobileCert,
		AvailableHTTPSOptions:    []string{string(ModeTailscale), string(ModeRemoteProvider), string(ModeCustomDomain)},
		PasskeyTrustedDomains:    trustedDomains,
	}
}

// RequestStatus describes the transport security of one incoming browser request.
type RequestStatus struct {
	IsSecure             bool   `json:"is_secure"`
	Host                 string `json:"host"`
	PasskeysAvailable    bool   `json:"passkeys_available"`
	PWAInstallable       bool   `json:"pwa_installable"`
	ShowPlainHTTPWarning bool   `json:"show_plain_http_warning"`
	ShouldRedirectHTTPS  bool   `json:"should_redirect_https"`
}

// InspectOptions configures transport trust verification for InspectRequest.
type InspectOptions struct {
	// BrowserTrustedListener must be true ONLY when r arrived on acasad's
	// browser-trusted CertMagic/ACME TLS listener, NEVER on the separate
	// pinned self-signed companion-app TLS listener.
	BrowserTrustedListener bool

	// TrustedProxyDomain, if non-nil, verifies that r arrived over a trusted
	// remote access provider proxy connection AND returns the single canonical
	// public domain that proxy terminates TLS for (empty string if untrusted).
	TrustedProxyDomain func(*http.Request) string
}

// InspectRequest inspects whether an incoming HTTP request arrived over real
// browser-trusted HTTPS.
//   - Direct TLS requires BrowserTrustedListener == true, HandshakeComplete == true,
//     and normalized r.TLS.ServerName == host (preventing SNI-vs-Host confusion and
//     preventing the pinned self-signed mobile cert from ever counting as browser HTTPS).
//   - Proxy TLS requires TrustedProxyDomain(r) to return the exact matching domain
//     and a single X-Forwarded-Proto: https header.
//   - Trailing-dot hosts (e.g. "acasa.tail1234.ts.net.") are never treated as
//     passkey-eligible origins because browsers treat them as distinct origins.
//   - ShouldRedirectHTTPS is true ONLY when a browser-trusted certificate is active
//     for the request's exact host (never redirecting http://acasa.local).
func InspectRequest(r *http.Request, posture Posture, opts InspectOptions) RequestStatus {
	if r == nil {
		return RequestStatus{ShowPlainHTTPWarning: true}
	}
	host, hasTrailingDot, validHost := parseRequestHost(r.Host)
	if !validHost {
		return RequestStatus{ShowPlainHTTPWarning: true}
	}

	trustedSet := normalizedTrustedDomains(posture.PasskeyTrustedDomains)
	hostTrusted := !hasTrailingDot && trustedSet[host]

	isBrowserTLS := false
	if r.TLS != nil && opts.BrowserTrustedListener && r.TLS.HandshakeComplete && !hasTrailingDot {
		sni, sniDot, sniOK := parseRequestHost(r.TLS.ServerName)
		if sniOK && !sniDot && sni == host && hostTrusted {
			isBrowserTLS = true
		}
	}

	isProxyTLS := false
	if !isBrowserTLS && opts.TrustedProxyDomain != nil && !hasTrailingDot && hostTrusted {
		if proxyDomain, err := ValidatePublicDomain(opts.TrustedProxyDomain(r)); err == nil && proxyDomain == host {
			protos := r.Header.Values("X-Forwarded-Proto")
			if len(protos) == 1 && strings.EqualFold(strings.TrimSpace(protos[0]), "https") {
				isProxyTLS = true
			}
		}
	}

	browserSecure := isBrowserTLS || isProxyTLS
	anyTLS := r.TLS != nil || isProxyTLS

	return RequestStatus{
		IsSecure:             browserSecure,
		Host:                 host,
		PasskeysAvailable:    browserSecure,
		PWAInstallable:       browserSecure,
		ShowPlainHTTPWarning: !browserSecure,
		ShouldRedirectHTTPS:  !anyTLS && hostTrusted,
	}
}

// PasskeyMatchesHost reports whether a passkey bound to rpID can work on
// requestHost (UI/routing pre-check per docs/architecture/accounts.md; real
// WebAuthn authentication still verifies clientDataJSON.origin and rpIdHash).
// Rejects IP addresses, .local hostnames, malformed hosts, and trailing dots.
func PasskeyMatchesHost(requestHost, rpID string) bool {
	if strings.HasSuffix(strings.TrimSpace(rpID), ".") {
		return false
	}
	rp, err := ValidatePublicDomain(rpID)
	if err != nil {
		return false
	}
	h, hasTrailingDot, ok := parseRequestHost(requestHost)
	if !ok || hasTrailingDot {
		return false
	}
	return h == rp
}

// ValidatePublicDomain checks that raw is a strict ASCII public DNS hostname
// eligible for a browser-trusted ACME/CertMagic certificate (rejecting non-ASCII
// chars, IPs including hex/mixed-radix IPv4, wildcards, reserved/private TLDs,
// malformed R-LDH labels, ports, paths, and trailing/leading hyphens).
func ValidatePublicDomain(raw string) (string, error) {
	if !isStrictASCII(raw) {
		return "", fmt.Errorf("%w: must be pure ASCII", ErrInvalidDomain)
	}
	d := strings.ToLower(strings.Trim(raw, " \t"))
	d = strings.TrimSuffix(d, ".")
	if d == "" || len(d) > maxDomainLen {
		return "", fmt.Errorf("%w: empty or too long", ErrInvalidDomain)
	}
	if strings.ContainsAny(d, ":/?#@\\ \t\r\n*[]%") {
		return "", fmt.Errorf("%w: contains disallowed characters", ErrInvalidDomain)
	}
	if _, err := netip.ParseAddr(d); err == nil {
		return "", fmt.Errorf("%w: IP addresses cannot use public ACME DNS certificates", ErrInvalidDomain)
	}
	labels := strings.Split(d, ".")
	if len(labels) < 2 {
		return "", fmt.Errorf("%w: single-label hostname", ErrInvalidDomain)
	}
	tld := labels[len(labels)-1]
	if privateTLDs[tld] {
		return "", fmt.Errorf("%w: reserved or private TLD .%s", ErrInvalidDomain, tld)
	}
	// RFC 3696 / ICANN TLD rule: TLD must be all ASCII letters or a valid xn-- A-label.
	// This also blocks hex/mixed-radix IPv4 like 127.0.0.0x1 or 192.168.1.0x0a.
	if !alphaTLDRe.MatchString(tld) && !punycodeRe.MatchString(tld) {
		return "", fmt.Errorf("%w: invalid public TLD .%s", ErrInvalidDomain, tld)
	}
	for _, lbl := range labels {
		if len(lbl) == 0 || len(lbl) > maxLabelLen || !labelRe.MatchString(lbl) {
			return "", fmt.Errorf("%w: invalid DNS label %q", ErrInvalidDomain, lbl)
		}
		// RFC 5891 §4.2.3.1: "--" in positions 3-4 is reserved exclusively for valid xn-- A-labels.
		if len(lbl) >= 4 && lbl[2] == '-' && lbl[3] == '-' && !punycodeRe.MatchString(lbl) {
			return "", fmt.Errorf("%w: invalid R-LDH label %q", ErrInvalidDomain, lbl)
		}
	}
	return d, nil
}

// ValidateTailscaleDomain validates a Tailscale MagicDNS HTTPS hostname
// (<machine>.<tailnet>.ts.net — strictly 4 DNS labels).
func ValidateTailscaleDomain(raw string) (string, error) {
	d, err := ValidatePublicDomain(raw)
	if err != nil {
		return "", err
	}
	labels := strings.Split(d, ".")
	if len(labels) != 4 || labels[2] != "ts" || labels[3] != "net" {
		return "", fmt.Errorf("%w: expected <machine>.<tailnet>.ts.net hostname", ErrInvalidDomain)
	}
	return d, nil
}

// parseRequestHost strictly parses an HTTP Host header or TLS SNI value per RFC 3986.
// Returns (normalizedLowerHost, hadTrailingDot, ok). Rejects invalid ports,
// unmatched brackets, brackets around DNS names, whitespace, paths, and userinfo.
func parseRequestHost(raw string) (string, bool, bool) {
	if raw == "" || !isStrictASCII(raw) {
		return "", false, false
	}
	if strings.ContainsAny(raw, " \t\r\n/?#@\\") {
		return "", false, false
	}

	hostPart := raw
	if strings.HasPrefix(raw, "[") {
		// Bracketed IPv6 literal only: [addr] or [addr]:port.
		end := strings.IndexByte(raw, ']')
		if end <= 1 {
			return "", false, false
		}
		lit := raw[1:end]
		rest := raw[end+1:]
		if rest != "" {
			if !strings.HasPrefix(rest, ":") || !isValidPortString(rest[1:]) {
				return "", false, false
			}
		}
		if strings.Contains(lit, "%") {
			return "", false, false
		}
		addr, err := netip.ParseAddr(lit)
		if err != nil || !addr.Is6() {
			return "", false, false
		}
		return addr.String(), false, true
	}

	if strings.ContainsAny(raw, "[]") {
		return "", false, false
	}
	if colon := strings.LastIndexByte(raw, ':'); colon >= 0 {
		// Multiple colons without brackets is invalid in HTTP Host headers.
		if strings.IndexByte(raw, ':') != colon {
			return "", false, false
		}
		if !isValidPortString(raw[colon+1:]) {
			return "", false, false
		}
		hostPart = raw[:colon]
	}

	if hostPart == "" || len(hostPart) > maxDomainLen+1 {
		return "", false, false
	}
	if addr, err := netip.ParseAddr(hostPart); err == nil {
		if !addr.Is4() {
			return "", false, false
		}
		return addr.String(), false, true
	}

	hadDot := strings.HasSuffix(hostPart, ".")
	clean := strings.ToLower(strings.TrimSuffix(hostPart, "."))
	if clean == "" || len(clean) > maxDomainLen {
		return "", false, false
	}
	labels := strings.Split(clean, ".")
	for _, lbl := range labels {
		if len(lbl) == 0 || len(lbl) > maxLabelLen || !labelRe.MatchString(lbl) {
			return "", false, false
		}
	}
	return clean, hadDot, true
}

func isValidPortString(p string) bool {
	if !asciiDigitRe.MatchString(p) {
		return false
	}
	n, err := strconv.Atoi(p)
	return err == nil && n >= 1 && n <= 65535
}

func isStrictASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 || s[i] < 0x20 || s[i] == 0x7f {
			return false
		}
	}
	return true
}

func normalizedTrustedDomains(domains []string) map[string]bool {
	out := make(map[string]bool, len(domains))
	for _, raw := range domains {
		if d, err := ValidatePublicDomain(raw); err == nil {
			out[d] = true
		}
	}
	return out
}

// PortAllocator assigns stable internal loopback ports (127.0.0.1:<port>) to
// installed apps so containers are reachable only through the gateway.
type PortAllocator struct {
	mu       sync.Mutex
	saveMu   sync.Mutex
	minPort  int
	maxPort  int
	assigned map[string]int // appID -> port
	used     map[int]string // port -> appID
	reserved map[int]bool
	isBusy   func(port int) bool
}

// PortAllocatorOption configures a PortAllocator.
type PortAllocatorOption func(*PortAllocator)

// WithReservedPorts marks specific ports in the range as off-limits.
func WithReservedPorts(ports ...int) PortAllocatorOption {
	return func(a *PortAllocator) {
		for _, p := range ports {
			a.reserved[p] = true
		}
	}
}

// WithBusyProbe installs a callback that returns true if a loopback port is
// currently bound by another host process. Called outside internal locks.
func WithBusyProbe(fn func(port int) bool) PortAllocatorOption {
	return func(a *PortAllocator) {
		a.isBusy = fn
	}
}

// NewPortAllocator creates an internal loopback port allocator for [minPort, maxPort].
func NewPortAllocator(minPort, maxPort int, opts ...PortAllocatorOption) (*PortAllocator, error) {
	if minPort < 1024 || maxPort > 65535 || minPort > maxPort {
		return nil, fmt.Errorf("%w: [%d, %d] must be within 1024..65535", ErrInvalidPortRange, minPort, maxPort)
	}
	a := &PortAllocator{
		minPort:  minPort,
		maxPort:  maxPort,
		assigned: make(map[string]int),
		used:     make(map[int]string),
		reserved: make(map[int]bool),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(a)
		}
	}
	return a, nil
}

// Allocate returns the app's existing internal loopback port or assigns the
// lowest available port in [minPort, maxPort]. Busy probes run outside a.mu so
// readers and writers are never blocked or deadlocked.
func (a *PortAllocator) Allocate(appID string) (int, error) {
	if !isValidAppID(appID) {
		return 0, fmt.Errorf("%w: %q", ErrInvalidAppID, appID)
	}
	skippedBusy := make(map[int]bool)

	for {
		a.mu.Lock()
		if p, ok := a.assigned[appID]; ok {
			a.mu.Unlock()
			return p, nil
		}
		candidate := 0
		for p := a.minPort; p <= a.maxPort; p++ {
			if a.reserved[p] || skippedBusy[p] {
				continue
			}
			if _, taken := a.used[p]; taken {
				continue
			}
			candidate = p
			break
		}
		if candidate == 0 {
			a.mu.Unlock()
			return 0, ErrNoFreePorts
		}
		if a.isBusy == nil {
			a.assigned[appID] = candidate
			a.used[candidate] = appID
			a.mu.Unlock()
			return candidate, nil
		}
		probe := a.isBusy
		a.mu.Unlock()

		if probe(candidate) {
			skippedBusy[candidate] = true
			continue
		}

		// Re-acquire lock and commit if still free.
		a.mu.Lock()
		if p, ok := a.assigned[appID]; ok {
			a.mu.Unlock()
			return p, nil
		}
		if _, taken := a.used[candidate]; !taken && !a.reserved[candidate] {
			a.assigned[appID] = candidate
			a.used[candidate] = appID
			a.mu.Unlock()
			return candidate, nil
		}
		a.mu.Unlock()
	}
}

// ListenAddr returns "127.0.0.1:<port>" for an allocated app.
func (a *PortAllocator) ListenAddr(appID string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, ok := a.assigned[appID]
	if !ok {
		return "", false
	}
	return fmt.Sprintf("127.0.0.1:%d", p), true
}

// Release frees the port assigned to appID.
func (a *PortAllocator) Release(appID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p, ok := a.assigned[appID]; ok {
		delete(a.assigned, appID)
		delete(a.used, p)
	}
}

// Snapshot returns a copy of all current appID -> port assignments.
func (a *PortAllocator) Snapshot() map[string]int {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[string]int, len(a.assigned))
	for id, p := range a.assigned {
		out[id] = p
	}
	return out
}

type portStateFile struct {
	Version     int            `json:"version"`
	Assignments map[string]int `json:"assignments"`
}

// SaveState atomically persists current port assignments to dir/fileName using
// os.Root, serialized via saveMu, verifying non-symlink 0700 directory
// permissions, temp file + fsync + rename + directory fsync (propagating folder
// sync errors per AGENTS.md).
func (a *PortAllocator) SaveState(dir, fileName string) error {
	if err := validateStatePath(dir, fileName); err != nil {
		return err
	}
	a.saveMu.Lock()
	defer a.saveMu.Unlock()

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 || dirInfo.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%w: state dir must be a real directory with mode 0700", ErrInsecurePermissions)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	snap := portStateFile{
		Version:     1,
		Assignments: a.Snapshot(),
	}
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	tmpName := "." + fileName + "-" + rand.Text() + ".tmp"
	f, err := root.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = root.Remove(tmpName)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := root.Rename(tmpName, fileName); err != nil {
		return err
	}
	cleanup = false

	dirF, err := root.Open(".")
	if err != nil {
		return fmt.Errorf("open state dir for sync: %w", err)
	}
	return errors.Join(dirF.Sync(), dirF.Close())
}

// LoadState restores persisted port assignments from dir/fileName inside os.Root,
// verifying non-symlink private permissions (0700 dir, 0600 file), strict JSON
// (no duplicate/case-folded keys, no unknown fields, non-null assignments, no
// trailing tokens), app ID syntax, range bounds, and uniqueness before replacing
// memory state.
func (a *PortAllocator) LoadState(dir, fileName string) error {
	if err := validateStatePath(dir, fileName); err != nil {
		return err
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 || dirInfo.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%w: state dir must be a real directory with mode 0700", ErrInsecurePermissions)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	// Refuse relative symlinks inside root via Lstat before OpenFile (since
	// Go's os.Root.OpenFile follows relative in-root symlinks).
	lst, err := root.Lstat(fileName)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if !lst.Mode().IsRegular() || lst.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: state file must be a regular non-symlink file", ErrInsecurePermissions)
	}

	f, err := root.OpenFile(fileName, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(lst, st) || !st.Mode().IsRegular() {
		return fmt.Errorf("%w: state file changed or not regular", ErrInsecurePermissions)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%w: state file mode %#o must not be group/world accessible", ErrInsecurePermissions, st.Mode().Perm())
	}
	if st.Size() > maxPortStateSize {
		return errors.New("port state file exceeds maximum size")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxPortStateSize+1))
	if err != nil {
		return fmt.Errorf("read port state file: %w", err)
	}
	if len(raw) > maxPortStateSize {
		return errors.New("port state file exceeds maximum size")
	}

	parsed, err := decodeStrictPortState(raw)
	if err != nil {
		return err
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	newAssigned := make(map[string]int, len(parsed.Assignments))
	newUsed := make(map[int]string, len(parsed.Assignments))
	for id, port := range parsed.Assignments {
		if !isValidAppID(id) {
			return fmt.Errorf("%w: %q", ErrInvalidAppID, id)
		}
		if port < a.minPort || port > a.maxPort || a.reserved[port] {
			return fmt.Errorf("%w: port %d for %s out of range", ErrInvalidPortRange, port, id)
		}
		if prev, dup := newUsed[port]; dup {
			return fmt.Errorf("duplicate port %d assigned to %s and %s", port, prev, id)
		}
		newAssigned[id] = port
		newUsed[port] = id
	}
	a.assigned = newAssigned
	a.used = newUsed
	return nil
}

func validateStatePath(dir, fileName string) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("state directory is required")
	}
	if fileName == "" || strings.ContainsAny(fileName, "/\\\x00") || fileName == "." || fileName == ".." {
		return errors.New("invalid state file name")
	}
	return nil
}

func isValidAppID(id string) bool {
	return len(id) >= 2 && len(id) <= 48 && appIDRe.MatchString(id)
}

func decodeStrictPortState(raw []byte) (portStateFile, error) {
	if err := checkStrictStateJSON(raw); err != nil {
		return portStateFile{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var parsed portStateFile
	if err := dec.Decode(&parsed); err != nil {
		return portStateFile{}, err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return portStateFile{}, errors.New("trailing data in port state file")
	}
	if parsed.Version != 1 {
		return portStateFile{}, fmt.Errorf("unsupported port state version %d", parsed.Version)
	}
	if parsed.Assignments == nil {
		return portStateFile{}, errors.New("port state file missing non-null assignments object")
	}
	return parsed, nil
}

func checkStrictStateJSON(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return errors.New("port state root must be a JSON object")
	}
	return walkStrictStateObject(dec, 1)
}

func walkStrictStateObject(dec *json.Decoder, depth int) error {
	if depth > maxStateDepth {
		return errors.New("port state JSON nesting too deep")
	}
	seen := make([]string, 0, 4)
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := kTok.(string)
		if !ok {
			return errors.New("expected string key in port state JSON")
		}
		// Enforce exact lowercase keys at root ("version", "assignments") so Go's
		// EqualFold struct matching can never silently match "VERSION" or "Assignments".
		if depth == 1 && key != "version" && key != "assignments" {
			return fmt.Errorf("unexpected root key %q in port state JSON", key)
		}
		for _, prev := range seen {
			if strings.EqualFold(prev, key) {
				return fmt.Errorf("duplicate key %q in port state JSON", key)
			}
		}
		seen = append(seen, key)

		valTok, err := dec.Token()
		if err != nil {
			return err
		}
		if d, isDelim := valTok.(json.Delim); isDelim {
			if d != '{' {
				return errors.New("unexpected array in port state JSON")
			}
			if err := walkStrictStateObject(dec, depth+1); err != nil {
				return err
			}
		} else if depth == 1 && key == "assignments" {
			return errors.New("assignments must be a JSON object")
		}
	}
	_, err := dec.Token()
	return err
}
