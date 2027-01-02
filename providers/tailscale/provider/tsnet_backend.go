package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/types/logger"

	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

const (
	keyFetchTimeout = 10 * time.Second
	maxKeyBodyBytes = 64 << 10
)

// TSNetConfig configures a live tsnet-backed Backend.
type TSNetConfig struct {
	Mode     Mode
	StateDir string
	// Approval is the ID of what an admin has approved. With another one, the node
	// starts without its old identity. Empty keeps the identity, which is only for tests.
	Approval              string
	AllowLoopbackHTTP     bool
	AllowInsecureTestHTTP bool
	HTTPClient            *http.Client
}

// TSNetBackend implements Backend, AsyncConnector, and ListenerProvider using
// embedded tailscale.com/tsnet nodes. One main node serves acasa and household
// apps; every app with shared_outside=true runs in its own isolated node.
type TSNetBackend struct {
	mode                  Mode
	stateDir              string
	approval              string
	allowLoopbackHTTP     bool
	allowInsecureTestHTTP bool
	httpClient            *http.Client

	mu           sync.Mutex
	mainSrv      *tsnet.Server
	mainLC       *local.Client
	controlURL   string
	serverPubKey string
	authKey      func() string // hidden behind closure so fmt never prints secret auth keys
	apps         map[string]*tsnetApp
}

type tsnetApp struct {
	pubID     string
	hostname  string
	placement Placement
	srv       *tsnet.Server // nil when sharing mainSrv
	lc        *local.Client
	ln        net.Listener
	ctrlURL   string
	serverKey string
}

// NewTSNetBackend constructs a live tsnet Backend storing state under stateDir
// with 0700 directories and 0600 files.
func NewTSNetBackend(cfg TSNetConfig) (*TSNetBackend, error) {
	if cfg.Mode != ModeTailscale && cfg.Mode != ModeHeadscale {
		return nil, fmt.Errorf("tsnet backend: invalid mode %q", cfg.Mode)
	}
	if strings.TrimSpace(cfg.StateDir) == "" {
		return nil, errors.New("tsnet backend: StateDir is required")
	}
	if err := ensurePrivateDir(cfg.StateDir); err != nil {
		return nil, err
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{
			Timeout: keyFetchTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("refusing redirect while fetching control server public key")
			},
		}
	}
	return &TSNetBackend{
		mode:                  cfg.Mode,
		stateDir:              cfg.StateDir,
		approval:              cfg.Approval,
		allowLoopbackHTTP:     cfg.AllowLoopbackHTTP,
		allowInsecureTestHTTP: cfg.AllowInsecureTestHTTP,
		httpClient:            hc,
		apps:                  make(map[string]*tsnetApp),
	}, nil
}

// ConnectMain satisfies Backend by delegating to ConnectMainAsync with a nil callback.
func (b *TSNetBackend) ConnectMain(ctx context.Context, controlURL, hostname, authKey string) (NodeStatus, error) {
	return b.ConnectMainAsync(ctx, controlURL, hostname, authKey, nil)
}

// ConnectMainAsync starts acasa's main tsnet node, pins ControlURL in code
// (ignoring TS_CONTROL_URL), emits sign-in links via onStatus, verifies the
// active control URL from LocalClient.GetPrefs, and returns when Running.
func (b *TSNetBackend) ConnectMainAsync(ctx context.Context, controlURL, hostname, authKey string, onStatus func(NodeStatus)) (NodeStatus, error) {
	return b.ConnectMainWithTags(ctx, controlURL, hostname, authKey, nil, onStatus)
}

// ConnectMainWithTags starts acasa's main tsnet node with optional ACL tags
// (required for hosting Tailscale Services).
func (b *TSNetBackend) ConnectMainWithTags(ctx context.Context, controlURL, hostname, authKey string, tags []string, onStatus func(NodeStatus)) (NodeStatus, error) {
	dir := filepath.Join(b.stateDir, "main")
	if err := ensurePrivateDir(dir); err != nil {
		return NodeStatus{}, err
	}

	serverPubKey := ""
	if keyStr, err := b.fetchServerPubKey(ctx, controlURL); err == nil {
		serverPubKey = keyStr
	} else if b.mode == ModeHeadscale {
		return NodeStatus{}, fmt.Errorf("fetch control server public key: %w", err)
	}

	// Close any prior main node before starting a new one on the same state directory.
	b.mu.Lock()
	old := b.mainSrv
	b.mainSrv = nil
	b.mainLC = nil
	b.controlURL = ""
	b.serverPubKey = ""
	b.authKey = nil
	b.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	if err := b.forgetOther(); err != nil {
		return NodeStatus{}, fmt.Errorf("forget the old network: %w", err)
	}

	srv := &tsnet.Server{
		Dir:           dir,
		Hostname:      hostname,
		AuthKey:       authKey,
		ControlURL:    controlURL,
		AdvertiseTags: slices.Clone(tags),
		Logf:          logger.Discard,
		UserLogf:      logger.Discard,
	}
	if err := srv.Start(); err != nil {
		_ = srv.Close()
		return NodeStatus{}, err
	}
	tightenStatePerms(dir)

	lc, err := srv.LocalClient()
	if err != nil {
		_ = srv.Close()
		return NodeStatus{}, err
	}

	b.mu.Lock()
	b.mainSrv = srv
	b.mainLC = lc
	b.controlURL = controlURL
	b.serverPubKey = serverPubKey
	ak := authKey
	b.authKey = func() string { return ak }
	b.mu.Unlock()

	st, err := b.waitNodeReady(ctx, lc, controlURL, serverPubKey, onStatus)
	tightenStatePerms(dir)
	if err != nil {
		return NodeStatus{}, err
	}
	return st, b.hasJoined()
}

// RejoinMain implements Rejoiner.
func (b *TSNetBackend) RejoinMain(ctx context.Context, onStatus func(NodeStatus)) (NodeStatus, error) {
	b.mu.Lock()
	lc, controlURL, serverPubKey := b.mainLC, b.controlURL, b.serverPubKey
	b.mu.Unlock()
	if lc == nil {
		return NodeStatus{}, errors.New("main node is not connected")
	}
	if err := waitNodeOut(ctx, lc); err != nil {
		return NodeStatus{}, err
	}
	onStatus(NodeStatus{ControlURL: controlURL, ServerPubKey: serverPubKey, NeedsAdmin: true})
	return b.waitNodeReady(ctx, lc, controlURL, serverPubKey, onStatus)
}

// waitNodeOut returns when the network doesn't let the node in any more, and has asked
// for a page to sign in again.
func waitNodeOut(ctx context.Context, lc *local.Client) error {
	watcher, err := lc.WatchIPNBus(ctx, ipn.NotifyInitialState)
	if err != nil {
		return err
	}
	defer func() { _ = watcher.Close() }()
	for {
		n, err := watcher.Next()
		switch {
		case err != nil:
			return err
		case n.State == nil:
		case *n.State == ipn.NeedsLogin:
			return lc.StartLoginInteractive(ctx)
		case *n.State == ipn.NeedsMachineAuth:
			return nil
		}
	}
}

// DisconnectMain closes every app node and acasa's main node.
func (b *TSNetBackend) DisconnectMain(context.Context) error {
	b.mu.Lock()
	main := b.mainSrv
	apps := make([]*tsnetApp, 0, len(b.apps))
	for _, a := range b.apps {
		apps = append(apps, a)
	}
	clear(b.apps)
	b.mainSrv = nil
	b.mainLC = nil
	b.controlURL = ""
	b.serverPubKey = ""
	b.authKey = nil
	b.mu.Unlock()

	var errs []error
	for _, a := range apps {
		if a.ln != nil {
			if err := a.ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				errs = append(errs, err)
			}
		}
		if a.srv != nil {
			if err := a.srv.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				errs = append(errs, err)
			}
		}
	}
	if main != nil {
		if err := main.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// PublishApp satisfies Backend when no listener is requested.
func (b *TSNetBackend) PublishApp(ctx context.Context, pubID, name string, placement Placement, protocol v1alpha1.Protocol, port uint32) (NodeStatus, error) {
	st, ln, err := b.ListenApp(ctx, pubID, name, placement, protocol, port, nil)
	if err != nil {
		return NodeStatus{}, err
	}
	if ln != nil {
		_ = ln.Close()
	}
	return st, nil
}

// ListenApp creates a listener on either acasa's main node or a dedicated
// isolated tsnet node (when placement == PlacementDedicatedNode).
func (b *TSNetBackend) ListenApp(ctx context.Context, pubID, name string, placement Placement, protocol v1alpha1.Protocol, port uint32, onStatus func(NodeStatus)) (NodeStatus, net.Listener, error) {
	b.mu.Lock()
	mainSrv := b.mainSrv
	mainLC := b.mainLC
	ctrlURL := b.controlURL
	serverKey := b.serverPubKey
	var authKey string
	if b.authKey != nil {
		authKey = b.authKey()
	}
	b.mu.Unlock()

	if mainSrv == nil || mainLC == nil || ctrlURL == "" {
		return NodeStatus{}, nil, errors.New("main node is not connected")
	}

	var (
		srv   *tsnet.Server
		owned *tsnet.Server
		lc    *local.Client
		st    NodeStatus
		err   error
	)

	if placement == PlacementDedicatedNode {
		b.mu.Lock()
		prev := b.apps[pubID]
		if prev != nil && prev.ln != nil {
			_ = prev.ln.Close()
			prev.ln = nil
		}
		canReuse := prev != nil && prev.srv != nil && prev.placement == PlacementDedicatedNode &&
			prev.ctrlURL == ctrlURL && prev.hostname == name
		if canReuse {
			owned = prev.srv
			srv = prev.srv
			lc = prev.lc
		} else if prev != nil {
			delete(b.apps, pubID)
		}
		b.mu.Unlock()

		if canReuse {
			st, err = b.readNodeStatus(ctx, lc, ctrlURL, serverKey)
			if err != nil {
				return NodeStatus{}, nil, err
			}
		} else {
			if prev != nil && prev.srv != nil {
				_ = prev.srv.Close()
			}
			appDir := filepath.Join(b.stateDir, "apps", safeAppDirName(pubID))
			if err = ensurePrivateDir(appDir); err != nil {
				return NodeStatus{}, nil, err
			}
			owned = &tsnet.Server{
				Dir:        appDir,
				Hostname:   name,
				AuthKey:    authKey,
				ControlURL: ctrlURL,
				Logf:       logger.Discard,
				UserLogf:   logger.Discard,
			}
			if err = owned.Start(); err != nil {
				_ = owned.Close()
				return NodeStatus{}, nil, err
			}
			tightenStatePerms(appDir)
			lc, err = owned.LocalClient()
			if err != nil {
				_ = owned.Close()
				return NodeStatus{}, nil, err
			}
			st, err = b.waitNodeReady(ctx, lc, ctrlURL, serverKey, onStatus)
			tightenStatePerms(appDir)
			if err != nil {
				_ = owned.Close()
				return NodeStatus{}, nil, err
			}
			srv = owned
		}
	} else {
		b.mu.Lock()
		prev := b.apps[pubID]
		if prev != nil {
			if prev.ln != nil {
				_ = prev.ln.Close()
				prev.ln = nil
			}
			delete(b.apps, pubID)
		}
		b.mu.Unlock()
		if prev != nil && prev.srv != nil {
			_ = prev.srv.Close()
		}
		srv = mainSrv
		lc = mainLC
		st, err = b.readNodeStatus(ctx, lc, ctrlURL, serverKey)
		if err != nil {
			return NodeStatus{}, nil, err
		}
	}

	listenPort := effectiveListenPort(b.mode, b.allowInsecureTestHTTP, protocol, port)
	addr := ":" + strconv.FormatUint(uint64(listenPort), 10)

	var ln net.Listener
	switch {
	case placement == PlacementService:
		// Danger 5: Services use TCP mode with PROXY protocol v2 so we can verify
		// both the PROXY sender and local connection peer via double-WhoIs.
		sl, slErr := srv.ListenService("svc:"+name, tsnet.ServiceModeTCP{
			Port:                 uint16(listenPort), //nolint:gosec // validated 0..65535 by Publish
			TerminateTLS:         protocol == v1alpha1.Protocol_PROTOCOL_HTTP && !b.allowInsecureTestHTTP,
			PROXYProtocolVersion: 2,
		})
		if slErr != nil {
			b.mu.Lock()
			delete(b.apps, pubID)
			b.mu.Unlock()
			return NodeStatus{}, nil, slErr
		}
		st.DNSName = strings.TrimSuffix(sl.FQDN, ".")
		ln = sl
	case protocol == v1alpha1.Protocol_PROTOCOL_HTTP && b.mode == ModeTailscale && !b.allowInsecureTestHTTP:
		ln, err = srv.ListenTLS("tcp", addr)
	default:
		ln, err = srv.Listen("tcp", addr)
	}
	if err != nil {
		b.mu.Lock()
		delete(b.apps, pubID)
		b.mu.Unlock()
		if owned != nil {
			_ = owned.Close()
		}
		return NodeStatus{}, nil, err
	}

	b.mu.Lock()
	b.apps[pubID] = &tsnetApp{
		pubID:     pubID,
		hostname:  name,
		placement: placement,
		srv:       owned,
		lc:        lc,
		ln:        ln,
		ctrlURL:   st.ControlURL,
		serverKey: st.ServerPubKey,
	}
	b.mu.Unlock()
	return st, ln, nil
}

// UnpublishApp closes the listener and (if dedicated) shuts down the app's node.
func (b *TSNetBackend) UnpublishApp(_ context.Context, pubID string) error {
	b.mu.Lock()
	app, ok := b.apps[pubID]
	delete(b.apps, pubID)
	b.mu.Unlock()
	if !ok {
		return nil
	}
	var errs []error
	if app.ln != nil {
		if err := app.ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	if app.srv != nil {
		if err := app.srv.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// WhoIs queries the LocalClient serving pubID for remoteAddr and maps the
// response into WhoIsInfo, detecting tagged nodes, subnet-router traffic,
// unsigned Funnel peers, and the actual control URL in use.
func (b *TSNetBackend) WhoIs(ctx context.Context, pubID string, remoteAddr netip.AddrPort) (WhoIsInfo, error) {
	return b.whoIs(ctx, pubID, remoteAddr, true)
}

// WhoIsLocal queries LocalClient.WhoIs for a loopback ProxyMapper local socket
// address registered by tsnet.Server.ListenService. Loopback ProxyMapper
// entries are never in who.Node.Addresses, so subnet-router detection is
// checked only on the PROXY-protocol sender address (via WhoIs), never here.
func (b *TSNetBackend) WhoIsLocal(ctx context.Context, pubID string, localConnAddr netip.AddrPort) (WhoIsInfo, error) {
	if !localConnAddr.IsValid() || !localConnAddr.Addr().IsLoopback() {
		return WhoIsInfo{}, errors.New("WhoIsLocal requires a loopback address")
	}
	return b.whoIs(ctx, pubID, localConnAddr, false)
}

func (b *TSNetBackend) whoIs(ctx context.Context, pubID string, remoteAddr netip.AddrPort, checkSubnet bool) (WhoIsInfo, error) {
	b.mu.Lock()
	app, ok := b.apps[pubID]
	var lc *local.Client
	if ok {
		lc = app.lc
	}
	b.mu.Unlock()
	if lc == nil {
		return WhoIsInfo{}, errors.New("publication node not connected")
	}

	prefs, err := lc.GetPrefs(ctx)
	if err != nil {
		return WhoIsInfo{}, err
	}
	who, err := lc.WhoIs(ctx, remoteAddr.String())
	if err != nil {
		return WhoIsInfo{}, err
	}
	if who == nil || who.Node == nil {
		return WhoIsInfo{}, errors.New("whois returned no node")
	}

	nodeID := string(who.Node.StableID)
	if nodeID == "" && who.Node.ID != 0 {
		nodeID = strconv.FormatInt(int64(who.Node.ID), 10)
	}
	var userID, loginName, displayName, email string
	if who.Node.User != 0 {
		userID = strconv.FormatInt(int64(who.Node.User), 10)
	}
	if who.UserProfile != nil {
		loginName = who.UserProfile.LoginName
		displayName = who.UserProfile.DisplayName
		if strings.Contains(loginName, "@") {
			email = loginName
		}
	}

	// Fail closed for direct/PROXY sender lookups: if remoteAddr IP is not one
	// of the peer node's own assigned addresses, treat it as behind a subnet router.
	viaSubnet := checkSubnet && !ipBelongsToNode(remoteAddr.Addr().Unmap(), who.Node.Addresses)

	return WhoIsInfo{
		NodeID:          nodeID,
		UserID:          userID,
		LoginName:       loginName,
		DisplayName:     displayName,
		Email:           email,
		Tags:            slices.Clone(who.Node.Tags),
		ViaSubnetRouter: viaSubnet,
		IsFunnel:        who.Node.UnsignedPeerAPIOnly,
		ControlURL:      prefs.ControlURL,
	}, nil
}

func (b *TSNetBackend) waitNodeReady(ctx context.Context, lc *local.Client, expectedCtrl, serverPubKey string, onStatus func(NodeStatus)) (NodeStatus, error) {
	watcher, err := lc.WatchIPNBus(ctx, ipn.NotifyInitialState)
	if err != nil {
		return NodeStatus{}, err
	}
	defer func() { _ = watcher.Close() }()

	lastAuthURL := ""
	emitAuthURL := func(u string) {
		if u == "" || u == lastAuthURL || onStatus == nil {
			return
		}
		lastAuthURL = u
		onStatus(NodeStatus{
			ControlURL:   expectedCtrl,
			ServerPubKey: serverPubKey,
			ActionURL:    u,
			NeedsAdmin:   true,
		})
	}

	for {
		n, err := watcher.Next()
		if err != nil {
			return NodeStatus{}, err
		}
		if n.ErrMessage != nil && *n.ErrMessage != "" {
			return NodeStatus{}, errors.New("backend error")
		}
		if n.BrowseToURL != nil && *n.BrowseToURL != "" {
			emitAuthURL(*n.BrowseToURL)
		}
		if n.State != nil {
			switch *n.State {
			case ipn.NeedsLogin:
				if st, sErr := lc.StatusWithoutPeers(ctx); sErr == nil && st.AuthURL != "" {
					emitAuthURL(st.AuthURL)
				}
			case ipn.NeedsMachineAuth:
				if onStatus != nil {
					onStatus(NodeStatus{
						ControlURL:   expectedCtrl,
						ServerPubKey: serverPubKey,
						NeedsAdmin:   true,
					})
				}
			case ipn.Running:
				return b.readNodeStatus(ctx, lc, expectedCtrl, serverPubKey)
			}
		}
	}
}

func (b *TSNetBackend) mainIP(ctx context.Context) (string, error) {
	b.mu.Lock()
	lc := b.mainLC
	b.mu.Unlock()
	if lc == nil {
		return "", errors.New("main node not connected")
	}
	st, err := lc.StatusWithoutPeers(ctx)
	if err != nil {
		return "", err
	}
	if len(st.TailscaleIPs) == 0 {
		return "", errors.New("main node has no tailscale IP")
	}
	return st.TailscaleIPs[0].String(), nil
}

func (b *TSNetBackend) readNodeStatus(ctx context.Context, lc *local.Client, expectedCtrl, serverPubKey string) (NodeStatus, error) {
	prefs, err := lc.GetPrefs(ctx)
	if err != nil {
		return NodeStatus{}, err
	}
	st, err := lc.StatusWithoutPeers(ctx)
	if err != nil {
		return NodeStatus{}, err
	}
	nodeID := ""
	dnsName := ""
	if st.Self != nil {
		nodeID = string(st.Self.ID)
		if nodeID == "" && st.Self.NodeID != 0 {
			nodeID = strconv.FormatInt(int64(st.Self.NodeID), 10)
		}
		dnsName = strings.TrimSuffix(st.Self.DNSName, ".")
	}
	actualCtrl := prefs.ControlURL
	if actualCtrl == "" {
		// Fail closed: require ControlURL to be explicitly set on the node.
		return NodeStatus{}, fmt.Errorf("node has empty ControlURL, expected %s", expectedCtrl)
	}
	return NodeStatus{
		ControlURL:   actualCtrl,
		ServerPubKey: serverPubKey,
		NodeID:       nodeID,
		DNSName:      dnsName,
		NeedsAdmin:   st.BackendState == ipn.NeedsLogin.String() || st.BackendState == ipn.NeedsMachineAuth.String(),
	}, nil
}

func (b *TSNetBackend) fetchServerPubKey(ctx context.Context, controlURL string) (string, error) {
	keyURL := fmt.Sprintf("%s/key?v=%d", strings.TrimRight(controlURL, "/"), tailcfg.CurrentCapabilityVersion)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, keyURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected status %d from control key endpoint", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxKeyBodyBytes))
	if err != nil {
		return "", err
	}
	var out tailcfg.OverTLSPublicKeyResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return "", err
	}
	if !out.PublicKey.IsZero() {
		return out.PublicKey.String(), nil
	}
	if !out.LegacyPublicKey.IsZero() {
		return out.LegacyPublicKey.String(), nil
	}
	return "", errors.New("control server returned empty public key")
}

func ipBelongsToNode(addr netip.Addr, prefixes []netip.Prefix) bool {
	if !addr.IsValid() || len(prefixes) == 0 {
		return false
	}
	for _, p := range prefixes {
		if p.IsSingleIP() && p.Addr().Unmap() == addr {
			return true
		}
	}
	return false
}

func effectiveListenPort(mode Mode, allowInsecureTestHTTP bool, protocol v1alpha1.Protocol, port uint32) uint32 {
	if port > 0 {
		return port
	}
	if protocol == v1alpha1.Protocol_PROTOCOL_TCP {
		return 8080
	}
	if mode == ModeTailscale && !allowInsecureTestHTTP {
		return 443
	}
	return 80
}

func safeAppDirName(pubID string) string {
	sum := sha256.Sum256([]byte(pubID))
	return hex.EncodeToString(sum[:16])
}

func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700) //nolint:gosec // explicitly tightening directory to owner-only 0700
}

func tightenStatePerms(root string) {
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.Type()&os.ModeSymlink != 0 {
			return nil //nolint:nilerr // best-effort chmod; ignore unreadable entries
		}
		if d.IsDir() {
			_ = os.Chmod(path, 0o700) //nolint:gosec // tightening state dirs to owner-only 0700
		} else if d.Type().IsRegular() {
			_ = os.Chmod(path, 0o600) //nolint:gosec // tightening state files to owner-only 0600
		}
		return nil
	})
}
