// Package wireguard implements acasa's rootless userspace WireGuard remote
// access provider core (canonical Curve25519 keygen & validation, stateless
// MakeDevice QR/config rendering with redacted secrets, deterministic tunnel
// IPv4 addressing with non-reused app IPs, serialized fail-closed SetDevices
// allowlists with synchronous connection cutoff, per-app tunnel isolation, and
// peer identification).
//
// See docs/architecture/remote-access.md and
// docs/design/2026-12-24-more-remote-access-providers.md.
package wireguard

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const (
	// ProviderName is the registered remote_access.v1alpha1 provider identifier.
	ProviderName = "wireguard"

	// FirstDeviceNumber is the lowest valid WireGuard device number (1 is the server).
	FirstDeviceNumber uint32 = 2
	// MaxDeviceNumber bounds device numbers mapped into the /16 tunnel subnet.
	// Layout inside <prefix> (e.g. 10.200.0.0/16):
	//   - <prefix>.0.1             : server interface IP (not directly routable unless published)
	//   - <prefix>.1.1 .. 15.254   : 3,810 monotonic non-reused per-app publication IPs
	//   - <prefix>.16.1 .. 253.254 : 60,452 deterministic device IPs (numbers 2..60000)
	MaxDeviceNumber uint32 = 60000

	// MaxDevices caps concurrent allowed devices in SetDevices.
	MaxDevices = 512
	// MaxPublications caps concurrent active per-app publications.
	MaxPublications = 256
	// maxTotalPubIPs is the non-reused app IP pool size (octets 1..15, hosts 1..254).
	maxTotalPubIPs = 15 * 254

	// DefaultListenPort is the default UDP port for the userspace WireGuard listener.
	DefaultListenPort uint16 = 51820

	maxPubIDLen = 128
)

var (
	// DefaultTunnelPrefix is acasa's default RFC 1918 /16 WireGuard tunnel space.
	DefaultTunnelPrefix = netip.MustParsePrefix("10.200.0.0/16")

	rfc1918Prefixes = []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.168.0.0/16"),
	}

	// ErrNotInitialized is returned when a tunnel packet or IdentifyPeer arrives
	// before acasad has sent its first SetDevices allowlist (fail closed).
	ErrNotInitialized = errors.New("wireguard provider has not received initial SetDevices allowlist")
	// ErrInvalidConfig is returned for invalid tunnel prefix, server key, or external endpoint.
	ErrInvalidConfig = errors.New("invalid wireguard provider configuration")
	// ErrInvalidKey is returned for malformed, non-canonical, all-zero, or low-order Curve25519 keys.
	ErrInvalidKey = errors.New("invalid Curve25519 key")
	// ErrInvalidDevice is returned for out-of-range numbers, duplicate keys/numbers, or bad pub IDs.
	ErrInvalidDevice = errors.New("invalid wireguard device entry")
	// ErrInvalidPublication is returned for malformed or unsupported publications.
	ErrInvalidPublication = errors.New("invalid wireguard publication")
	// ErrUnsupportedAudience is returned when internet reach is requested (WireGuard is private-only).
	ErrUnsupportedAudience = errors.New("wireguard only supports private_network publications")
	// ErrAccessDenied is returned when a device is unknown, has no allowed publications,
	// targets an ungranted publication, targets ServerIP directly, or attempts lateral traffic.
	ErrAccessDenied = errors.New("wireguard tunnel access denied")
	// ErrNoIdentityForTCP is returned when IdentifyTunnelPeer is called for a TCP publication.
	ErrNoIdentityForTCP = errors.New("TCP publications do not carry sign-in identity")
	// ErrEndpointUnreachable is returned when the external UDP reachability probe fails.
	ErrEndpointUnreachable = errors.New("wireguard external UDP endpoint is not reachable")
	// ErrLimitReached is returned when device or publication caps are exceeded.
	ErrLimitReached = errors.New("wireguard resource limit reached")

	pubIDRe    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
	dnsLabelRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	alphaTLDRe = regexp.MustCompile(`^[a-z]{2,63}$`)
	punyTLDRe  = regexp.MustCompile(`^xn--[a-z0-9-]{1,59}$`)

	// The 5 canonical (< p = 2^255-19, bit 255 == 0) low-order Curve25519 points (RFC 7748).
	// Combined with canonical range enforcement (bit 255 == 0 and u < p), this rejects
	// all 7 RFC 7748 low-order points AND all 7 MSB-set variants AND all >= p aliases.
	canonicalLowOrderPoints = [][32]byte{
		{0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
		{0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
		{0xe0, 0xeb, 0x7a, 0x7c, 0x3b, 0x41, 0xb8, 0xae, 0x16, 0x56, 0xe3, 0xfa, 0xf1, 0x9f, 0xc4, 0x6a, 0xda, 0x09, 0x8d, 0xeb, 0x9c, 0x32, 0xb1, 0xfd, 0x86, 0x62, 0x05, 0x16, 0x5f, 0x49, 0xb8, 0x00},
		{0x5f, 0x9c, 0x95, 0xbc, 0xa3, 0x50, 0x8c, 0x24, 0xb1, 0xd0, 0xb1, 0x55, 0x9c, 0x83, 0xef, 0x5b, 0x04, 0x44, 0x5c, 0xc4, 0x58, 0x1c, 0x8e, 0x86, 0xd8, 0x22, 0x4e, 0xdd, 0xd0, 0x9f, 0x11, 0x57},
		{0xec, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f},
	}
)

// Capabilities describes what the WireGuard provider supports per remote_access.v1alpha1.
type Capabilities struct {
	Provider         string
	SharesSingleApps bool
	ProvidesHTTPS    bool
	ManagesDevices   bool
	BestIdentity     string // "device"
	Audiences        []string
	Protocols        []string
}

// GetCapabilities returns the immutable WireGuard provider capabilities.
func GetCapabilities() Capabilities {
	return Capabilities{
		Provider:         ProviderName,
		SharesSingleApps: true,
		ProvidesHTTPS:    false,
		ManagesDevices:   true,
		BestIdentity:     "device",
		Audiences:        []string{"private_network"},
		Protocols:        []string{"http", "tcp"},
	}
}

// DeviceEntry mirrors remote_access.v1alpha1.Device.
type DeviceEntry struct {
	Subject        string   // Base64-encoded canonical 32-byte Curve25519 public key.
	Number         uint32   // Monotonic device number chosen by acasad (2..MaxDeviceNumber).
	PublicationIDs []string // Allowed publication IDs. Empty means NOTHING is reachable!
}

// MakeDeviceResult mirrors remote_access.v1alpha1.MakeDeviceResponse.
// Settings contains the device's WireGuard private key / QR text and MUST NEVER
// be logged, serialized to JSON, or saved on disk by the provider.
type MakeDeviceResult struct {
	Subject  string     `json:"subject"`
	Address  netip.Addr `json:"address"`
	Settings string     `json:"-"` // Secret WireGuard .conf / QR text; redacted everywhere.
}

// String redacts Settings.
func (r MakeDeviceResult) String() string {
	return fmt.Sprintf("MakeDeviceResult{Subject:%q, Address:%s, Settings:<redacted>}", r.Subject, r.Address)
}

// GoString redacts Settings.
func (r MakeDeviceResult) GoString() string { return r.String() }

// LogValue redacts Settings for slog.
func (r MakeDeviceResult) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("subject", r.Subject),
		slog.String("address", r.Address.String()),
	)
}

// Publication tracks one per-app address published inside the WireGuard tunnel.
type Publication struct {
	ID       string
	Protocol string // "http" or "tcp"
	Port     uint16
	Address  netip.Addr
}

// PeerIdentity is the result returned by IdentifyTunnelPeer for an HTTP tunnel request.
type PeerIdentity struct {
	Kind          string // always "device"
	Subject       string // caller's Curve25519 public key (base64)
	Realm         string // "wg:" + server public key (base64)
	PublicationID string
}

// RemovedDevice identifies a device (and its old tunnel IP) whose connections
// must be closed synchronously before SetDevices returns.
type RemovedDevice struct {
	Subject string
	Address netip.Addr
}

// RevokedAccess identifies a device/publication pair whose connections must be
// closed synchronously before SetDevices returns.
type RevokedAccess struct {
	Subject       string
	DeviceAddress netip.Addr
	PublicationID string
}

// CutOffEvent reports removed devices, revoked per-device publications, or
// unpublished app endpoints so the netstack closes live TCP/HTTP connections
// synchronously before SetDevices or Unpublish returns.
type CutOffEvent struct {
	RemovedDevices []RemovedDevice
	RevokedAccess  []RevokedAccess
	Unpublished    []Publication
}

// PortProber verifies from outside that the server's UDP endpoint is reachable
// before WireGuard is enabled (docs/architecture/remote-access.md).
type PortProber interface {
	ProbeUDP(ctx context.Context, endpoint string) error
}

// Config configures a userspace WireGuard Provider instance.
type Config struct {
	// TunnelPrefix must be a masked RFC 1918 IPv4 /16 prefix (defaults to 10.200.0.0/16).
	TunnelPrefix netip.Prefix
	// ExternalEndpoint is the public "host:port" placed in client QR configs.
	ExternalEndpoint string
	// ServerPrivateKey is optional; if nil, a fresh X25519 server key is generated.
	ServerPrivateKey *ecdh.PrivateKey
	// OnCutOff is invoked synchronously BEFORE SetDevices or Unpublish returns
	// whenever a device/publication is removed or narrowed.
	OnCutOff func(CutOffEvent)
}

type activeDevice struct {
	entry   DeviceEntry
	ip      netip.Addr
	pubSet  map[string]struct{}
	pubList []string
}

// Provider manages userspace WireGuard state: server identity/realm, stateless
// MakeDevice QR generation, monotonic non-reused per-app tunnel IP assignment,
// serialized fail-closed SetDevices allowlisting, and tunnel connection/identity
// authorization.
type Provider struct {
	// transitionMu serializes SetDevices and Unpublish state swaps together with
	// their synchronous OnCutOff callbacks in strict causal order while keeping
	// mu unlocked during OnCutOff so callbacks can read without deadlocking.
	transitionMu sync.Mutex

	mu                 sync.RWMutex
	prefix             netip.Prefix
	prefixBase         [4]byte
	serverIP           netip.Addr
	endpoint           string
	serverPriv         *ecdh.PrivateKey
	serverPubB64       string
	realm              string
	onCutOff           func(CutOffEvent)
	devicesInitialized bool
	devicesBySubject   map[string]*activeDevice
	devicesByIP        map[netip.Addr]*activeDevice
	pubsByID           map[string]*Publication
	pubsByIP           map[netip.Addr]*Publication
	nextPubIdx         uint32 // monotonic non-reused index in 0..maxTotalPubIPs-1
}

// NewProvider validates cfg and constructs a fail-closed WireGuard Provider.
// Before the first SetDevices call, zero devices are permitted into the tunnel.
func NewProvider(cfg Config) (*Provider, error) {
	prefix := cfg.TunnelPrefix
	if !prefix.IsValid() {
		prefix = DefaultTunnelPrefix
	}
	if err := validateTunnelPrefix(prefix); err != nil {
		return nil, err
	}
	if err := ValidateEndpoint(cfg.ExternalEndpoint); err != nil {
		return nil, err
	}
	// Prevent routing loop: ExternalEndpoint IP must NOT lie inside TunnelPrefix!
	if host, _, err := net.SplitHostPort(cfg.ExternalEndpoint); err == nil {
		if epAddr, err := netip.ParseAddr(host); err == nil && epAddr.Is4() && prefix.Contains(epAddr) {
			return nil, fmt.Errorf("%w: external endpoint %s lies inside tunnel prefix %s", ErrInvalidConfig, epAddr, prefix)
		}
	}

	priv := cfg.ServerPrivateKey
	if priv == nil {
		var err error
		priv, err = ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return nil, fmt.Errorf("generate wireguard server key: %w", err)
		}
	} else if priv.Curve() != ecdh.X25519() {
		return nil, fmt.Errorf("%w: server private key must use X25519 curve", ErrInvalidKey)
	}
	pubB64 := base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes())
	if _, err := ValidatePublicKey(pubB64); err != nil {
		return nil, err
	}
	base := prefix.Addr().As4()
	serverIP := netip.AddrFrom4([4]byte{base[0], base[1], 0, 1})

	return &Provider{
		prefix:           prefix,
		prefixBase:       base,
		serverIP:         serverIP,
		endpoint:         cfg.ExternalEndpoint,
		serverPriv:       priv,
		serverPubB64:     pubB64,
		realm:            "wg:" + pubB64,
		onCutOff:         cfg.OnCutOff,
		devicesBySubject: make(map[string]*activeDevice),
		devicesByIP:      make(map[netip.Addr]*activeDevice),
		pubsByID:         make(map[string]*Publication),
		pubsByIP:         make(map[netip.Addr]*Publication),
	}, nil
}

// Realm returns the Danger 1 realm identifier ("wg:" + server public key).
func (p *Provider) Realm() string { return p.realm }

// ServerPublicKey returns the base64-encoded Curve25519 public key of the server.
func (p *Provider) ServerPublicKey() string { return p.serverPubB64 }

// ServerIP returns the server's own tunnel interface address (<prefix>.0.1).
// For strict isolation, ServerIP is NOT directly reachable by tunnel peers;
// every reachable service (including acasa itself) must be explicitly
// published via Publish and granted in a device's PublicationIDs.
func (p *Provider) ServerIP() netip.Addr { return p.serverIP }

// DeviceIP deterministically maps a valid device number (2..MaxDeviceNumber) to
// its unique IPv4 address in <prefix>.16.1..<prefix>.252.53.
func (p *Provider) DeviceIP(number uint32) (netip.Addr, error) {
	if number < FirstDeviceNumber || number > MaxDeviceNumber {
		return netip.Addr{}, fmt.Errorf("%w: device number %d outside %d..%d", ErrInvalidDevice, number, FirstDeviceNumber, MaxDeviceNumber)
	}
	idx := number - FirstDeviceNumber // 0 .. 59998
	oct3 := byte((idx / 254) + 16)    // 16 .. 252 (leaves 0=server, 1..15=apps, 253..255 unused)
	oct4 := byte((idx % 254) + 1)     // 1 .. 254 (never .0 or .255)
	return netip.AddrFrom4([4]byte{p.prefixBase[0], p.prefixBase[1], oct3, oct4}), nil
}

// MakeDevice generates a fresh X25519 keypair and WireGuard client configuration
// text (for QR display) for device number without saving ANYTHING to disk or
// provider memory (#49: "Makes a key and saves nothing").
func (p *Provider) MakeDevice(number uint32) (MakeDeviceResult, error) {
	ip, err := p.DeviceIP(number)
	if err != nil {
		return MakeDeviceResult{}, err
	}
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return MakeDeviceResult{}, fmt.Errorf("generate device key: %w", err)
	}
	privBytes := priv.Bytes()
	defer clear(privBytes)

	privB64 := base64.StdEncoding.EncodeToString(privBytes)
	pubB64 := base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes())

	// AllowedIPs is strictly the acasa tunnel subnet (NEVER 0.0.0.0/0!),
	// so the client's unrelated internet traffic never routes through acasa.
	settings := fmt.Sprintf(
		"[Interface]\nPrivateKey = %s\nAddress = %s/32\n\n[Peer]\nPublicKey = %s\nEndpoint = %s\nAllowedIPs = %s\nPersistentKeepalive = 25\n",
		privB64, ip.String(), p.serverPubB64, p.endpoint, p.prefix.String(),
	)
	return MakeDeviceResult{
		Subject:  pubB64,
		Address:  ip,
		Settings: settings,
	}, nil
}

// Publish allocates a monotonic, never-reused tunnel IPv4 address
// (<prefix>.1.1..<prefix>.15.254) for one private HTTP or TCP publication so
// browsers never suffer same-origin cookie/localStorage collisions across
// unpublished apps. Calling Publish with an existing pubID updates its
// Protocol/Port in place while preserving its dedicated IP (per contract).
// Never widens reach to the internet.
func (p *Provider) Publish(pubID, protocol, audience string, port uint16) (Publication, error) {
	if !pubIDRe.MatchString(pubID) || len(pubID) > maxPubIDLen {
		return Publication{}, fmt.Errorf("%w: invalid publication ID %q", ErrInvalidPublication, pubID)
	}
	if audience != "private_network" {
		return Publication{}, fmt.Errorf("%w: got %q", ErrUnsupportedAudience, audience)
	}
	if protocol != "http" && protocol != "tcp" {
		return Publication{}, fmt.Errorf("%w: invalid protocol %q", ErrInvalidPublication, protocol)
	}
	if protocol == "tcp" && port == 0 {
		return Publication{}, fmt.Errorf("%w: TCP publication requires non-zero port", ErrInvalidPublication)
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if existing, exists := p.pubsByID[pubID]; exists {
		existing.Protocol = protocol
		existing.Port = port
		return *existing, nil
	}
	if len(p.pubsByID) >= MaxPublications || p.nextPubIdx >= maxTotalPubIPs {
		return Publication{}, ErrLimitReached
	}

	oct3 := byte((p.nextPubIdx / 254) + 1) // 1..15
	oct4 := byte((p.nextPubIdx % 254) + 1) // 1..254
	p.nextPubIdx++
	chosen := netip.AddrFrom4([4]byte{p.prefixBase[0], p.prefixBase[1], oct3, oct4})

	pub := Publication{
		ID:       pubID,
		Protocol: protocol,
		Port:     port,
		Address:  chosen,
	}
	p.pubsByID[pubID] = &pub
	p.pubsByIP[chosen] = &pub
	return pub, nil
}

// Unpublish removes a publication's tunnel IP mapping, prunes pubID from active
// devices' allowlists, and synchronously invokes OnCutOff BEFORE returning so
// active connections on the publication's IP close immediately. The IP address
// is never reused for another publication.
func (p *Provider) Unpublish(pubID string) error {
	p.transitionMu.Lock()
	defer p.transitionMu.Unlock()

	p.mu.Lock()
	pub, ok := p.pubsByID[pubID]
	if !ok {
		p.mu.Unlock()
		return ErrInvalidPublication
	}
	pubCopy := *pub
	delete(p.pubsByID, pubID)
	delete(p.pubsByIP, pub.Address)
	for _, dev := range p.devicesBySubject {
		if _, has := dev.pubSet[pubID]; has {
			delete(dev.pubSet, pubID)
			dev.pubList = slices.DeleteFunc(dev.pubList, func(id string) bool { return id == pubID })
			dev.entry.PublicationIDs = slices.Clone(dev.pubList)
		}
	}
	cb := p.onCutOff
	p.mu.Unlock()

	if cb != nil {
		cb(CutOffEvent{Unpublished: []Publication{pubCopy}})
	}
	return nil
}

// SetDevices atomically replaces the complete device allowlist from acasad.
//   - Refuses lists exceeding MaxDevices, invalid/non-canonical/low-order/server
//     public keys, out-of-range numbers, duplicate keys, or duplicate numbers.
//   - Serialized by transitionMu so concurrent SetDevices calls execute state
//     swaps and synchronous OnCutOff callbacks in strict causal order.
//   - Tears down connections for removed/reassigned devices BEFORE exposing any
//     reassigned IP -> Subject binding so in-flight packets can never be
//     attributed to a different device.
func (p *Provider) SetDevices(devices []DeviceEntry) error {
	if len(devices) > MaxDevices {
		return ErrLimitReached
	}

	nextBySubject := make(map[string]*activeDevice, len(devices))
	nextByIP := make(map[netip.Addr]*activeDevice, len(devices))
	seenNums := make(map[uint32]bool, len(devices))

	for _, d := range devices {
		if _, err := ValidatePublicKey(d.Subject); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidDevice, err)
		}
		if d.Subject == p.serverPubB64 {
			return fmt.Errorf("%w: device key matches server public key", ErrInvalidDevice)
		}
		if _, dupSubj := nextBySubject[d.Subject]; dupSubj {
			return fmt.Errorf("%w: duplicate device key %q", ErrInvalidDevice, d.Subject)
		}
		if seenNums[d.Number] {
			return fmt.Errorf("%w: duplicate device number %d", ErrInvalidDevice, d.Number)
		}
		ip, err := p.DeviceIP(d.Number)
		if err != nil {
			return err
		}
		if len(d.PublicationIDs) > MaxPublications {
			return ErrLimitReached
		}
		pubSet := make(map[string]struct{}, len(d.PublicationIDs))
		pubList := make([]string, 0, len(d.PublicationIDs))
		for _, pid := range d.PublicationIDs {
			if !pubIDRe.MatchString(pid) {
				return fmt.Errorf("%w: invalid publication ID %q", ErrInvalidDevice, pid)
			}
			if _, dup := pubSet[pid]; dup {
				continue
			}
			pubSet[pid] = struct{}{}
			pubList = append(pubList, pid)
		}
		slices.Sort(pubList)

		seenNums[d.Number] = true
		ad := &activeDevice{
			entry: DeviceEntry{
				Subject:        d.Subject,
				Number:         d.Number,
				PublicationIDs: pubList,
			},
			ip:      ip,
			pubSet:  pubSet,
			pubList: pubList,
		}
		nextBySubject[d.Subject] = ad
		nextByIP[ip] = ad
	}

	p.transitionMu.Lock()
	defer p.transitionMu.Unlock()

	// Phase 1: compute removals/narrowings and immediately revoke removed entries
	// from live maps BEFORE invoking OnCutOff, keeping reassigned IPs offline
	// until OnCutOff finishes closing the previous device's sockets.
	p.mu.Lock()
	var cutOff CutOffEvent
	for oldSubj, oldDev := range p.devicesBySubject {
		newDev, stillPresent := nextBySubject[oldSubj]
		if !stillPresent || newDev.entry.Number != oldDev.entry.Number {
			cutOff.RemovedDevices = append(cutOff.RemovedDevices, RemovedDevice{
				Subject: oldSubj,
				Address: oldDev.ip,
			})
			delete(p.devicesBySubject, oldSubj)
			delete(p.devicesByIP, oldDev.ip)
			continue
		}
		for pid := range oldDev.pubSet {
			if _, stillAllowed := newDev.pubSet[pid]; !stillAllowed {
				cutOff.RevokedAccess = append(cutOff.RevokedAccess, RevokedAccess{
					Subject:       oldSubj,
					DeviceAddress: oldDev.ip,
					PublicationID: pid,
				})
				delete(oldDev.pubSet, pid)
			}
		}
	}
	cb := p.onCutOff
	p.mu.Unlock()

	slices.SortFunc(cutOff.RemovedDevices, func(a, b RemovedDevice) int {
		return strings.Compare(a.Subject, b.Subject)
	})
	slices.SortFunc(cutOff.RevokedAccess, func(a, b RevokedAccess) int {
		if c := strings.Compare(a.Subject, b.Subject); c != 0 {
			return c
		}
		return strings.Compare(a.PublicationID, b.PublicationID)
	})

	if cb != nil && (len(cutOff.RemovedDevices) > 0 || len(cutOff.RevokedAccess) > 0) {
		cb(cutOff)
	}

	// Phase 2: install the complete validated allowlist now that revoked/old sockets are closed.
	p.mu.Lock()
	p.devicesBySubject = nextBySubject
	p.devicesByIP = nextByIP
	p.devicesInitialized = true
	p.mu.Unlock()
	return nil
}

// AuthorizeTunnelConnection enforces per-device, per-publication tunnel
// isolation (unmapping dual-stack IPv4-in-IPv6 addresses strictly to IPv4):
//   - Fails closed with ErrNotInitialized before the first SetDevices call.
//   - Rejects unknown source IPs, devices with empty PublicationIDs ("Empty
//     means nothing"), direct traffic to ServerIP, peer-to-peer lateral traffic,
//     and ungranted publications.
func (p *Provider) AuthorizeTunnelConnection(srcIP, dstIP netip.Addr) (DeviceEntry, Publication, error) {
	srcIP = srcIP.Unmap()
	dstIP = dstIP.Unmap()
	if !srcIP.Is4() || !dstIP.Is4() {
		return DeviceEntry{}, Publication{}, ErrAccessDenied
	}

	p.mu.RLock()
	defer p.mu.RUnlock()

	if !p.devicesInitialized {
		return DeviceEntry{}, Publication{}, ErrNotInitialized
	}
	dev, ok := p.devicesByIP[srcIP]
	if !ok || len(dev.pubSet) == 0 {
		return DeviceEntry{}, Publication{}, ErrAccessDenied
	}
	pub, ok := p.pubsByIP[dstIP]
	if !ok {
		return DeviceEntry{}, Publication{}, ErrAccessDenied
	}
	if _, allowed := dev.pubSet[pub.ID]; !allowed {
		return DeviceEntry{}, Publication{}, ErrAccessDenied
	}
	return cloneDeviceEntry(dev.entry), *pub, nil
}

// IdentifyTunnelPeer verifies a tunnel HTTP connection and returns the calling
// device's PeerIdentity (Kind: "device", Subject: public key, Realm: server key).
// Always refuses TCP publications (TCP carries no sign-in identity).
func (p *Provider) IdentifyTunnelPeer(srcIP, dstIP netip.Addr) (PeerIdentity, error) {
	dev, pub, err := p.AuthorizeTunnelConnection(srcIP, dstIP)
	if err != nil {
		return PeerIdentity{}, err
	}
	if pub.Protocol != "http" {
		return PeerIdentity{}, ErrNoIdentityForTCP
	}
	return PeerIdentity{
		Kind:          "device",
		Subject:       dev.Subject,
		Realm:         p.realm,
		PublicationID: pub.ID,
	}, nil
}

// VerifyExternalEndpoint probes the configured external UDP endpoint before
// enabling WireGuard so the admin gets immediate feedback if router port
// forwarding is missing (docs/architecture/remote-access.md).
func (p *Provider) VerifyExternalEndpoint(ctx context.Context, prober PortProber) error {
	if prober == nil {
		return ErrEndpointUnreachable
	}
	if err := prober.ProbeUDP(ctx, p.endpoint); err != nil {
		return fmt.Errorf("%w: %w", ErrEndpointUnreachable, err)
	}
	return nil
}

// ValidatePublicKey verifies that b64 is a canonical base64-encoded 32-byte
// Curve25519 public key strictly in [0, 2^255-19) (bit 255 == 0, preventing
// MSB-set low-order and key-aliasing bypasses) and rejects all RFC 7748
// low-order points.
func ValidatePublicKey(b64 string) ([32]byte, error) {
	var zero [32]byte
	if len(b64) != 44 {
		return zero, ErrInvalidKey
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(b64)
	if err != nil || len(raw) != 32 || base64.StdEncoding.EncodeToString(raw) != b64 {
		return zero, ErrInvalidKey
	}
	var out [32]byte
	copy(out[:], raw)

	// Reject bit 255 set (RFC 7748 masks bit 255, so bit 255 == 1 is always non-canonical).
	if out[31]&0x80 != 0 {
		return zero, fmt.Errorf("%w: non-canonical Curve25519 MSB set", ErrInvalidKey)
	}
	// Reject u >= p = 2^255 - 19 (out[31] == 0x7f, out[1..30] == 0xff, out[0] >= 0xed).
	if isCurve25519GEPrime(out) {
		return zero, fmt.Errorf("%w: non-canonical Curve25519 coordinate >= p", ErrInvalidKey)
	}
	for _, bad := range canonicalLowOrderPoints {
		if bytes.Equal(out[:], bad[:]) {
			return zero, fmt.Errorf("%w: low-order Curve25519 point rejected", ErrInvalidKey)
		}
	}
	if _, err := ecdh.X25519().NewPublicKey(out[:]); err != nil {
		return zero, ErrInvalidKey
	}
	return out, nil
}

func isCurve25519GEPrime(u [32]byte) bool {
	if u[31] != 0x7f || u[0] < 0xed {
		return false
	}
	for i := 1; i <= 30; i++ {
		if u[i] != 0xff {
			return false
		}
	}
	return true
}

func validateTunnelPrefix(prefix netip.Prefix) error {
	if !prefix.IsValid() || !prefix.Addr().Is4() || prefix.Bits() != 16 || prefix != prefix.Masked() {
		return fmt.Errorf("%w: tunnel prefix must be a masked IPv4 /16", ErrInvalidConfig)
	}
	for _, priv := range rfc1918Prefixes {
		if priv.Overlaps(prefix) && priv.Contains(prefix.Addr()) {
			return nil
		}
	}
	return fmt.Errorf("%w: tunnel prefix %s must be inside RFC 1918 private space", ErrInvalidConfig, prefix)
}

// ValidateEndpoint validates a WireGuard "host:port" endpoint string, blocking
// INI/newline injection, non-ASCII/signed ports, bracketed non-IPv6 hosts,
// hex/octal/short IPv4 loopback bypasses, .local/.localhost/.arpa domains,
// 4-in-6 literals, and non-global-unicast / Class-E / 0.0.0.0/8 IPs.
func ValidateEndpoint(endpoint string) error {
	if endpoint == "" || len(endpoint) > 260 || !utf8.ValidString(endpoint) {
		return fmt.Errorf("%w: invalid endpoint", ErrInvalidConfig)
	}
	for _, r := range endpoint {
		if !unicode.IsPrint(r) || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) || strings.ContainsRune("=\r\n#;", r) {
			return fmt.Errorf("%w: forbidden character in endpoint", ErrInvalidConfig)
		}
	}
	host, portStr, err := net.SplitHostPort(endpoint)
	if err != nil || host == "" || portStr == "" || portStr[0] == '0' {
		return fmt.Errorf("%w: endpoint must be host:port", ErrInvalidConfig)
	}
	for i := range len(portStr) {
		if portStr[i] < '0' || portStr[i] > '9' {
			return fmt.Errorf("%w: invalid port %q", ErrInvalidConfig, portStr)
		}
	}
	port, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || port == 0 {
		return fmt.Errorf("%w: port %q out of range", ErrInvalidConfig, portStr)
	}

	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Is4In6() || addr.Zone() != "" {
			return fmt.Errorf("%w: IPv4-mapped or zoned IP %s refused", ErrInvalidConfig, addr)
		}
		if addr.Is6() {
			if endpoint != "["+host+"]:"+portStr {
				return fmt.Errorf("%w: IPv6 endpoint must be canonically bracketed", ErrInvalidConfig)
			}
		} else {
			if strings.ContainsAny(endpoint, "[]") {
				return fmt.Errorf("%w: IPv4 endpoint must not be bracketed", ErrInvalidConfig)
			}
			v4 := addr.As4()
			if v4[0] == 0 || v4[0] >= 240 {
				return fmt.Errorf("%w: non-routable IPv4 %s", ErrInvalidConfig, addr)
			}
		}
		if !addr.IsGlobalUnicast() {
			return fmt.Errorf("%w: non-global-unicast endpoint IP %s", ErrInvalidConfig, addr)
		}
		return nil
	}

	// Hostname must never be bracketed and must have a valid public/ICANN-shaped TLD
	// (rejects hex/octal/short IPv4 like 0x7f.0.0.1, 0177.0.0.1, 127.1).
	if strings.ContainsAny(endpoint, "[]") || len(host) > 253 || host != strings.ToLower(host) || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return fmt.Errorf("%w: invalid endpoint hostname %q", ErrInvalidConfig, host)
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return fmt.Errorf("%w: endpoint hostname must be fully qualified", ErrInvalidConfig)
	}
	for _, lbl := range labels {
		if !dnsLabelRe.MatchString(lbl) {
			return fmt.Errorf("%w: invalid hostname label %q", ErrInvalidConfig, lbl)
		}
		if len(lbl) >= 4 && lbl[2] == '-' && lbl[3] == '-' && !strings.HasPrefix(lbl, "xn--") {
			return fmt.Errorf("%w: invalid R-LDH hostname label %q", ErrInvalidConfig, lbl)
		}
	}
	tld := labels[len(labels)-1]
	if !alphaTLDRe.MatchString(tld) && !punyTLDRe.MatchString(tld) {
		return fmt.Errorf("%w: invalid TLD %q", ErrInvalidConfig, tld)
	}
	switch tld {
	case "local", "localhost", "invalid", "arpa", "onion", "alt", "internal", "lan", "home":
		return fmt.Errorf("%w: reserved non-public TLD %q", ErrInvalidConfig, tld)
	}
	return nil
}

func cloneDeviceEntry(d DeviceEntry) DeviceEntry {
	d.PublicationIDs = slices.Clone(d.PublicationIDs)
	return d
}
