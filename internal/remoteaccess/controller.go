package remoteaccess

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/live"
	"github.com/acasaorg/acasa/internal/remoteaccess/store"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// Provider IDs known to acasa's remote access registry.
const (
	ProviderTailscale = "tailscale"
	ProviderHeadscale = "headscale"
	ProviderNetBird   = "netbird"
	ProviderPangolin  = "pangolin"
)

// HeadscaleRole chooses whether acasa connects to an existing Headscale server
// or hosts its own Headscale (+ optional Headplane) control plane stack.
const (
	HeadscaleRoleClient       = "client"
	HeadscaleRoleControlPlane = "control_plane"
)

// High-level remote access states reported to the API and UI.
const (
	StateNotConfigured = "not_configured"
	StateDisconnected  = "disconnected"
	StateConnecting    = "connecting"
	StateNeedsAdmin    = "needs_admin"
	StateConnected     = "connected"
	StateError         = "error"
)

// LiveUpdate is published on live.Hub whenever remote access state changes.
// Sensitive fields such as action_url are NOT included on the broadcast event;
// admin clients re-fetch GET /api/v1/remote-access/config.
type LiveUpdate struct{}

// Error is a typed remote access configuration/lifecycle error mapped to API codes.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string {
	if e.Message != "" {
		return e.Code + ": " + e.Message
	}
	return e.Code
}

var (
	// ErrInvalidProvider indicates an unrecognized provider ID.
	ErrInvalidProvider = &Error{Code: "invalid_remote_provider"}
	// ErrProviderPlanned indicates an extensible provider slot not yet enabled.
	ErrProviderPlanned = &Error{Code: "remote_provider_coming_soon"}
	// ErrInvalidControlURL indicates a missing or non-HTTPS control server URL.
	ErrInvalidControlURL = &Error{Code: "invalid_control_url"}
	// ErrInvalidHostname indicates an invalid Tailscale/Headscale node hostname.
	ErrInvalidHostname = &Error{Code: "invalid_remote_hostname"}
	// ErrInvalidTags indicates an invalid Tailscale ACL tag.
	ErrInvalidTags = &Error{Code: "invalid_remote_tags"}
	// ErrInvalidHeadscaleRole indicates an invalid headscale_role value.
	ErrInvalidHeadscaleRole = &Error{Code: "invalid_headscale_role"}
	// ErrProviderSocketMissing indicates the configured provider plugin socket is unavailable.
	ErrProviderSocketMissing = &Error{Code: "remote_provider_unavailable"}
)

var (
	remoteHostnameRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	remoteTagRe      = regexp.MustCompile(`^tag:[a-zA-Z][a-zA-Z0-9-]*$`)
	baseDomainRe     = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*$`)
)

// ProviderDescriptor describes one provider in the unified Remote Access picker.
type ProviderDescriptor struct {
	ID                   string
	Name                 string
	Status               string // "available" or "planned"
	SupportsHTTPS        bool
	SupportsControlPlane bool
	SupportsServices     bool
}

// AvailableProviders lists every remote access provider slot in display order.
// Tailscale and Headscale share the same tsnet client engine; NetBird and
// Pangolin are declared as extensible slots ready to activate on the same contract.
func AvailableProviders() []ProviderDescriptor {
	return []ProviderDescriptor{
		{
			ID:                   ProviderTailscale,
			Name:                 "Tailscale",
			Status:               "available",
			SupportsHTTPS:        true,
			SupportsControlPlane: false,
			SupportsServices:     true,
		},
		{
			ID:                   ProviderHeadscale,
			Name:                 "Headscale",
			Status:               "available",
			SupportsHTTPS:        false,
			SupportsControlPlane: true,
			SupportsServices:     false,
		},
		{
			ID:                   ProviderNetBird,
			Name:                 "NetBird",
			Status:               "planned",
			SupportsHTTPS:        true,
			SupportsControlPlane: true,
			SupportsServices:     false,
		},
		{
			ID:                   ProviderPangolin,
			Name:                 "Pangolin",
			Status:               "planned",
			SupportsHTTPS:        true,
			SupportsControlPlane: true,
			SupportsServices:     false,
		},
	}
}

// PersistedConfig holds the non-secret remote access settings stored in SQLite.
type PersistedConfig struct {
	Provider         string
	HeadscaleRole    string
	HeadplaneEnabled bool
	ControlURL       string
	BaseDomain       string
	Hostname         string
	UseServices      bool
	AdvertiseTags    []string
	Enabled          bool
	UpdatedAt        time.Time
}

// ConnectInput carries an admin's request to configure and connect a provider.
// AuthKey is transient and never stored in SQLite or logged.
type ConnectInput struct {
	Provider         string
	HeadscaleRole    string
	HeadplaneEnabled bool
	ControlURL       string
	BaseDomain       string
	Hostname         string
	AuthKey          string
	UseServices      bool
	AdvertiseTags    []string
}

// Address is one reachable URL advertised by the active provider.
type Address struct {
	Label string
	URL   string
	Kind  string // "private" or "public"
}

// Snapshot is the live remote access state combined with persisted config.
type Snapshot struct {
	Config             PersistedConfig
	State              string
	Addresses          []Address
	ActionURL          string // Admin-only interactive sign-in URL (when StateNeedsAdmin).
	ErrorCode          string
	ExistingTailscaled bool
}

// LiveRuntimeState is reported by a Connector backend.
type LiveRuntimeState struct {
	State     string
	Addresses []Address
	ActionURL string
	ErrorCode string
}

// Connector abstracts connecting to either a live remote_access.v1alpha1 plugin
// Unix socket (production) or an in-memory simulated backend (--fake / tests).
type Connector interface {
	Connect(ctx context.Context, cfg PersistedConfig, authKey string, onChange func(LiveRuntimeState)) (LiveRuntimeState, error)
	Disconnect(ctx context.Context) error
	Close() error
}

// ControlPlaneProvisioner installs/configures the managed Headscale (+ Headplane)
// app stack when an admin selects Headscale Control Plane mode.
type ControlPlaneProvisioner func(ctx context.Context, serverURL, baseDomain string, headplaneEnabled bool) error

// ControllerOptions configures a remote access Controller.
type ControllerOptions struct {
	DB                    *database.DB
	Hub                   *live.Hub
	Connector             Connector
	ProvisionControlPlane ControlPlaneProvisioner
	HostTailscaledSockets []string
	Now                   func() time.Time
}

// Controller orchestrates remote access provider selection, SQLite config
// persistence, managed Headscale control-plane provisioning, and live status.
type Controller struct {
	db                    *database.DB
	hub                   *live.Hub
	connector             Connector
	provisionControlPlane ControlPlaneProvisioner
	hostSockets           []string
	now                   func() time.Time

	mu     sync.RWMutex
	cfg    PersistedConfig
	loaded bool
	live   LiveRuntimeState
}

// NewController creates a Controller backed by SQLite and a Connector.
func NewController(opts ControllerOptions) *Controller {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	sockets := opts.HostTailscaledSockets
	if sockets == nil {
		sockets = []string{
			"/var/run/tailscale/tailscaled.sock",
			"/run/tailscale/tailscaled.sock",
		}
	}
	conn := opts.Connector
	if conn == nil {
		conn = NewFakeConnector()
	}
	return &Controller{
		db:                    opts.DB,
		hub:                   opts.Hub,
		connector:             conn,
		provisionControlPlane: opts.ProvisionControlPlane,
		hostSockets:           sockets,
		now:                   now,
		cfg: PersistedConfig{
			HeadscaleRole:    HeadscaleRoleClient,
			HeadplaneEnabled: true,
			BaseDomain:       "acasa.internal",
			Hostname:         "acasa",
			AdvertiseTags:    []string{},
		},
		live: LiveRuntimeState{
			State:     StateNotConfigured,
			Addresses: []Address{},
		},
	}
}

// Close releases any underlying connector resources.
func (c *Controller) Close() error {
	if c.connector != nil {
		return c.connector.Close()
	}
	return nil
}

// Snapshot returns the current persisted configuration and live connection state.
func (c *Controller) Snapshot(ctx context.Context) (Snapshot, error) {
	if err := c.ensureLoaded(ctx); err != nil {
		return Snapshot{}, err
	}
	c.mu.RLock()
	cfg := cloneConfig(c.cfg)
	st := cloneLiveState(c.live)
	c.mu.RUnlock()

	if cfg.Provider == "" {
		st.State = StateNotConfigured
	} else if !cfg.Enabled && st.State == StateNotConfigured {
		st.State = StateDisconnected
	}

	return Snapshot{
		Config:             cfg,
		State:              st.State,
		Addresses:          st.Addresses,
		ActionURL:          st.ActionURL,
		ErrorCode:          st.ErrorCode,
		ExistingTailscaled: detectTailscaled(c.hostSockets),
	}, nil
}

// Connect validates input, provisions Headscale Control Plane when requested,
// persists non-secret config in SQLite, and connects the active provider.
func (c *Controller) Connect(ctx context.Context, in ConnectInput) (Snapshot, error) {
	if err := c.ensureLoaded(ctx); err != nil {
		return Snapshot{}, err
	}

	cfg, err := validateConnectInput(in)
	if err != nil {
		return Snapshot{}, err
	}

	if cfg.Provider == ProviderHeadscale && cfg.HeadscaleRole == HeadscaleRoleControlPlane {
		if c.provisionControlPlane != nil {
			if err := c.provisionControlPlane(ctx, cfg.ControlURL, cfg.BaseDomain, cfg.HeadplaneEnabled); err != nil {
				return Snapshot{}, fmt.Errorf("provision headscale control plane: %w", err)
			}
		}
	}

	cfg.Enabled = true
	cfg.UpdatedAt = c.now().UTC().Truncate(time.Second)

	if err := c.saveConfig(ctx, cfg); err != nil {
		return Snapshot{}, err
	}

	c.mu.Lock()
	c.cfg = cloneConfig(cfg)
	c.live = LiveRuntimeState{State: StateConnecting, Addresses: []Address{}}
	c.mu.Unlock()
	c.notifyLive()

	state, err := c.connector.Connect(ctx, cfg, strings.TrimSpace(in.AuthKey), func(next LiveRuntimeState) {
		c.mu.Lock()
		c.live = cloneLiveState(next)
		c.mu.Unlock()
		c.notifyLive()
	})
	if err != nil {
		var re *Error
		if errors.As(err, &re) {
			c.mu.Lock()
			c.live = LiveRuntimeState{State: StateError, ErrorCode: re.Code, Addresses: []Address{}}
			c.mu.Unlock()
			c.notifyLive()
			return Snapshot{}, re
		}
		c.mu.Lock()
		c.live = LiveRuntimeState{State: StateError, ErrorCode: CodeUnknown, Addresses: []Address{}}
		c.mu.Unlock()
		c.notifyLive()
		return Snapshot{}, err
	}

	c.mu.Lock()
	c.live = cloneLiveState(state)
	c.mu.Unlock()
	c.notifyLive()

	return c.Snapshot(ctx)
}

// Disconnect disconnects the active provider and marks remote access disabled.
func (c *Controller) Disconnect(ctx context.Context) (Snapshot, error) {
	if err := c.ensureLoaded(ctx); err != nil {
		return Snapshot{}, err
	}

	if err := c.connector.Disconnect(ctx); err != nil {
		return Snapshot{}, err
	}

	c.mu.Lock()
	cfg := cloneConfig(c.cfg)
	cfg.Enabled = false
	cfg.UpdatedAt = c.now().UTC().Truncate(time.Second)
	c.cfg = cfg
	nextState := StateDisconnected
	if cfg.Provider == "" {
		nextState = StateNotConfigured
	}
	c.live = LiveRuntimeState{State: nextState, Addresses: []Address{}}
	c.mu.Unlock()

	if err := c.saveConfig(ctx, cfg); err != nil {
		return Snapshot{}, err
	}
	c.notifyLive()
	return c.Snapshot(ctx)
}

func (c *Controller) ensureLoaded(ctx context.Context) error {
	c.mu.RLock()
	if c.loaded {
		c.mu.RUnlock()
		return nil
	}
	c.mu.RUnlock()

	if c.db == nil {
		c.mu.Lock()
		c.loaded = true
		c.mu.Unlock()
		return nil
	}

	var loadedCfg PersistedConfig
	var hasRow bool
	row, err := store.New(c.db.Read()).GetRemoteAccessConfig(ctx)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		hasRow = true
		var tags []string
		if err := json.Unmarshal([]byte(row.AdvertiseTagsJson), &tags); err != nil {
			tags = []string{}
		}
		if tags == nil {
			tags = []string{}
		}
		loadedCfg = PersistedConfig{
			Provider:         row.Provider,
			HeadscaleRole:    row.HeadscaleRole,
			HeadplaneEnabled: row.HeadplaneEnabled != 0,
			ControlURL:       row.ControlUrl,
			BaseDomain:       row.BaseDomain,
			Hostname:         row.Hostname,
			UseServices:      row.UseServices != 0,
			AdvertiseTags:    tags,
			Enabled:          row.Enabled != 0,
			UpdatedAt:        time.Unix(row.UpdatedAt, 0).UTC(),
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loaded {
		return nil
	}
	c.loaded = true
	if hasRow {
		c.cfg = loadedCfg
		if loadedCfg.Provider == "" {
			c.live.State = StateNotConfigured
		} else {
			c.live.State = StateDisconnected
		}
	}
	return nil
}

func (c *Controller) saveConfig(ctx context.Context, cfg PersistedConfig) error {
	if c.db == nil {
		return nil
	}
	tags := cfg.AdvertiseTags
	if tags == nil {
		tags = []string{}
	}
	rawTags, err := json.Marshal(tags)
	if err != nil {
		return err
	}
	return c.db.Write(ctx, func(tx *sql.Tx) error {
		return store.New(tx).UpsertRemoteAccessConfig(ctx, store.UpsertRemoteAccessConfigParams{
			Provider:          cfg.Provider,
			HeadscaleRole:     cfg.HeadscaleRole,
			HeadplaneEnabled:  boolToInt(cfg.HeadplaneEnabled),
			ControlUrl:        cfg.ControlURL,
			BaseDomain:        cfg.BaseDomain,
			Hostname:          cfg.Hostname,
			UseServices:       boolToInt(cfg.UseServices),
			AdvertiseTagsJson: string(rawTags),
			Enabled:           boolToInt(cfg.Enabled),
			UpdatedAt:         cfg.UpdatedAt.Unix(),
		})
	})
}

func (c *Controller) notifyLive() {
	if c.hub != nil {
		c.hub.Publish(live.Event{
			Key:       "remote_access",
			Data:      LiveUpdate{},
			Everybody: true,
		})
	}
}

func validateConnectInput(in ConnectInput) (PersistedConfig, error) {
	provider := strings.ToLower(strings.TrimSpace(in.Provider))
	switch provider {
	case ProviderTailscale, ProviderHeadscale:
	case ProviderNetBird, ProviderPangolin:
		return PersistedConfig{}, ErrProviderPlanned
	default:
		return PersistedConfig{}, ErrInvalidProvider
	}

	hostname := strings.ToLower(strings.TrimSpace(in.Hostname))
	if hostname == "" {
		hostname = "acasa"
	}
	if !remoteHostnameRe.MatchString(hostname) {
		return PersistedConfig{}, ErrInvalidHostname
	}

	role := strings.ToLower(strings.TrimSpace(in.HeadscaleRole))
	if role == "" {
		role = HeadscaleRoleClient
	}
	if role != HeadscaleRoleClient && role != HeadscaleRoleControlPlane {
		return PersistedConfig{}, ErrInvalidHeadscaleRole
	}

	baseDomain := strings.ToLower(strings.TrimSpace(in.BaseDomain))
	if baseDomain == "" {
		baseDomain = "acasa.internal"
	}
	if !baseDomainRe.MatchString(baseDomain) {
		return PersistedConfig{}, ErrInvalidControlURL
	}

	var controlURL string
	if provider == ProviderHeadscale {
		raw := strings.TrimSpace(in.ControlURL)
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return PersistedConfig{}, ErrInvalidControlURL
		}
		controlURL = strings.TrimRight(u.String(), "/")
	}

	tags := make([]string, 0, len(in.AdvertiseTags))
	for _, rawTag := range in.AdvertiseTags {
		t := strings.TrimSpace(rawTag)
		if t == "" {
			continue
		}
		if !remoteTagRe.MatchString(t) {
			return PersistedConfig{}, ErrInvalidTags
		}
		tags = append(tags, t)
	}

	return PersistedConfig{
		Provider:         provider,
		HeadscaleRole:    role,
		HeadplaneEnabled: in.HeadplaneEnabled,
		ControlURL:       controlURL,
		BaseDomain:       baseDomain,
		Hostname:         hostname,
		UseServices:      provider == ProviderTailscale && in.UseServices,
		AdvertiseTags:    tags,
	}, nil
}

func detectTailscaled(paths []string) bool {
	for _, p := range paths {
		if info, err := os.Stat(p); err == nil && info.Mode()&os.ModeSocket != 0 {
			return true
		}
	}
	return false
}

func boolToInt(v bool) int64 {
	if v {
		return 1
	}
	return 0
}

func cloneConfig(cfg PersistedConfig) PersistedConfig {
	out := cfg
	out.AdvertiseTags = slices.Clone(cfg.AdvertiseTags)
	if out.AdvertiseTags == nil {
		out.AdvertiseTags = []string{}
	}
	return out
}

func cloneLiveState(st LiveRuntimeState) LiveRuntimeState {
	out := st
	out.Addresses = slices.Clone(st.Addresses)
	if out.Addresses == nil {
		out.Addresses = []Address{}
	}
	return out
}

// FakeConnector simulates Tailscale and Headscale provider lifecycles in-memory
// for --fake development mode and browser E2E testing without contacting any
// external Tailscale or Headscale server.
type FakeConnector struct {
	mu    sync.Mutex
	state LiveRuntimeState
}

// NewFakeConnector returns a deterministic in-memory Connector for --fake mode.
func NewFakeConnector() *FakeConnector {
	return &FakeConnector{
		state: LiveRuntimeState{State: StateNotConfigured, Addresses: []Address{}},
	}
}

// Connect transitions immediately to needs_admin (Tailscale interactive sign-in
// when no auth key is given) or connected (auth key or Headscale control plane).
func (f *FakeConnector) Connect(_ context.Context, cfg PersistedConfig, authKey string, _ func(LiveRuntimeState)) (LiveRuntimeState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	host := cfg.Hostname
	if host == "" {
		host = "acasa"
	}
	switch cfg.Provider {
	case ProviderTailscale:
		if authKey == "" {
			f.state = LiveRuntimeState{
				State:     StateNeedsAdmin,
				ActionURL: "https://login.tailscale.com/a/acasa-demo-" + host,
				Addresses: []Address{},
			}
			return cloneLiveState(f.state), nil
		}
		f.state = LiveRuntimeState{
			State: StateConnected,
			Addresses: []Address{
				{
					Label: "Tailscale",
					URL:   "https://" + host + ".tailnet.ts.net",
					Kind:  "private",
				},
			},
		}
		return cloneLiveState(f.state), nil

	case ProviderHeadscale:
		if cfg.HeadscaleRole == HeadscaleRoleClient && authKey == "" {
			f.state = LiveRuntimeState{
				State:     StateNeedsAdmin,
				ActionURL: cfg.ControlURL + "/register/acasa-demo-" + host,
				Addresses: []Address{},
			}
			return cloneLiveState(f.state), nil
		}
		domain := cfg.BaseDomain
		if domain == "" {
			domain = "acasa.internal"
		}
		addrs := []Address{
			{
				Label: "Headscale",
				URL:   "http://" + host + "." + domain,
				Kind:  "private",
			},
		}
		if cfg.HeadscaleRole == HeadscaleRoleControlPlane {
			addrs = append(addrs, Address{
				Label: "Headscale Control Plane",
				URL:   cfg.ControlURL,
				Kind:  "public",
			})
		}
		f.state = LiveRuntimeState{
			State:     StateConnected,
			Addresses: addrs,
		}
		return cloneLiveState(f.state), nil
	}
	return LiveRuntimeState{}, ErrInvalidProvider
}

// Disconnect resets the fake connector to disconnected.
func (f *FakeConnector) Disconnect(_ context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = LiveRuntimeState{State: StateDisconnected, Addresses: []Address{}}
	return nil
}

// Close is a no-op for FakeConnector.
func (f *FakeConnector) Close() error { return nil }

// SocketConnector connects to live remote_access.v1alpha1 plugin Unix sockets
// (e.g. /run/acasa/providers/tailscale.sock or headscale.sock) through Manager.
type SocketConnector struct {
	socketDir string

	mu      sync.Mutex
	manager *Manager
	cancel  context.CancelFunc
}

// NewSocketConnector creates a production Connector dialing provider plugins
// under socketDir (each named "<provider>.sock").
func NewSocketConnector(socketDir string) *SocketConnector {
	return &SocketConnector{socketDir: socketDir}
}

// Connect dials the provider plugin socket, builds its JSON settings payload,
// calls Connect, and forwards WatchStatus updates via onChange.
func (s *SocketConnector) Connect(ctx context.Context, cfg PersistedConfig, authKey string, onChange func(LiveRuntimeState)) (LiveRuntimeState, error) {
	if err := s.Disconnect(ctx); err != nil {
		return LiveRuntimeState{}, err
	}

	sockPath := filepath.Join(s.socketDir, cfg.Provider+".sock")
	if _, err := os.Stat(sockPath); err != nil {
		return LiveRuntimeState{}, &Error{
			Code:    ErrProviderSocketMissing.Code,
			Message: fmt.Sprintf("provider socket %s not found", sockPath),
		}
	}

	watchCtx, cancel := context.WithCancel(context.WithoutCancel(ctx)) //nolint:gosec // supervision outlives the HTTP Connect request; canceled by Disconnect/Close
	mgr, err := Open(watchCtx, Config{
		Provider:   cfg.Provider,
		SocketPath: sockPath,
		OnStatus: func(st StatusSnapshot) {
			if onChange != nil {
				onChange(fromManagerStatus(cfg.Provider, st))
			}
		},
	})
	if err != nil {
		cancel()
		return LiveRuntimeState{}, err
	}

	settingsMap := map[string]any{
		"hostname": cfg.Hostname,
	}
	if authKey != "" {
		settingsMap["auth_key"] = authKey
	}
	switch cfg.Provider {
	case ProviderTailscale:
		settingsMap["use_services"] = cfg.UseServices
		if len(cfg.AdvertiseTags) > 0 {
			settingsMap["advertise_tags"] = cfg.AdvertiseTags
		}
	case ProviderHeadscale:
		settingsMap["control_url"] = cfg.ControlURL
	}
	rawSettings, err := json.Marshal(settingsMap)
	if err != nil {
		cancel()
		_ = mgr.Close()
		return LiveRuntimeState{}, err
	}

	if err := mgr.Connect(ctx, string(rawSettings)); err != nil {
		cancel()
		_ = mgr.Close()
		return LiveRuntimeState{}, err
	}

	s.mu.Lock()
	s.manager = mgr
	s.cancel = cancel
	s.mu.Unlock()

	return fromManagerStatus(cfg.Provider, mgr.Status()), nil
}

// Disconnect disconnects and stops the supervised provider Manager.
func (s *SocketConnector) Disconnect(ctx context.Context) error {
	s.mu.Lock()
	mgr := s.manager
	cancel := s.cancel
	s.manager = nil
	s.cancel = nil
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if mgr == nil {
		return nil
	}
	err := mgr.Disconnect(ctx)
	_ = mgr.Close()
	return err
}

// Close closes any active provider connection.
func (s *SocketConnector) Close() error {
	return s.Disconnect(context.Background())
}

func fromManagerStatus(provider string, st StatusSnapshot) LiveRuntimeState {
	out := LiveRuntimeState{
		State:     StateDisconnected,
		Addresses: []Address{},
		ActionURL: st.ActionURL,
		ErrorCode: st.ErrorCode,
	}
	switch st.State {
	case v1alpha1.State_STATE_READY:
		out.State = StateConnected
	case v1alpha1.State_STATE_WORKING:
		out.State = StateConnecting
	case v1alpha1.State_STATE_NEEDS_ADMIN:
		out.State = StateNeedsAdmin
	case v1alpha1.State_STATE_FAILED:
		out.State = StateError
	case v1alpha1.State_STATE_OFF, v1alpha1.State_STATE_UNSPECIFIED:
		out.State = StateDisconnected
	}
	label := "Tailscale"
	if provider == ProviderHeadscale {
		label = "Headscale"
	}
	for _, pub := range st.Publications {
		for _, u := range pub.URLs {
			out.Addresses = append(out.Addresses, Address{
				Label: label,
				URL:   u,
				Kind:  "private",
			})
		}
	}
	return out
}
