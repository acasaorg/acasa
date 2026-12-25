// Package provider implements the remote_access.v1alpha1 plugin contract on
// top of providers/wireguard/tunnel. It runs without root and without a host
// network interface.
package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/providers/wireguard/tunnel"
	"github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

const (
	providerName   = "wireguard"
	defaultPort    = uint16(51820)
	serverKeyFile  = "server.key"
	maxServerKeySz = 1024
)

var defaultNetwork = netip.MustParsePrefix("10.199.0.0/23")

const settingsSchema = `{
  "type": "object",
  "properties": {
    "endpoint": {
      "type": "string",
      "description": "Public hostname or IP address that remote devices connect to"
    },
    "port": {
      "type": "integer",
      "minimum": 0,
      "maximum": 65535,
      "description": "UDP port for WireGuard traffic (default 51820)"
    },
    "network": {
      "type": "string",
      "description": "Private IPv4 /23 prefix for the tunnel (default 10.199.0.0/23)"
    }
  },
  "additionalProperties": false
}`

// Config configures a WireGuard Provider.
type Config struct {
	// StateDir persists server.key (0600) so the provider keeps its realm across
	// restarts. When empty, an ephemeral key is kept only in memory.
	StateDir string
	// DefaultNetwork is used when Connect omits "network". Defaults to 10.199.0.0/23.
	DefaultNetwork netip.Prefix
	// DefaultPort is used when Connect omits "port". Defaults to 51820.
	DefaultPort uint16
	// DefaultEndpoint is used when Connect omits "endpoint" or before Connect.
	DefaultEndpoint string
	// ReachabilityCheck optionally verifies that the UDP port is reachable from
	// outside before opening the tunnel.
	ReachabilityCheck func(ctx context.Context, host string, port uint16) error
}

type connectSettings struct {
	Endpoint *string `json:"endpoint"`
	Port     *uint16 `json:"port"`
	Network  *string `json:"network"`
}

type deviceRecord struct {
	key            tunnel.PublicKey
	number         uint8
	publicationIDs map[string]bool
}

type peerRecord struct {
	device tunnel.PublicKey
	seq    uint64
}

// Provider implements remoteaccess.Provider for rootless WireGuard.
type Provider struct {
	cfg          Config
	serverKey    func() tunnel.PrivateKey // a function, so that fmt never prints the key
	serverPub    tunnel.PublicKey
	realm        string
	gatewayToken remoteaccess.GatewayToken

	// lifecycleMu serializes Connect, Disconnect, Publish, and Unpublish
	// listener/tunnel transitions so concurrent calls cannot leak tunnels or
	// resurrect STATE_READY after Disconnect.
	lifecycleMu sync.Mutex

	mu        sync.Mutex
	state     v1alpha1.State
	errorCode string
	endpoint  string
	port      uint16
	network   netip.Prefix
	tun       *tunnel.Tunnel
	pubs      map[string]*publication
	devices   []deviceRecord
	peerRefs  map[string]map[string]peerRecord
	peerSeq   uint64
	watchers  map[chan struct{}]struct{}
	nextApp   uint8
}

// New constructs a WireGuard Provider, loading or creating server.key when
// StateDir is set. Device private keys are never persisted.
func New(cfg Config) (*Provider, error) {
	if !cfg.DefaultNetwork.IsValid() {
		cfg.DefaultNetwork = defaultNetwork
	}
	if !isValidTunnelNetwork(cfg.DefaultNetwork) {
		return nil, tunnel.ErrBadNetwork
	}
	if cfg.DefaultPort == 0 && cfg.StateDir != "" {
		cfg.DefaultPort = defaultPort
	}
	if cfg.DefaultEndpoint != "" && !isValidEndpointHost(cfg.DefaultEndpoint) {
		return nil, errors.New("wireguard: invalid default endpoint")
	}
	priv, err := loadOrCreateServerKey(cfg.StateDir)
	if err != nil {
		return nil, err
	}
	pub, err := priv.Public()
	if err != nil {
		clear(priv[:])
		return nil, err
	}
	return &Provider{
		cfg:       cfg,
		serverKey: func() tunnel.PrivateKey { return priv },
		serverPub: pub,
		realm:     pub.String(),
		state:     v1alpha1.State_STATE_OFF,
		endpoint:  cfg.DefaultEndpoint,
		port:      cfg.DefaultPort,
		network:   cfg.DefaultNetwork,
		pubs:      map[string]*publication{},
		peerRefs:  map[string]map[string]peerRecord{},
		watchers:  map[chan struct{}]struct{}{},
		nextApp:   1,
	}, nil
}

// Realm returns the provider's realm identifier (the server's public key).
func (p *Provider) Realm() string { return p.realm }

// Close stops all active proxies and closes the WireGuard tunnel.
func (p *Provider) Close() error {
	_, err := p.Disconnect(context.Background(), &v1alpha1.DisconnectRequest{})
	return err
}

// GetCapabilities reports the immutable capabilities of the WireGuard provider.
func (p *Provider) GetCapabilities(context.Context, *v1alpha1.GetCapabilitiesRequest) (*v1alpha1.GetCapabilitiesResponse, error) {
	return &v1alpha1.GetCapabilitiesResponse{
		Provider:         providerName,
		SharesSingleApps: true,
		ProvidesHttps:    false,
		Audiences:        []v1alpha1.Audience{v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK},
		Protocols:        []v1alpha1.Protocol{v1alpha1.Protocol_PROTOCOL_HTTP, v1alpha1.Protocol_PROTOCOL_TCP},
		BestIdentity:     v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE,
		SettingsSchema:   settingsSchema,
		ManagesDevices:   true,
	}, nil
}

// SetGatewayToken replaces the in-memory gateway token used when forwarding
// HTTP requests to acasad.
func (p *Provider) SetGatewayToken(_ context.Context, req *v1alpha1.SetGatewayTokenRequest) (*v1alpha1.SetGatewayTokenResponse, error) {
	if err := p.gatewayToken.Set(req.GetToken()); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &v1alpha1.SetGatewayTokenResponse{}, nil
}

// Connect parses settings, optionally verifies external UDP reachability,
// opens the userspace WireGuard tunnel, applies current devices, and starts
// listeners for all published apps.
func (p *Provider) Connect(ctx context.Context, req *v1alpha1.ConnectRequest) (*v1alpha1.ConnectResponse, error) {
	endpoint, port, network, err := p.parseConnectSettings(req.GetSettings())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}

	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()

	if p.cfg.ReachabilityCheck != nil && endpoint != "" {
		if err := p.cfg.ReachabilityCheck(ctx, endpoint, port); err != nil {
			p.stopAllAndSetState(v1alpha1.State_STATE_FAILED, "port_unreachable")
			return nil, status.Error(codes.FailedPrecondition, "wireguard UDP port is not reachable from outside")
		}
	}

	// Tear down any previous tunnel before opening a new one.
	p.stopAllAndSetState(v1alpha1.State_STATE_WORKING, "")

	tun, err := tunnel.Open(tunnel.Config{
		PrivateKey: p.serverKey(),
		Port:       port,
		Network:    network,
	})
	if err != nil {
		p.stopAllAndSetState(v1alpha1.State_STATE_FAILED, "tunnel_open_failed")
		return nil, status.Errorf(codes.Internal, "open wireguard tunnel: %v", err)
	}

	p.mu.Lock()
	p.tun = tun
	p.endpoint = endpoint
	p.port = tun.Port()
	p.network = network
	p.state = v1alpha1.State_STATE_READY
	p.errorCode = ""
	err = p.applyDevicesLocked()
	var specs []pubSpec
	if err == nil {
		specs = make([]pubSpec, 0, len(p.pubs))
		for _, pub := range p.pubs {
			pub.gen++
			specs = append(specs, pub.snapshot())
		}
	}
	p.notifyLocked()
	p.mu.Unlock()

	if err != nil {
		p.stopAllAndSetState(v1alpha1.State_STATE_FAILED, "apply_devices_failed")
		return nil, status.Errorf(codes.Internal, "apply devices: %v", err)
	}

	for _, spec := range specs {
		if startErr := p.startPublication(tun, spec); startErr != nil {
			p.markPublicationFailed(spec, "listen_failed")
		}
	}
	return &v1alpha1.ConnectResponse{}, nil
}

// Disconnect stops all publication listeners, closes the tunnel, and clears
// active peer references.
func (p *Provider) Disconnect(context.Context, *v1alpha1.DisconnectRequest) (*v1alpha1.DisconnectResponse, error) {
	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()
	p.stopAllAndSetState(v1alpha1.State_STATE_OFF, "")
	return &v1alpha1.DisconnectResponse{}, nil
}

// WatchStatus sends the current full snapshot immediately and then every change
// until ctx ends.
func (p *Provider) WatchStatus(ctx context.Context, _ *v1alpha1.WatchStatusRequest, send func(*v1alpha1.WatchStatusResponse) error) error {
	ch := make(chan struct{}, 1)
	p.mu.Lock()
	p.watchers[ch] = struct{}{}
	initial := p.snapshotLocked()
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.watchers, ch)
		p.mu.Unlock()
	}()

	if err := send(initial); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
		p.mu.Lock()
		snap := p.snapshotLocked()
		p.mu.Unlock()
		if err := send(snap); err != nil {
			return err
		}
	}
}

func (p *Provider) parseConnectSettings(raw string) (endpoint string, port uint16, network netip.Prefix, err error) {
	endpoint = p.cfg.DefaultEndpoint
	port = p.cfg.DefaultPort
	network = p.cfg.DefaultNetwork
	if strings.TrimSpace(raw) == "" {
		return endpoint, port, network, nil
	}
	var parsed connectSettings
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&parsed); err != nil {
		return "", 0, netip.Prefix{}, fmt.Errorf("invalid settings: %w", err)
	}
	if parsed.Endpoint != nil {
		if *parsed.Endpoint != "" && !isValidEndpointHost(*parsed.Endpoint) {
			return "", 0, netip.Prefix{}, errors.New("invalid endpoint host")
		}
		endpoint = *parsed.Endpoint
	}
	if parsed.Port != nil {
		port = *parsed.Port
	}
	if parsed.Network != nil && *parsed.Network != "" {
		prefix, err := netip.ParsePrefix(*parsed.Network)
		if err != nil || !isValidTunnelNetwork(prefix) {
			return "", 0, netip.Prefix{}, tunnel.ErrBadNetwork
		}
		network = prefix
	}
	return endpoint, port, network, nil
}

func (p *Provider) snapshotLocked() *v1alpha1.WatchStatusResponse {
	pubs := make([]*v1alpha1.Publication, 0, len(p.pubs))
	for _, pub := range p.pubs {
		pubs = append(pubs, &v1alpha1.Publication{
			Id:        pub.id,
			State:     pub.state,
			Urls:      slices.Clone(pub.urls),
			ErrorCode: pub.errorCode,
		})
	}
	slices.SortFunc(pubs, func(a, b *v1alpha1.Publication) int {
		return strings.Compare(a.GetId(), b.GetId())
	})
	return &v1alpha1.WatchStatusResponse{
		State:        p.state,
		ErrorCode:    p.errorCode,
		Publications: pubs,
		Realm:        p.realm,
	}
}

func (p *Provider) notifyLocked() {
	for ch := range p.watchers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (p *Provider) stopAllAndSetState(state v1alpha1.State, errorCode string) {
	p.mu.Lock()
	tun := p.tun
	p.tun = nil
	p.state = state
	p.errorCode = errorCode
	runners := make([]*pubRunner, 0, len(p.pubs))
	for _, pub := range p.pubs {
		pub.gen++
		if pub.runner != nil {
			runners = append(runners, pub.runner)
			pub.runner = nil
		}
		pub.state = v1alpha1.State_STATE_OFF
		pub.urls = nil
		pub.errorCode = ""
	}
	clear(p.peerRefs)
	p.notifyLocked()
	p.mu.Unlock()

	for _, r := range runners {
		r.stop()
	}
	if tun != nil {
		tun.Close()
	}
}

func (p *Provider) applyDevicesLocked() error {
	if p.tun == nil {
		return nil
	}
	list := make([]tunnel.Device, 0, len(p.devices))
	for _, d := range p.devices {
		var apps []uint8
		for id := range d.publicationIDs {
			if pub, ok := p.pubs[id]; ok && pub.appNum >= 1 && pub.appNum <= 254 {
				apps = append(apps, pub.appNum)
			}
		}
		slices.Sort(apps)
		list = append(list, tunnel.Device{
			Key:    d.key,
			Number: d.number,
			Apps:   apps,
		})
	}
	return p.tun.SetDevices(list)
}

func isValidTunnelNetwork(prefix netip.Prefix) bool {
	return prefix.IsValid() && prefix.Addr().Is4() && prefix.Bits() == 23 && prefix.Masked() == prefix && prefix.Addr().IsPrivate()
}

func isValidEndpointHost(host string) bool {
	if host == "" {
		return false
	}
	return !strings.ContainsFunc(host, func(r rune) bool {
		return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-:", r)
	})
}

func loadOrCreateServerKey(dir string) (tunnel.PrivateKey, error) {
	if dir == "" {
		return tunnel.NewPrivateKey()
	}
	path := filepath.Join(dir, serverKeyFile)
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return tunnel.PrivateKey{}, err
	case !info.Mode().IsRegular():
		return tunnel.PrivateKey{}, fmt.Errorf("wireguard: %s is not a regular file", path)
	default:
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0) //nolint:gosec // fixed state path
		if err != nil {
			return tunnel.PrivateKey{}, err
		}
		raw, readErr := io.ReadAll(io.LimitReader(f, maxServerKeySz))
		closeErr := f.Close()
		if err := errors.Join(readErr, closeErr); err != nil {
			return tunnel.PrivateKey{}, err
		}
		decoded, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(string(raw)))
		clear(raw)
		if err != nil || len(decoded) != len(tunnel.PrivateKey{}) {
			clear(decoded)
			return tunnel.PrivateKey{}, fmt.Errorf("wireguard: %s is invalid", path)
		}
		var key tunnel.PrivateKey
		copy(key[:], decoded)
		clear(decoded)
		if _, err := key.Public(); err != nil {
			clear(key[:])
			return tunnel.PrivateKey{}, err
		}
		return key, nil
	}

	key, err := tunnel.NewPrivateKey()
	if err != nil {
		return tunnel.PrivateKey{}, err
	}
	if err := saveServerKey(dir, path, key); err != nil {
		clear(key[:])
		return tunnel.PrivateKey{}, err
	}
	return key, nil
}

func saveServerKey(dir, path string, key tunnel.PrivateKey) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	encoded := []byte(base64.StdEncoding.EncodeToString(key[:]) + "\n")
	defer clear(encoded)

	tmp, err := os.CreateTemp(dir, ".server.key-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_, wErr := tmp.Write(encoded)
	if err := errors.Join(wErr, tmp.Chmod(0o600), tmp.Sync(), tmp.Close()); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil { //nolint:forbidigo // atomic write of our own key file
		_ = os.Remove(tmpName)
		return err
	}
	d, err := os.Open(dir) //nolint:gosec // fixed state dir
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
