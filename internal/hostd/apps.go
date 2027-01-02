package hostd

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"golang.org/x/sys/unix"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/acasaorg/acasa/internal/apps"
	"github.com/acasaorg/acasa/internal/catalogue"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/platform"
)

const (
	badCatalogue       = "app-catalogue"
	maxEnvelopeReqSize = 512 << 10
	maxManifestReqSize = 64 << 10
	maxComposeReqSize  = 32 << 10

	minAppsFreeBytes   uint64 = 256 << 20 // 256 MiB for app folders & metadata
	minDockerFreeBytes uint64 = 1 << 30   // 1 GiB for Docker image layers

	defaultPullTimeout   = 15 * time.Minute
	defaultOpTimeout     = 2 * time.Minute
	defaultHealthTimeout = 90 * time.Second
)

var validAppID = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// AppConfig wires Docker/Compose execution, catalogue trust keys, and paths
// into hostd.Server. Tests and --fake mode override Runtime and CheckFolders.
type AppConfig struct {
	AppsDir       string
	Runtime       apps.Runtime
	CatalogueKeys map[string]ed25519.PublicKey
	AcasaPort     func() uint16
	CheckFolders  func(apps.App) error
	FreeSpace     func(path string) (uint64, error)
	Listening     func() []uint16
	PullTimeout   time.Duration
	OpTimeout     time.Duration
	HealthTimeout time.Duration
	SkipChown     bool // true in non-root unit tests and --fake
	// PretendDir is the folder that Compose files name instead of AppsDir, which
	// may be anywhere with --fake. Nothing is mounted then.
	PretendDir string
}

// ConfigureApps attaches curated app lifecycle support to the hostd server.
func (s *Server) ConfigureApps(cfg AppConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cfg.CheckFolders == nil {
		cfg.CheckFolders = apps.CheckFolders
	}
	if cfg.FreeSpace == nil {
		cfg.FreeSpace = defaultFreeSpace
	}
	if cfg.AcasaPort == nil {
		cfg.AcasaPort = defaultAcasaPort
	}
	if cfg.Listening == nil {
		cfg.Listening = defaultListeningPorts
	}
	if cfg.PullTimeout <= 0 {
		cfg.PullTimeout = defaultPullTimeout
	}
	if cfg.OpTimeout <= 0 {
		cfg.OpTimeout = defaultOpTimeout
	}
	if cfg.HealthTimeout <= 0 {
		cfg.HealthTimeout = defaultHealthTimeout
	}
	s.appCfg = cfg
}

func checkAppID(id string) error {
	if len(id) < 2 || len(id) > 48 || !validAppID.MatchString(id) {
		return refuse(codes.InvalidArgument, "BAD_APP_ID", "this is not a valid app ID")
	}
	return nil
}

func (s *Server) acquireAppOp(ctx context.Context, appID string) (AppConfig, error) {
	if err := checkAppID(appID); err != nil {
		return AppConfig{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return AppConfig{}, statusFromContext(ctx.Err())
	}
	if s.isInstalling() {
		return AppConfig{}, errUpdateOpen()
	}
	if err := s.wantAdmins(); err != nil {
		return AppConfig{}, err
	}
	if s.audit.broken() {
		return AppConfig{}, refuse(codes.FailedPrecondition, "AUDIT_LOG_BROKEN", "the audit log cannot be written")
	}
	if s.appCfg.Runtime == nil || s.appCfg.AppsDir == "" {
		return AppConfig{}, refuse(codes.FailedPrecondition, "APPS_NOT_CONFIGURED", "app runtime is not configured")
	}
	if s.appBusy[appID] {
		return AppConfig{}, refuse(codes.Aborted, "BUSY", "another operation is already running for this app")
	}
	s.appBusy[appID] = true
	return s.appCfg, nil
}

func (s *Server) releaseAppOp(appID string) {
	s.mu.Lock()
	delete(s.appBusy, appID)
	s.mu.Unlock()
}

func statusFromContext(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return refuse(codes.DeadlineExceeded, "TIMEOUT", "operation timed out")
	}
	return refuse(codes.Canceled, "CANCELED", "request canceled")
}

func (s *Server) auditAppStart(action string, about details) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noteUpdate()
	e := entry{
		Time:    s.now().UTC(),
		Version: s.version,
		Action:  action,
		Result:  resultStarted,
		Details: maps.Clone(about),
	}
	num, err := s.audit.add(e)
	if err != nil {
		slog.Error("the start of an app change can't be written to the audit log", "action", action, "error", err)
		return 0, internal(err)
	}
	return num, nil
}

func (s *Server) auditAppEnd(action string, startedAs int64, ok bool, about details) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	res := resultDone
	if !ok {
		res = resultFailed
	}
	e := entry{
		Time:      s.now().UTC(),
		Version:   s.version,
		StartedAs: startedAs,
		Action:    action,
		Result:    res,
		Details:   maps.Clone(about),
	}
	_, err := s.audit.add(e)
	if err != nil {
		slog.Error("the result of an app change is missing in the audit log", "action", action, "result", res, "error", err)
		return false
	}
	return true
}

func (s *Server) recordAppRefusal(action string, about details) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recordRefusal(badCatalogue, action, about)
}

// selectHostPort returns this app's existing loopback port or picks a free
// candidate without writing apps.json yet (so refused installs never touch
// disk or leak ports).
func (s *Server) selectHostPort(appID string) (uint16, []uint16, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.loadHostAppsLocked()
	if err != nil {
		return 0, nil, false, internal(err)
	}
	assigned := make(map[uint16]bool, len(st.Apps))
	otherPorts := make([]uint16, 0, len(st.Apps))
	for id, rec := range st.Apps {
		if rec.HostPort > 0 {
			assigned[rec.HostPort] = true
			if id != appID {
				otherPorts = append(otherPorts, rec.HostPort)
			}
		}
	}
	if rec, ok := st.Apps[appID]; ok && rec.HostPort >= firstAppHostPort && rec.HostPort <= lastAppHostPort {
		return rec.HostPort, otherPorts, true, nil
	}
	listenFn := s.appCfg.Listening
	if listenFn == nil {
		listenFn = defaultListeningPorts
	}
	port, ok := pickAppHostPort(assigned, listenFn())
	if !ok {
		return 0, nil, false, refuse(codes.ResourceExhausted, "NO_APP_PORTS", "no free loopback port is available for the app")
	}
	return port, otherPorts, false, nil
}

// reserveHostPort persists hostPort into apps.json (re-checking for collisions
// under s.mu in case another app reserved the same candidate port concurrently).
func (s *Server) reserveHostPort(appID string, candidate uint16) (uint16, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.loadHostAppsLocked()
	if err != nil {
		return 0, internal(err)
	}
	if rec, ok := st.Apps[appID]; ok && rec.HostPort >= firstAppHostPort && rec.HostPort <= lastAppHostPort {
		return rec.HostPort, nil
	}
	assigned := make(map[uint16]bool, len(st.Apps))
	for _, rec := range st.Apps {
		if rec.HostPort > 0 {
			assigned[rec.HostPort] = true
		}
	}
	port := candidate
	if port < firstAppHostPort || port > lastAppHostPort || assigned[port] {
		listenFn := s.appCfg.Listening
		if listenFn == nil {
			listenFn = defaultListeningPorts
		}
		var ok bool
		port, ok = pickAppHostPort(assigned, listenFn())
		if !ok {
			return 0, refuse(codes.ResourceExhausted, "NO_APP_PORTS", "no free loopback port is available for the app")
		}
	}
	rec := st.Apps[appID]
	rec.HostPort = port
	st.Apps[appID] = rec
	if err := s.saveHostAppsLocked(st); err != nil {
		return 0, mapDiskErr(err)
	}
	return port, nil
}

func (s *Server) ensureHostPort(appID string) (uint16, []uint16, error) {
	port, otherPorts, existing, err := s.selectHostPort(appID)
	if err != nil {
		return 0, nil, err
	}
	if existing {
		return port, otherPorts, nil
	}
	reserved, err := s.reserveHostPort(appID, port)
	if err != nil {
		return 0, nil, err
	}
	return reserved, otherPorts, nil
}

func (s *Server) setDesiredAppState(appID string, port uint16, desired string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.loadHostAppsLocked()
	if err != nil {
		return err
	}
	rec := st.Apps[appID]
	if port > 0 {
		rec.HostPort = port
	}
	rec.DesiredState = desired
	st.Apps[appID] = rec
	return s.saveHostAppsLocked(st)
}

func (s *Server) deleteHostAppRecord(appID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.loadHostAppsLocked()
	if err != nil {
		return err
	}
	delete(st.Apps, appID)
	return s.saveHostAppsLocked(st)
}

// InstallApp implements the contract.
func (s *Server) InstallApp(ctx context.Context, req *hostdv1.InstallAppRequest) (*hostdv1.InstallAppResponse, error) {
	appID := req.GetAppId()
	version := req.GetVersion()
	cfg, err := s.acquireAppOp(ctx, appID)
	if err != nil {
		return nil, err
	}
	defer s.releaseAppOp(appID)
	s.endDeletion(appID) // the app is wanted again

	if len(cfg.CatalogueKeys) == 0 {
		return nil, refuse(codes.FailedPrecondition, "NO_CATALOGUE_KEY", "this build trusts no app catalogue signing key")
	}
	if len(version) == 0 || len(version) > 64 {
		return nil, refuse(codes.InvalidArgument, "BAD_VERSION", "this is not a valid app version")
	}
	if len(req.GetCatalogueEnvelope()) == 0 || len(req.GetCatalogueEnvelope()) > maxEnvelopeReqSize ||
		len(req.GetManifestJson()) == 0 || len(req.GetManifestJson()) > maxManifestReqSize ||
		len(req.GetComposeYaml()) == 0 || len(req.GetComposeYaml()) > maxComposeReqSize {
		return nil, refuse(codes.InvalidArgument, "PAYLOAD_TOO_LARGE", "catalogue payload size is out of bounds")
	}

	// Verify signed catalogue envelope with persisted anti-rollback sequence.
	s.mu.Lock()
	seen, err := s.loadCatalogueSeenLocked()
	s.mu.Unlock()
	if err != nil {
		return nil, internal(err)
	}

	idx, err := catalogue.VerifyIndexBytes(req.GetCatalogueEnvelope(), catalogue.VerifyOptions{
		TrustedKeys: cfg.CatalogueKeys,
		MinSequence: seen.MinSequence,
		Now:         s.now,
	})
	if err != nil {
		reason, code := classifyCatalogueErr(err)
		s.recordAppRefusal("install-app", details{"app": appID, "reason": reason})
		return nil, refuse(code, reason, "the app catalogue failed verification")
	}

	// Under s.mu, re-check monotonic sequence (preventing concurrent rollback
	// TOCTOU), persist newer sequence/blocklist, and check persisted blocklist.
	s.mu.Lock()
	seen, err = s.loadCatalogueSeenLocked()
	var rolledBack, blockedBySeen bool
	if err == nil {
		if idx.Sequence() < seen.MinSequence {
			rolledBack = true
		} else {
			changed := false
			if idx.Sequence() > seen.MinSequence {
				seen.MinSequence = idx.Sequence()
				changed = true
			}
			if bm := idx.BlockedMap(); len(bm) > 0 {
				seen.Blocked = catalogue.MergeBlocked(seen.Blocked, bm)
				changed = true
			}
			if changed {
				err = s.saveCatalogueSeenLocked(seen)
			}
			if seen.Blocked[appID] != nil {
				_, blockedBySeen = seen.Blocked[appID][catalogue.CanonicalVersion(version)]
			}
		}
	}
	s.mu.Unlock()
	if err != nil {
		return nil, mapDiskErr(err)
	}
	if rolledBack {
		s.recordAppRefusal("install-app", details{"app": appID, "version": version, "reason": "CATALOGUE_ROLLBACK"})
		return nil, refuse(codes.FailedPrecondition, "CATALOGUE_ROLLBACK", "the app catalogue sequence number rolled back")
	}
	if blockedBySeen {
		s.recordAppRefusal("install-app", details{"app": appID, "version": version, "reason": "VERSION_BLOCKED"})
		return nil, refuse(codes.FailedPrecondition, "VERSION_BLOCKED", "this app version is marked bad and cannot be installed")
	}

	manifest, rel, err := idx.VerifyReleasePayloads(appID, version, req.GetManifestJson(), req.GetComposeYaml())
	if err != nil {
		reason, code := classifyCatalogueErr(err)
		s.recordAppRefusal("install-app", details{"app": appID, "version": version, "reason": reason})
		return nil, refuse(code, reason, "the app release payload failed verification")
	}
	if err := checkManifestPolicy(manifest); err != nil {
		s.recordAppRefusal("install-app", details{"app": appID, "version": version, "reason": "policy"})
		return nil, err
	}

	if err := cfg.Runtime.Ping(ctx); err != nil {
		return nil, refuse(codes.Unavailable, "DOCKER_UNAVAILABLE", "Docker is not running or unreachable")
	}

	if err := s.sweepApp(ctx, cfg, appID); err != nil {
		slog.Error("the rest of an app can't be deleted", "app", appID, "error", err)
	}

	appDir := filepath.Join(cfg.AppsDir, appID)
	acasaDir := filepath.Join(appDir, appMetaDirName)
	resolvedPath := filepath.Join(acasaDir, appResolvedName)

	existing, exists, err := readAppMeta(appDir)
	if err != nil {
		return nil, refuse(codes.FailedPrecondition, "APP_DATA_DAMAGED", "the existing app metadata cannot be read")
	}
	if exists && existing.EverFinished && existing.Version != version {
		return nil, refuse(codes.FailedPrecondition, "VERSION_MISMATCH", "existing app data belongs to another version; use app update instead")
	}

	// Pre-flight disk space checks on both /var/lib/acasa/apps and DockerRootDir.
	if err := checkInstallSpace(ctx, cfg); err != nil {
		return nil, err
	}

	// Select a candidate port without mutating apps.json yet so refused installs
	// never touch disk or leak ports.
	hostPort, otherPorts, hadPort, err := s.selectHostPort(appID)
	if err != nil {
		return nil, err
	}

	appSpec := s.buildAppSpec(manifest, appDir, hostPort, otherPorts, false)
	resolvedYAML, err := apps.Check(ctx, req.GetComposeYaml(), appSpec)
	if err != nil {
		return nil, s.handleCheckRefusal("install-app", appID, version, err)
	}

	about := details{"app": appID, "version": version}
	startedAs, err := s.auditAppStart("install-app", about)
	if err != nil {
		return nil, err
	}

	// Persist host_port only after apps.Check and audit start succeed; if another
	// app grabbed our candidate concurrently, re-run apps.Check with the final port.
	if !hadPort {
		reserved, err := s.reserveHostPort(appID, hostPort)
		if err != nil {
			s.auditAppEnd("install-app", startedAs, false, about)
			return nil, err
		}
		if reserved != hostPort {
			hostPort = reserved
			appSpec = s.buildAppSpec(manifest, appDir, hostPort, otherPorts, false)
			resolvedYAML, err = apps.Check(ctx, req.GetComposeYaml(), appSpec)
			if err != nil {
				s.auditAppEnd("install-app", startedAs, false, about)
				return nil, s.handleCheckRefusal("install-app", appID, version, err)
			}
		}
	}

	// If retrying an unfinished first install, stop any leftover containers and
	// safely reset declared data folders (never following symlinks).
	if exists && !existing.EverFinished {
		if _, statErr := os.Lstat(resolvedPath); statErr == nil {
			downCtx, cancel := context.WithTimeout(ctx, cfg.OpTimeout)
			_ = cfg.Runtime.Down(downCtx, acasaDir, apps.Project(appID), resolvedPath, false)
			cancel()
		}
		if err := emptyDeclaredDataFolders(appDir, manifest.Data, cfg.SkipChown); err != nil {
			s.auditAppEnd("install-app", startedAs, false, about)
			return nil, mapDiskErr(err)
		}
	}

	meta := appMeta{
		Format:       1,
		App:          appID,
		Version:      version,
		Secrets:      map[string]string{},
		EverFinished: exists && existing.EverFinished,
		Digests: appDigests{
			ManifestSHA256: rel.ManifestSHA256,
			ComposeSHA256:  rel.ComposeSHA256,
		},
	}
	if exists && existing.Secrets != nil {
		meta.Secrets = maps.Clone(existing.Secrets)
	}

	if !exists {
		if err := stageNewAppDir(cfg.AppsDir, appID, manifest.Data, meta, req.GetCatalogueEnvelope(), req.GetManifestJson(), req.GetComposeYaml(), resolvedYAML, cfg.SkipChown); err != nil {
			s.auditAppEnd("install-app", startedAs, false, about)
			return nil, mapDiskErr(err)
		}
	} else {
		if err := updateExistingAppDir(appDir, manifest.Data, meta, req.GetCatalogueEnvelope(), req.GetManifestJson(), req.GetComposeYaml(), resolvedYAML, cfg.SkipChown); err != nil {
			s.auditAppEnd("install-app", startedAs, false, about)
			return nil, mapDiskErr(err)
		}
	}

	if err := cfg.CheckFolders(appSpec); err != nil {
		s.auditAppEnd("install-app", startedAs, false, about)
		return nil, s.handleCheckRefusal("install-app", appID, version, err)
	}

	pullCtx, pullCancel := context.WithTimeout(ctx, cfg.PullTimeout)
	err = cfg.Runtime.Pull(pullCtx, acasaDir, apps.Project(appID), resolvedPath)
	pullCancel()
	if err != nil {
		s.auditAppEnd("install-app", startedAs, false, about)
		if errors.Is(err, platform.ErrNoSpace) {
			return nil, refuse(codes.ResourceExhausted, "NO_SPACE", "not enough free disk space to pull the app image")
		}
		return nil, refuse(codes.FailedPrecondition, "IMAGE_PULL_FAILED", "failed to pull the app image")
	}

	upCtx, upCancel := context.WithTimeout(ctx, cfg.OpTimeout)
	err = cfg.Runtime.Up(upCtx, acasaDir, apps.Project(appID), resolvedPath, false)
	upCancel()
	if err != nil {
		if !meta.EverFinished {
			downCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.OpTimeout)
			_ = cfg.Runtime.Down(downCtx, acasaDir, apps.Project(appID), resolvedPath, false)
			cancel()
		}
		s.auditAppEnd("install-app", startedAs, false, about)
		if errors.Is(err, platform.ErrNoSpace) {
			return nil, refuse(codes.ResourceExhausted, "NO_SPACE", "not enough free disk space to start the app")
		}
		return nil, refuse(codes.FailedPrecondition, "CONTAINER_START_FAILED", "failed to start app containers")
	}

	healthCtx, healthCancel := context.WithTimeout(ctx, cfg.HealthTimeout)
	err = cfg.Runtime.HealthCheck(healthCtx, hostPort, manifest.HealthCheck.Path)
	healthCancel()
	if err != nil {
		if !meta.EverFinished {
			downCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.OpTimeout)
			_ = cfg.Runtime.Down(downCtx, acasaDir, apps.Project(appID), resolvedPath, false)
			cancel()
		}
		s.auditAppEnd("install-app", startedAs, false, about)
		return nil, refuse(codes.DeadlineExceeded, "HEALTH_CHECK_FAILED", "the app did not answer its health check in time")
	}

	// Health check passed: atomically flush monotonic ever_finished = true before returning.
	meta.EverFinished = true
	if err := writeAppMeta(appDir, meta, cfg.SkipChown); err != nil {
		s.auditAppEnd("install-app", startedAs, false, about)
		return nil, mapDiskErr(err)
	}
	if err := s.setDesiredAppState(appID, hostPort, "running"); err != nil {
		s.auditAppEnd("install-app", startedAs, false, about)
		return nil, mapDiskErr(err)
	}

	complete := s.auditAppEnd("install-app", startedAs, true, about)
	return &hostdv1.InstallAppResponse{
		AppId:           appID,
		Version:         version,
		HostPort:        uint32(hostPort),
		AuditIncomplete: !complete,
	}, nil
}

// StartApp implements the contract.
func (s *Server) StartApp(ctx context.Context, req *hostdv1.StartAppRequest) (*hostdv1.StartAppResponse, error) {
	appID := req.GetAppId()
	cfg, err := s.acquireAppOp(ctx, appID)
	if err != nil {
		return nil, err
	}
	defer s.releaseAppOp(appID)
	s.endDeletion(appID) // the app is wanted again

	if len(cfg.CatalogueKeys) == 0 {
		return nil, refuse(codes.FailedPrecondition, "NO_CATALOGUE_KEY", "this build trusts no app catalogue signing key")
	}
	if err := cfg.Runtime.Ping(ctx); err != nil {
		return nil, refuse(codes.Unavailable, "DOCKER_UNAVAILABLE", "Docker is not running or unreachable")
	}

	appDir := filepath.Join(cfg.AppsDir, appID)
	acasaDir := filepath.Join(appDir, appMetaDirName)
	resolvedPath := filepath.Join(acasaDir, appResolvedName)

	meta, exists, err := readAppMeta(appDir)
	if err != nil {
		return nil, refuse(codes.FailedPrecondition, "APP_DATA_DAMAGED", "the stored app metadata cannot be read")
	}
	if !exists {
		return nil, refuse(codes.NotFound, "APP_NOT_INSTALLED", "this app is not installed")
	}

	// Refuse if any newer catalogue has marked this version blocked.
	s.mu.Lock()
	seen, seenErr := s.loadCatalogueSeenLocked()
	s.mu.Unlock()
	if seenErr != nil {
		return nil, internal(seenErr)
	}
	if blockedForApp := seen.Blocked[appID]; blockedForApp != nil {
		if _, blocked := blockedForApp[catalogue.CanonicalVersion(meta.Version)]; blocked {
			s.recordAppRefusal("start-app", details{"app": appID, "version": meta.Version, "reason": "VERSION_BLOCKED"})
			return nil, refuse(codes.FailedPrecondition, "VERSION_BLOCKED", "this app version is marked bad and cannot start")
		}
	}

	catDir := filepath.Join(acasaDir, "catalogue", meta.Version)
	envRaw, err := os.ReadFile(filepath.Join(catDir, "envelope.json")) //nolint:gosec // appID & version validated
	if err != nil {
		return nil, refuse(codes.FailedPrecondition, "APP_DATA_DAMAGED", "stored signed catalogue is missing")
	}
	manifestRaw, err := os.ReadFile(filepath.Join(catDir, "manifest.json")) //nolint:gosec // validated
	if err != nil {
		return nil, refuse(codes.FailedPrecondition, "APP_DATA_DAMAGED", "stored manifest is missing")
	}
	composeRaw, err := os.ReadFile(filepath.Join(catDir, "compose.yaml")) //nolint:gosec // validated
	if err != nil {
		return nil, refuse(codes.FailedPrecondition, "APP_DATA_DAMAGED", "stored compose file is missing")
	}

	manifest, _, err := catalogue.VerifyStoredRelease(envRaw, manifestRaw, composeRaw, cfg.CatalogueKeys, appID, meta.Version)
	if err != nil {
		reason, code := classifyCatalogueErr(err)
		s.recordAppRefusal("start-app", details{"app": appID, "version": meta.Version, "reason": reason})
		return nil, refuse(code, reason, "the stored app release failed verification")
	}
	if err := checkManifestPolicy(manifest); err != nil {
		s.recordAppRefusal("start-app", details{"app": appID, "version": meta.Version, "reason": "policy"})
		return nil, err
	}

	hostPort, otherPorts, err := s.ensureHostPort(appID)
	if err != nil {
		return nil, err
	}

	existingContainers, _ := cfg.Runtime.Containers(ctx, apps.Project(appID))
	alreadyRunning := false
	for _, c := range existingContainers {
		if c.State == "running" {
			alreadyRunning = true
			break
		}
	}
	appSpec := s.buildAppSpec(manifest, appDir, hostPort, otherPorts, alreadyRunning)
	resolvedYAML, err := apps.Check(ctx, composeRaw, appSpec)
	if err != nil {
		return nil, s.handleCheckRefusal("start-app", appID, meta.Version, err)
	}
	if err := writeRootFile(resolvedPath, resolvedYAML, 0o600, cfg.SkipChown); err != nil {
		return nil, mapDiskErr(err)
	}
	if err := cfg.CheckFolders(appSpec); err != nil {
		return nil, s.handleCheckRefusal("start-app", appID, meta.Version, err)
	}

	about := details{"app": appID, "version": meta.Version}
	startedAs, err := s.auditAppStart("start-app", about)
	if err != nil {
		return nil, err
	}

	upCtx, upCancel := context.WithTimeout(ctx, cfg.OpTimeout)
	err = cfg.Runtime.Up(upCtx, acasaDir, apps.Project(appID), resolvedPath, true)
	upCancel()
	if err != nil {
		s.auditAppEnd("start-app", startedAs, false, about)
		return nil, refuse(codes.FailedPrecondition, "CONTAINER_START_FAILED", "failed to start app containers")
	}

	healthCtx, healthCancel := context.WithTimeout(ctx, cfg.HealthTimeout)
	err = cfg.Runtime.HealthCheck(healthCtx, hostPort, manifest.HealthCheck.Path)
	healthCancel()
	if err != nil {
		s.auditAppEnd("start-app", startedAs, false, about)
		return nil, refuse(codes.DeadlineExceeded, "HEALTH_CHECK_FAILED", "the app did not answer its health check in time")
	}

	if !meta.EverFinished {
		meta.EverFinished = true
		if err := writeAppMeta(appDir, meta, cfg.SkipChown); err != nil {
			s.auditAppEnd("start-app", startedAs, false, about)
			return nil, mapDiskErr(err)
		}
	}
	if err := s.setDesiredAppState(appID, hostPort, "running"); err != nil {
		s.auditAppEnd("start-app", startedAs, false, about)
		return nil, mapDiskErr(err)
	}

	complete := s.auditAppEnd("start-app", startedAs, true, about)
	return &hostdv1.StartAppResponse{
		AppId:           appID,
		Version:         meta.Version,
		HostPort:        uint32(hostPort),
		AuditIncomplete: !complete,
	}, nil
}

// StopApp implements the contract.
func (s *Server) StopApp(ctx context.Context, req *hostdv1.StopAppRequest) (*hostdv1.StopAppResponse, error) {
	appID := req.GetAppId()
	cfg, err := s.acquireAppOp(ctx, appID)
	if err != nil {
		return nil, err
	}
	defer s.releaseAppOp(appID)

	if err := cfg.Runtime.Ping(ctx); err != nil {
		return nil, refuse(codes.Unavailable, "DOCKER_UNAVAILABLE", "Docker is not running or unreachable")
	}

	appDir := filepath.Join(cfg.AppsDir, appID)
	acasaDir := filepath.Join(appDir, appMetaDirName)
	resolvedPath := filepath.Join(acasaDir, appResolvedName)

	meta, exists, err := readAppMeta(appDir)
	if err != nil {
		return nil, refuse(codes.FailedPrecondition, "APP_DATA_DAMAGED", "the stored app metadata cannot be read")
	}
	if !exists {
		return nil, refuse(codes.NotFound, "APP_NOT_INSTALLED", "this app is not installed")
	}

	about := details{"app": appID, "version": meta.Version}
	startedAs, err := s.auditAppStart("stop-app", about)
	if err != nil {
		return nil, err
	}

	if _, statErr := os.Lstat(resolvedPath); statErr == nil {
		stopCtx, stopCancel := context.WithTimeout(ctx, cfg.OpTimeout)
		err = cfg.Runtime.Stop(stopCtx, acasaDir, apps.Project(appID), resolvedPath)
		stopCancel()
		if err != nil {
			s.auditAppEnd("stop-app", startedAs, false, about)
			return nil, refuse(codes.FailedPrecondition, "CONTAINER_STOP_FAILED", "failed to stop app containers")
		}
	} else {
		cs, cErr := cfg.Runtime.Containers(ctx, apps.Project(appID))
		if cErr != nil || len(cs) > 0 {
			s.auditAppEnd("stop-app", startedAs, false, about)
			return nil, refuse(codes.FailedPrecondition, "APP_DATA_DAMAGED", "cannot stop running containers because resolved.yaml is missing")
		}
	}

	if err := s.setDesiredAppState(appID, 0, "stopped"); err != nil {
		s.auditAppEnd("stop-app", startedAs, false, about)
		return nil, mapDiskErr(err)
	}

	complete := s.auditAppEnd("stop-app", startedAs, true, about)
	return &hostdv1.StopAppResponse{AuditIncomplete: !complete}, nil
}

// RemoveApp implements the contract.
func (s *Server) RemoveApp(ctx context.Context, req *hostdv1.RemoveAppRequest) (*hostdv1.RemoveAppResponse, error) {
	appID := req.GetAppId()
	cfg, err := s.acquireAppOp(ctx, appID)
	if err != nil {
		return nil, err
	}
	defer s.releaseAppOp(appID)
	if req.GetDeleteData() {
		if err := s.mayDelete(appID); err != nil {
			return nil, err
		}
	}

	if err := cfg.Runtime.Ping(ctx); err != nil {
		return nil, refuse(codes.Unavailable, "DOCKER_UNAVAILABLE", "Docker is not running or unreachable")
	}

	appDir := filepath.Join(cfg.AppsDir, appID)
	acasaDir := filepath.Join(appDir, appMetaDirName)
	resolvedPath := filepath.Join(acasaDir, appResolvedName)

	_, dirErr := os.Lstat(appDir)
	dirExists := dirErr == nil
	if dirErr != nil && !errors.Is(dirErr, fs.ErrNotExist) {
		return nil, internal(dirErr)
	}

	s.mu.Lock()
	st, stErr := s.loadHostAppsLocked()
	s.mu.Unlock()
	if stErr != nil {
		return nil, internal(stErr)
	}
	_, recExists := st.Apps[appID]
	if !dirExists && !recExists {
		return nil, refuse(codes.NotFound, "APP_NOT_INSTALLED", "this app is not installed")
	}

	about := details{"app": appID, "delete_data": fmt.Sprintf("%t", req.GetDeleteData())}
	startedAs, err := s.auditAppStart("remove-app", about)
	if err != nil {
		return nil, err
	}

	if _, statErr := os.Lstat(resolvedPath); statErr == nil {
		downCtx, downCancel := context.WithTimeout(ctx, cfg.OpTimeout)
		err = cfg.Runtime.Down(downCtx, acasaDir, apps.Project(appID), resolvedPath, req.GetDeleteData())
		downCancel()
		if err != nil {
			s.auditAppEnd("remove-app", startedAs, false, about)
			return nil, refuse(codes.FailedPrecondition, "CONTAINER_REMOVE_FAILED", "failed to remove app containers")
		}
	} else {
		cs, cErr := cfg.Runtime.Containers(ctx, apps.Project(appID))
		if cErr != nil || len(cs) > 0 {
			s.auditAppEnd("remove-app", startedAs, false, about)
			return nil, refuse(codes.FailedPrecondition, "APP_DATA_DAMAGED", "cannot remove running containers because resolved.yaml is missing")
		}
	}

	if req.GetDeleteData() {
		err := s.mayDelete(appID) // the admin may have lost their rights since
		if err == nil && dirExists {
			if err = setAppAside(cfg.AppsDir, appID); err != nil {
				err = mapDiskErr(err)
			}
		}
		if err != nil {
			s.auditAppEnd("remove-app", startedAs, false, about)
			return nil, err
		}
		s.endDeletion(appID)
		if err := s.sweepApp(ctx, cfg, appID); err != nil {
			s.auditAppEnd("remove-app", startedAs, false, about)
			return nil, internal(err)
		}
		if err := s.deleteHostAppRecord(appID); err != nil {
			s.auditAppEnd("remove-app", startedAs, false, about)
			return nil, mapDiskErr(err)
		}
	} else {
		if err := s.setDesiredAppState(appID, 0, "removed"); err != nil {
			s.auditAppEnd("remove-app", startedAs, false, about)
			return nil, mapDiskErr(err)
		}
	}

	complete := s.auditAppEnd("remove-app", startedAs, true, about)
	return &hostdv1.RemoveAppResponse{AuditIncomplete: !complete}, nil
}

// GetApp implements the contract. Read-only: answers even when the audit log
// is broken or a self-update is open.
func (s *Server) GetApp(ctx context.Context, req *hostdv1.GetAppRequest) (*hostdv1.GetAppResponse, error) {
	appID := req.GetAppId()
	if err := checkAppID(appID); err != nil {
		return nil, err
	}
	cfg, records, err := s.appRecords()
	if err != nil {
		return nil, err
	}
	app, err := lookAtApp(ctx, cfg, appID, records[appID], cfg.Runtime.Ping(ctx) == nil)
	if err != nil {
		return nil, refuse(codes.FailedPrecondition, "APP_DATA_DAMAGED", "the stored app metadata cannot be read")
	}
	return app, nil
}

// ListApps implements the contract. It only reads, like GetApp.
func (s *Server) ListApps(ctx context.Context, _ *hostdv1.ListAppsRequest) (*hostdv1.ListAppsResponse, error) {
	cfg, records, err := s.appRecords()
	if err != nil {
		return nil, err
	}
	folders, err := os.ReadDir(cfg.AppsDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, internal(err)
	}
	dockerOK := cfg.Runtime.Ping(ctx) == nil
	out := &hostdv1.ListAppsResponse{}
	for _, folder := range folders {
		appID := folder.Name()
		if checkAppID(appID) != nil { // such as one that is just being made
			continue
		}
		app, err := lookAtApp(ctx, cfg, appID, records[appID], dockerOK)
		if err != nil {
			app = &hostdv1.GetAppResponse{AppId: appID, State: hostdv1.AppState_APP_STATE_DAMAGED, DockerAvailable: dockerOK, Removed: records[appID].DesiredState == "removed"}
		}
		if app.GetState() != hostdv1.AppState_APP_STATE_NOT_INSTALLED { // removed in this moment
			out.Apps = append(out.Apps, app)
		}
	}
	return out, nil
}

// appRecords also answers when apps.json is damaged. The apps are then here
// without their ports.
func (s *Server) appRecords() (AppConfig, map[string]hostAppRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.appCfg.Runtime == nil || s.appCfg.AppsDir == "" {
		return AppConfig{}, nil, refuse(codes.FailedPrecondition, "APPS_NOT_CONFIGURED", "app runtime is not configured")
	}
	st, err := s.loadHostAppsLocked()
	if err != nil {
		slog.Error("the ports of the apps can't be read", "error", err)
		return s.appCfg, nil, nil
	}
	return s.appCfg, st.Apps, nil
}

func lookAtApp(ctx context.Context, cfg AppConfig, appID string, rec hostAppRecord, dockerOK bool) (*hostdv1.GetAppResponse, error) {
	out := &hostdv1.GetAppResponse{AppId: appID, DockerAvailable: dockerOK}
	appDir := filepath.Join(cfg.AppsDir, appID)
	meta, exists, err := readAppMeta(appDir)
	if err != nil {
		return nil, err
	}
	if !exists {
		out.State = hostdv1.AppState_APP_STATE_NOT_INSTALLED
		return out, nil
	}
	out.Version, out.HostPort, out.EverFinished = meta.Version, uint32(rec.HostPort), meta.EverFinished
	out.Removed = rec.DesiredState == "removed"
	if info, err := os.Stat(filepath.Join(appDir, appMetaDirName, appMetaFileName)); err == nil {
		out.InstalledAt = timestamppb.New(info.ModTime())
	}
	if !dockerOK {
		out.State = hostdv1.AppState_APP_STATE_DOCKER_UNAVAILABLE
		return out, nil
	}
	cs, err := cfg.Runtime.Containers(ctx, apps.Project(appID))
	if err != nil {
		out.DockerAvailable = false
		out.State = hostdv1.AppState_APP_STATE_DOCKER_UNAVAILABLE
		return out, nil //nolint:nilerr // the state says it
	}
	anyRunning := false
	for _, c := range cs {
		anyRunning = anyRunning || c.State == "running"
		out.Containers = append(out.Containers, &hostdv1.AppContainer{Service: c.Service, State: c.State, Status: c.Status})
	}
	switch {
	case anyRunning:
		out.State = hostdv1.AppState_APP_STATE_RUNNING
	case !meta.EverFinished:
		out.State = hostdv1.AppState_APP_STATE_UNFINISHED
	case len(cs) == 0 && out.Removed:
		out.State = hostdv1.AppState_APP_STATE_REMOVED
	default:
		out.State = hostdv1.AppState_APP_STATE_STOPPED
	}
	return out, nil
}

func (s *Server) buildAppSpec(m catalogue.AppManifest, appDir string, hostPort uint16, otherAppPorts []uint16, excludeExtraPorts bool) apps.App {
	extraPorts := make([]apps.Port, 0, len(m.Ports))
	exclude := make([]uint16, 0, 1+len(m.Ports))
	exclude = append(exclude, hostPort)
	for _, p := range m.Ports {
		if p.Port > 0 && p.Port <= 65535 {
			extraPorts = append(extraPorts, apps.Port{
				Service:  p.Service,
				Number:   uint16(p.Port),
				Protocol: p.Protocol,
			})
			if excludeExtraPorts {
				exclude = append(exclude, uint16(p.Port))
			}
		}
	}
	if s.appCfg.PretendDir != "" {
		appDir = filepath.Join(s.appCfg.PretendDir, m.ID)
	}
	return apps.App{
		ID:          m.ID,
		Folder:      appDir,
		ServerPorts: s.buildServerPorts(otherAppPorts, exclude),
		Data:        m.Data,
		Web: apps.Web{
			Service: m.Web.Service,
			Port:    uint16(m.Web.Port), //nolint:gosec // validated 1..65535 by ValidateManifest
			Host:    hostPort,
		},
		Ports: extraPorts,
	}
}

func checkManifestPolicy(m catalogue.AppManifest) error {
	if m.HasSecurityExceptions() {
		return refuse(codes.PermissionDenied, "EXCEPTION_NOT_ALLOWED", "apps requesting host security exceptions are not allowed")
	}
	if len(m.Secrets) > 0 {
		return refuse(codes.Unimplemented, "UNSUPPORTED_MANIFEST_FEATURE", "generated app secrets are not supported in this version")
	}
	if m.Settings != nil && len(m.Settings.Required) > 0 {
		return refuse(codes.Unimplemented, "UNSUPPORTED_MANIFEST_FEATURE", "required app settings are not supported in this version")
	}
	if m.GPU == "required" {
		return refuse(codes.Unimplemented, "UNSUPPORTED_MANIFEST_FEATURE", "GPU passthrough is not supported in this version")
	}
	return nil
}

func (s *Server) handleCheckRefusal(action, appID, version string, err error) error {
	var r *apps.Refusal
	if errors.As(err, &r) {
		reason := "COMPOSE_" + strings.ToUpper(r.Code)
		// Never include r.Text in logs or responses: it can repeat part of the Compose file.
		s.recordAppRefusal(action, details{"app": appID, "version": version, "reason": reason})
		if r.Code == "exception" {
			return refuse(codes.PermissionDenied, reason, "the app requested forbidden host privileges")
		}
		if r.Code == "folder" {
			return refuse(codes.FailedPrecondition, reason, "the app data folder failed safety checks")
		}
		return refuse(codes.InvalidArgument, reason, "the app compose file failed safety checks")
	}
	return refuse(codes.Internal, "COMPOSE_CHECK_FAILED", "failed to validate the app compose file")
}

func classifyCatalogueErr(err error) (string, codes.Code) {
	switch {
	case errors.Is(err, catalogue.ErrUntrustedKey), errors.Is(err, catalogue.ErrInvalidSignature):
		return "CATALOGUE_UNTRUSTED", codes.PermissionDenied
	case errors.Is(err, catalogue.ErrExpiredIndex):
		return "CATALOGUE_EXPIRED", codes.FailedPrecondition
	case errors.Is(err, catalogue.ErrIndexRollback):
		return "CATALOGUE_ROLLBACK", codes.FailedPrecondition
	case errors.Is(err, catalogue.ErrVersionBlocked):
		return "VERSION_BLOCKED", codes.FailedPrecondition
	case errors.Is(err, catalogue.ErrAppNotFound):
		return "APP_NOT_FOUND", codes.NotFound
	case errors.Is(err, catalogue.ErrDigestMismatch):
		return "DIGEST_MISMATCH", codes.FailedPrecondition
	default:
		return "CATALOGUE_INVALID", codes.InvalidArgument
	}
}

func checkInstallSpace(ctx context.Context, cfg AppConfig) error {
	freeApps, err := cfg.FreeSpace(cfg.AppsDir)
	if err != nil {
		return internal(err)
	}
	if freeApps < minAppsFreeBytes {
		return refuse(codes.ResourceExhausted, "NO_SPACE", fmt.Sprintf("only %d MB free on app storage", freeApps>>20))
	}
	dockerRoot, err := cfg.Runtime.DataRoot(ctx)
	if err == nil && dockerRoot != "" {
		if freeDocker, fsErr := cfg.FreeSpace(dockerRoot); fsErr == nil && freeDocker < minDockerFreeBytes {
			return refuse(codes.ResourceExhausted, "NO_SPACE", fmt.Sprintf("only %d MB free on Docker storage", freeDocker>>20))
		}
	}
	return nil
}

func mapDiskErr(err error) error {
	if errors.Is(err, unix.ENOSPC) {
		return refuse(codes.ResourceExhausted, "NO_SPACE", "not enough free disk space")
	}
	return internal(err)
}
