package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/netbirdio/netbird/client/embed"

	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

const (
	embedStartTimeout = 30 * time.Second
	embedStopTimeout  = 10 * time.Second
)

// PeerInfo describes a connected NetBird peer (main or per-app).
type PeerInfo struct {
	ManagementURL string
	PubKey        string
	FQDN          string
	IP            string
	PublicURL     string
}

// RemotePeerIdentity is the live peer identity known directly by our own
// NetBird connection for a tunnel IP (Danger 9).
type RemotePeerIdentity struct {
	PubKey string
	FQDN   string
}

// Backend abstracts the NetBird embedded client lifecycle so the provider runs
// cleanly against real github.com/netbirdio/netbird/client/embed peers in
// production and against breakable local test harnesses offline.
type Backend interface {
	ConnectMain(ctx context.Context, managementURL, deviceName, setupKey string) (PeerInfo, error)
	DisconnectMain(ctx context.Context) error
	StartAppPeer(ctx context.Context, pubID, deviceName string, protocol v1alpha1.Protocol, audience v1alpha1.Audience, port uint16, exposeDomain string) (PeerInfo, net.Listener, error)
	StopAppPeer(ctx context.Context, pubID string) error
	PeerIdentityForIP(pubID string, ip netip.Addr) (RemotePeerIdentity, bool)
}

type embedAppHandle struct {
	client       *embed.Client
	exposeCancel context.CancelFunc
	exposeDone   chan struct{}
}

// EmbedBackend manages real rootless NetBird embedded peers via
// github.com/netbirdio/netbird/client/embed: one peer for acasa and one
// isolated peer per published app.
type EmbedBackend struct {
	stateDir string

	mu            sync.Mutex
	managementURL string
	setupKey      func() string // function so fmt never prints the setup key
	mainClient    *embed.Client
	apps          map[string]*embedAppHandle
}

// NewEmbedBackend constructs an EmbedBackend storing per-peer config/state
// files under stateDir (with 0700 directories and 0600 files). When stateDir
// is empty, peer configs and state stay strictly in memory.
func NewEmbedBackend(stateDir string) (*EmbedBackend, error) {
	if stateDir != "" {
		if err := ensureSecureDir(stateDir); err != nil {
			return nil, err
		}
	}
	return &EmbedBackend{
		stateDir: stateDir,
		apps:     make(map[string]*embedAppHandle),
	}, nil
}

// ConnectMain starts acasa's primary embedded NetBird peer against
// managementURL and returns its public key and address metadata.
func (b *EmbedBackend) ConnectMain(ctx context.Context, managementURL, deviceName, setupKey string) (PeerInfo, error) {
	cfgPath, statePath, err := b.peerPaths("main")
	if err != nil {
		return PeerInfo{}, err
	}
	client, err := newEmbedClient(deviceName, setupKey, managementURL, cfgPath, statePath)
	if err != nil {
		return PeerInfo{}, err
	}
	startCtx, cancel := context.WithTimeout(ctx, embedStartTimeout)
	defer cancel()
	if err := client.Start(startCtx); err != nil {
		return PeerInfo{}, err
	}
	if err := tightenPeerFiles(cfgPath, statePath); err != nil {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), embedStopTimeout)
		_ = client.Stop(stopCtx)
		stopCancel()
		return PeerInfo{}, err
	}

	full, err := client.Status()
	if err != nil {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), embedStopTimeout)
		_ = client.Stop(stopCtx)
		stopCancel()
		return PeerInfo{}, err
	}
	info := PeerInfo{
		ManagementURL: full.ManagementState.URL,
		PubKey:        strings.TrimSpace(full.LocalPeerState.PubKey),
		FQDN:          strings.TrimSpace(full.LocalPeerState.FQDN),
		IP:            strings.TrimSpace(full.LocalPeerState.IP),
	}
	if info.ManagementURL == "" {
		info.ManagementURL = managementURL
	}
	if info.PubKey == "" {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), embedStopTimeout)
		_ = client.Stop(stopCtx)
		stopCancel()
		return PeerInfo{}, errors.New("netbird peer returned empty public key")
	}

	keyCopy := setupKey
	b.mu.Lock()
	prev := b.mainClient
	b.mainClient = client
	b.managementURL = managementURL
	b.setupKey = func() string { return keyCopy }
	b.mu.Unlock()

	if prev != nil {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), embedStopTimeout)
		_ = prev.Stop(stopCtx)
		stopCancel()
	}
	return info, nil
}

// DisconnectMain stops all per-app peers and acasa's primary NetBird peer.
func (b *EmbedBackend) DisconnectMain(ctx context.Context) error {
	b.mu.Lock()
	main := b.mainClient
	b.mainClient = nil
	b.managementURL = ""
	b.setupKey = nil
	apps := make(map[string]*embedAppHandle, len(b.apps))
	for k, v := range b.apps {
		apps[k] = v
	}
	clear(b.apps)
	b.mu.Unlock()

	var firstErr error
	for _, h := range apps {
		if err := stopEmbedAppHandle(ctx, h); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if main != nil {
		stopCtx, cancel := context.WithTimeout(ctx, embedStopTimeout)
		err := main.Stop(stopCtx)
		cancel()
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// StartAppPeer starts one isolated embedded NetBird peer for pubID, listens on
// port inside its userspace network stack, and starts an Expose session when
// audience is AUDIENCE_INTERNET.
func (b *EmbedBackend) StartAppPeer(ctx context.Context, pubID, deviceName string, protocol v1alpha1.Protocol, audience v1alpha1.Audience, port uint16, exposeDomain string) (PeerInfo, net.Listener, error) {
	b.mu.Lock()
	mgmtURL := b.managementURL
	var setupKey string
	if b.setupKey != nil {
		setupKey = b.setupKey()
	}
	b.mu.Unlock()

	if mgmtURL == "" || setupKey == "" {
		return PeerInfo{}, nil, errors.New("netbird main peer is not connected")
	}

	cfgPath, statePath, err := b.peerPaths("app-" + pubID)
	if err != nil {
		return PeerInfo{}, nil, err
	}
	client, err := newEmbedClient(deviceName, setupKey, mgmtURL, cfgPath, statePath)
	if err != nil {
		return PeerInfo{}, nil, err
	}

	startCtx, cancel := context.WithTimeout(ctx, embedStartTimeout)
	err = client.Start(startCtx)
	cancel()
	if err != nil {
		return PeerInfo{}, nil, err
	}
	if err := tightenPeerFiles(cfgPath, statePath); err != nil {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), embedStopTimeout)
		_ = client.Stop(stopCtx)
		stopCancel()
		return PeerInfo{}, nil, err
	}

	ln, err := client.ListenTCP(fmt.Sprintf(":%d", port))
	if err != nil {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), embedStopTimeout)
		_ = client.Stop(stopCtx)
		stopCancel()
		return PeerInfo{}, nil, err
	}

	handle := &embedAppHandle{client: client}
	var publicURL string
	if audience == v1alpha1.Audience_AUDIENCE_INTERNET {
		expProto := embed.ExposeProtocolHTTP
		if protocol == v1alpha1.Protocol_PROTOCOL_TCP {
			expProto = embed.ExposeProtocolTCP
		}
		expCtx, expCancel := context.WithCancel(context.Background()) //nolint:gosec // canceled by StopAppPeer/DisconnectMain
		sess, expErr := client.Expose(ctx, embed.ExposeRequest{
			NamePrefix: deviceName,
			Domain:     exposeDomain,
			Port:       port,
			Protocol:   expProto,
		})
		if expErr != nil {
			expCancel()
			_ = ln.Close()
			stopCtx, stopCancel := context.WithTimeout(context.Background(), embedStopTimeout)
			_ = client.Stop(stopCtx)
			stopCancel()
			return PeerInfo{}, nil, expErr
		}
		publicURL = strings.TrimSpace(sess.ServiceURL)
		if publicURL == "" && sess.Domain != "" {
			if protocol == v1alpha1.Protocol_PROTOCOL_HTTP {
				publicURL = "https://" + strings.TrimSuffix(sess.Domain, ".")
			} else {
				publicURL = "tcp://" + strings.TrimSuffix(sess.Domain, ".")
			}
		}
		done := make(chan struct{})
		handle.exposeCancel = expCancel
		handle.exposeDone = done
		go func() {
			defer close(done)
			_ = sess.Wait(expCtx)
		}()
	}

	full, err := client.Status()
	if err != nil {
		_ = ln.Close()
		_ = stopEmbedAppHandle(context.Background(), handle)
		return PeerInfo{}, nil, err
	}
	info := PeerInfo{
		ManagementURL: full.ManagementState.URL,
		PubKey:        strings.TrimSpace(full.LocalPeerState.PubKey),
		FQDN:          strings.TrimSpace(full.LocalPeerState.FQDN),
		IP:            strings.TrimSpace(full.LocalPeerState.IP),
		PublicURL:     publicURL,
	}
	if info.ManagementURL == "" {
		info.ManagementURL = mgmtURL
	}

	b.mu.Lock()
	prev := b.apps[pubID]
	b.apps[pubID] = handle
	b.mu.Unlock()

	if prev != nil {
		_ = stopEmbedAppHandle(context.Background(), prev)
	}
	return info, ln, nil
}

// StopAppPeer stops the Expose session (if any) and embedded NetBird peer for pubID.
func (b *EmbedBackend) StopAppPeer(ctx context.Context, pubID string) error {
	b.mu.Lock()
	handle := b.apps[pubID]
	delete(b.apps, pubID)
	b.mu.Unlock()

	if handle == nil {
		return nil
	}
	return stopEmbedAppHandle(ctx, handle)
}

// PeerIdentityForIP resolves an active caller's WireGuard public key and FQDN
// live from the embedded peer's status recorder.
func (b *EmbedBackend) PeerIdentityForIP(pubID string, ip netip.Addr) (RemotePeerIdentity, bool) {
	b.mu.Lock()
	handle := b.apps[pubID]
	b.mu.Unlock()
	if handle == nil || handle.client == nil {
		return RemotePeerIdentity{}, false
	}
	pubKey, fqdn, ok := handle.client.IdentityForIP(ip.Unmap())
	if !ok || strings.TrimSpace(pubKey) == "" {
		return RemotePeerIdentity{}, false
	}
	return RemotePeerIdentity{
		PubKey: strings.TrimSpace(pubKey),
		FQDN:   strings.TrimSpace(fqdn),
	}, true
}

func stopEmbedAppHandle(ctx context.Context, h *embedAppHandle) error {
	if h == nil {
		return nil
	}
	if h.exposeCancel != nil {
		h.exposeCancel()
		if h.exposeDone != nil {
			<-h.exposeDone
		}
	}
	if h.client == nil {
		return nil
	}
	stopCtx, cancel := context.WithTimeout(ctx, embedStopTimeout)
	defer cancel()
	return h.client.Stop(stopCtx)
}

func newEmbedClient(deviceName, setupKey, managementURL, cfgPath, statePath string) (*embed.Client, error) {
	return embed.New(embed.Options{
		DeviceName:          deviceName,
		SetupKey:            setupKey,
		ManagementURL:       managementURL,
		ConfigPath:          cfgPath,
		StatePath:           statePath,
		LogOutput:           io.Discard,
		DisableClientRoutes: true,
		BlockLANAccess:      true,
	})
}

func (b *EmbedBackend) peerPaths(label string) (cfgPath, statePath string, err error) {
	if b.stateDir == "" {
		return "", "", nil
	}
	sum := sha256.Sum256([]byte(label))
	dir := filepath.Join(b.stateDir, "peers", hex.EncodeToString(sum[:16]))
	if err := ensureSecureDir(dir); err != nil {
		return "", "", err
	}
	return filepath.Join(dir, "config.json"), filepath.Join(dir, "state.json"), nil
}

func ensureSecureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700) //nolint:gosec // directory requires owner execute bit (0700)
}

func tightenPeerFiles(paths ...string) error {
	for _, p := range paths {
		if p == "" {
			continue
		}
		if _, err := os.Stat(p); err == nil {
			if err := os.Chmod(p, 0o600); err != nil {
				return err
			}
		}
	}
	return nil
}
