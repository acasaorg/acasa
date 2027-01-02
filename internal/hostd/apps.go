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
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/acasaorg/acasa/internal/apps"
	"github.com/acasaorg/acasa/internal/catalogue"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/lists"
	"github.com/acasaorg/acasa/internal/platform"
	"github.com/acasaorg/acasa/internal/updates/appupdate"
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
	SharesBlocks  func(path string) bool // a copy takes no space at first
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
	if cfg.SharesBlocks == nil {
		cfg.SharesBlocks = platform.SharesBlocks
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
	if err := os.RemoveAll(filepath.Join(s.dir, packedDir)); err != nil { // the backup that wanted them is gone
		slog.Error("the files of an interrupted backup stay", "error", err)
	}
	s.reserveOpenUpdates()
	s.reserveHeldApps()
}

func checkAppID(id string) error {
	if len(id) < 2 || len(id) > 48 || !validAppID.MatchString(id) {
		return refuse(codes.InvalidArgument, "BAD_APP_ID", "this is not a valid app ID")
	}
	return nil
}

// acquireAppOp reserves an app for one operation. Nothing else may happen to it
// while an update is open.
func (s *Server) acquireAppOp(ctx context.Context, appID string) (AppConfig, error) {
	cfg, last, err := s.acquireAnyApp(ctx, appID)
	if err == nil && last.Open() {
		s.releaseAppOp(appID)
		return AppConfig{}, refuse(codes.FailedPrecondition, "UPDATE_STUCK", "an update of this app could not go back yet")
	}
	return cfg, err
}

// acquireAnyApp also reserves an app whose update is stuck.
func (s *Server) acquireAnyApp(ctx context.Context, appID string) (AppConfig, appupdate.Update, error) {
	cfg, err := s.reserveApp(ctx, appID)
	if err != nil {
		return AppConfig{}, appupdate.Update{}, err
	}
	if err := notRestoring(s.appRestore(appID)); err != nil {
		s.releaseAppOp(appID)
		return AppConfig{}, appupdate.Update{}, err
	}
	last, err := s.lastUpdate(appID)
	if err != nil {
		s.releaseAppOp(appID)
		return AppConfig{}, appupdate.Update{}, refuse(codes.FailedPrecondition, "APP_DATA_DAMAGED", "the record of the last update cannot be read")
	}
	return cfg, last, nil
}

func (s *Server) reserveApp(ctx context.Context, appID string) (AppConfig, error) {
	return s.reserve(ctx, appID, true)
}

func (s *Server) reserve(ctx context.Context, appID string, wantOwner bool) (AppConfig, error) {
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
	if err := s.wantAdmins(); wantOwner && err != nil {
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
	if err := removeFile(s.holdFile(appID)); err != nil { // what an admin wants counts more
		return err
	}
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
	if err := removeFile(s.holdFile(appID)); err != nil {
		return err
	}
	st, err := s.loadHostAppsLocked()
	if err != nil {
		return err
	}
	delete(st.Apps, appID)
	return s.saveHostAppsLocked(st)
}

// signedFiles are those of one version of an app, as acasad got them.
type signedFiles interface {
	GetAppId() string
	GetVersion() string
	GetManifestJson() []byte
	GetComposeYaml() []byte
}

// verifyRelease trusts nothing that acasad sends, and remembers the newest list.
func (s *Server) verifyRelease(ctx context.Context, cfg AppConfig, action string, req signedFiles) (manifest catalogue.AppManifest, rel catalogue.ReleaseEntry, list []byte, _ error) {
	appID, version := req.GetAppId(), req.GetVersion()
	if len(cfg.CatalogueKeys) == 0 {
		return manifest, rel, nil, refuse(codes.FailedPrecondition, "NO_CATALOGUE_KEY", "this build trusts no app catalogue signing key")
	}
	if len(version) == 0 || len(version) > 64 {
		return manifest, rel, nil, refuse(codes.InvalidArgument, "BAD_VERSION", "this is not a valid app version")
	}
	if len(req.GetManifestJson()) == 0 || len(req.GetManifestJson()) > maxManifestReqSize ||
		len(req.GetComposeYaml()) == 0 || len(req.GetComposeYaml()) > maxComposeReqSize {
		return manifest, rel, nil, refuse(codes.InvalidArgument, "PAYLOAD_TOO_LARGE", "catalogue payload size is out of bounds")
	}

	list, err := s.newList(ctx, lists.Apps)
	if err != nil {
		return manifest, rel, nil, err
	}

	// Verify the list with the persisted anti-rollback sequence.
	s.mu.Lock()
	seen, err := s.loadCatalogueSeenLocked()
	s.mu.Unlock()
	if err != nil {
		return manifest, rel, nil, internal(err)
	}

	idx, err := catalogue.VerifyIndexBytes(list, catalogue.VerifyOptions{
		TrustedKeys: cfg.CatalogueKeys,
		MinSequence: seen.MinSequence,
		Now:         s.now,
	})
	if err != nil {
		reason, code := classifyCatalogueErr(err)
		s.recordAppRefusal(action, details{"app": appID, "reason": reason})
		return manifest, rel, nil, refuse(code, reason, "the app catalogue failed verification")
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
		return manifest, rel, nil, mapDiskErr(err)
	}
	if rolledBack {
		s.recordAppRefusal(action, details{"app": appID, "version": version, "reason": "CATALOGUE_ROLLBACK"})
		return manifest, rel, nil, refuse(codes.FailedPrecondition, "CATALOGUE_ROLLBACK", "the app catalogue sequence number rolled back")
	}
	if blockedBySeen {
		s.recordAppRefusal(action, details{"app": appID, "version": version, "reason": "VERSION_BLOCKED"})
		return manifest, rel, nil, refuse(codes.FailedPrecondition, "VERSION_BLOCKED", "this app version is marked bad and cannot be installed")
	}

	manifest, rel, err = idx.VerifyReleasePayloads(appID, version, req.GetManifestJson(), req.GetComposeYaml())
	if err != nil {
		reason, code := classifyCatalogueErr(err)
		s.recordAppRefusal(action, details{"app": appID, "version": version, "reason": reason})
		return manifest, rel, nil, refuse(code, reason, "the app release payload failed verification")
	}
	if err := checkManifestPolicy(manifest); err != nil {
		s.recordAppRefusal(action, details{"app": appID, "version": version, "reason": "policy"})
		return manifest, rel, nil, err
	}
	return manifest, rel, list, nil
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

	manifest, rel, list, err := s.verifyRelease(ctx, cfg, "install-app", req)
	if err != nil {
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
		if err := stageNewAppDir(cfg.AppsDir, appID, manifest.Data, meta, list, req.GetManifestJson(), req.GetComposeYaml(), resolvedYAML, cfg.SkipChown); err != nil {
			s.auditAppEnd("install-app", startedAs, false, about)
			return nil, mapDiskErr(err)
		}
	} else {
		if err := updateExistingAppDir(appDir, manifest.Data, meta, list, req.GetManifestJson(), req.GetComposeYaml(), resolvedYAML, cfg.SkipChown); err != nil {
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

// readyApp is an app whose stored files have just passed every check.
type readyApp struct {
	dir      string // of the app
	meta     appMeta
	manifest catalogue.AppManifest
	port     uint16
}

// makeReady checks the stored files of an app again and writes its Compose file.
// Only going back from an update takes a version that is marked bad.
func (s *Server) makeReady(ctx context.Context, cfg AppConfig, action, appID string, evenBlocked bool) (app readyApp, _ error) {
	if len(cfg.CatalogueKeys) == 0 {
		return app, refuse(codes.FailedPrecondition, "NO_CATALOGUE_KEY", "this build trusts no app catalogue signing key")
	}
	if err := cfg.Runtime.Ping(ctx); err != nil {
		return app, refuse(codes.Unavailable, "DOCKER_UNAVAILABLE", "Docker is not running or unreachable")
	}

	app.dir = filepath.Join(cfg.AppsDir, appID)
	meta, exists, err := readAppMeta(app.dir)
	if err != nil {
		return app, refuse(codes.FailedPrecondition, "APP_DATA_DAMAGED", "the stored app metadata cannot be read")
	}
	if !exists {
		return app, refuse(codes.NotFound, "APP_NOT_INSTALLED", "this app is not installed")
	}
	app.meta = meta

	s.mu.Lock()
	seen, err := s.loadCatalogueSeenLocked()
	s.mu.Unlock()
	if err != nil {
		return app, internal(err)
	}
	if _, blocked := seen.Blocked[appID][catalogue.CanonicalVersion(meta.Version)]; blocked && !evenBlocked {
		s.recordAppRefusal(action, details{"app": appID, "version": meta.Version, "reason": "VERSION_BLOCKED"})
		return app, refuse(codes.FailedPrecondition, "VERSION_BLOCKED", "this app version is marked bad and cannot start")
	}

	manifest, _, composeRaw, err := s.storedRelease(cfg, action, appID, meta.Version)
	if err != nil {
		return app, err
	}
	app.manifest = manifest

	var otherPorts []uint16
	if app.port, otherPorts, err = s.ensureHostPort(appID); err != nil {
		return app, err
	}
	containers, _ := cfg.Runtime.Containers(ctx, apps.Project(appID))
	spec := s.buildAppSpec(manifest, app.dir, app.port, otherPorts, anyRuns(containers))
	resolvedYAML, err := apps.Check(ctx, composeRaw, spec)
	if err != nil {
		return app, s.handleCheckRefusal(action, appID, meta.Version, err)
	}
	if err := writeRootFile(filepath.Join(app.dir, appMetaDirName, appResolvedName), resolvedYAML, 0o600, cfg.SkipChown); err != nil {
		return app, mapDiskErr(err)
	}
	if err := cfg.CheckFolders(spec); err != nil {
		return app, s.handleCheckRefusal(action, appID, meta.Version, err)
	}
	return app, nil
}

func anyRuns(containers []apps.ContainerStatus) bool {
	return slices.ContainsFunc(containers, func(c apps.ContainerStatus) bool { return c.State == "running" })
}

// storedRelease checks the signed files that are kept with the app.
func (s *Server) storedRelease(cfg AppConfig, action, appID, version string) (manifest catalogue.AppManifest, digests appDigests, compose []byte, _ error) {
	folder := releaseFolder(filepath.Join(cfg.AppsDir, appID), version)
	var files [3][]byte
	for i, name := range []string{"envelope.json", "manifest.json", "compose.yaml"} {
		raw, err := os.ReadFile(filepath.Join(folder, name)) //nolint:gosec // the ID and the version are checked
		if err != nil {
			return manifest, digests, nil, refuse(codes.FailedPrecondition, "APP_DATA_DAMAGED", "stored "+name+" is missing")
		}
		files[i] = raw
	}
	return s.checkRelease(cfg, action, appID, version, files)
}

func (s *Server) checkRelease(cfg AppConfig, action, appID, version string, files [3][]byte) (manifest catalogue.AppManifest, digests appDigests, compose []byte, _ error) {
	manifest, rel, err := catalogue.VerifyStoredRelease(files[0], files[1], files[2], cfg.CatalogueKeys, appID, version)
	if err != nil {
		reason, code := classifyCatalogueErr(err)
		s.recordAppRefusal(action, details{"app": appID, "version": version, "reason": reason})
		return manifest, digests, nil, refuse(code, reason, "the stored app release failed verification")
	}
	if err := checkManifestPolicy(manifest); err != nil {
		s.recordAppRefusal(action, details{"app": appID, "version": version, "reason": "policy"})
		return manifest, digests, nil, err
	}
	return manifest, appDigests{ManifestSHA256: rel.ManifestSHA256, ComposeSHA256: rel.ComposeSHA256}, files[2], nil
}

// startAnew helps after a power cut. Docker can then hold the port of a container that
// it never finished, and lets go only when the network of the app is gone. The data is
// in folders, so new containers lose nothing.
func (s *Server) startAnew(ctx context.Context, cfg AppConfig, appID string) error {
	down := func(ctx context.Context, dir, project, file string) error {
		return cfg.Runtime.Down(ctx, dir, project, file, false)
	}
	if err := s.composeApp(ctx, cfg, appID, down); err != nil {
		return err
	}
	return s.composeApp(ctx, cfg, appID, func(ctx context.Context, dir, project, file string) error {
		return cfg.Runtime.Up(ctx, dir, project, file, true)
	})
}

// startReady starts the containers and waits until the app answers. It loads nothing.
func (s *Server) startReady(ctx context.Context, cfg AppConfig, app readyApp) error {
	folder := filepath.Join(app.dir, appMetaDirName)
	up := func() error {
		ctx, cancel := context.WithTimeout(ctx, cfg.OpTimeout)
		defer cancel()
		return cfg.Runtime.Up(ctx, folder, apps.Project(app.meta.App), filepath.Join(folder, appResolvedName), true)
	}
	err := up()
	if err != nil && ctx.Err() == nil {
		slog.Warn("an app doesn't start, so its containers are made again", "app", app.meta.App, "error", err)
		err = s.startAnew(ctx, cfg, app.meta.App)
	}
	if err != nil {
		slog.Error("an app doesn't start", "app", app.meta.App, "error", err)
		return refuse(codes.FailedPrecondition, "CONTAINER_START_FAILED", "failed to start app containers")
	}
	healthCtx, cancel := context.WithTimeout(ctx, cfg.HealthTimeout)
	defer cancel()
	if err := cfg.Runtime.HealthCheck(healthCtx, app.port, app.manifest.HealthCheck.Path); err != nil {
		return refuse(codes.DeadlineExceeded, "HEALTH_CHECK_FAILED", "the app did not answer its health check in time")
	}
	return nil
}

// StartApp implements the contract.
func (s *Server) StartApp(ctx context.Context, req *hostdv1.StartAppRequest) (*hostdv1.StartAppResponse, error) {
	appID := req.GetAppId()
	cfg, last, err := s.acquireAnyApp(ctx, appID)
	if err != nil {
		return nil, err
	}
	s.endDeletion(appID) // the app is wanted again
	if last.Open() {
		return s.startStuck(ctx, cfg, last)
	}
	defer s.releaseAppOp(appID)

	app, err := s.makeReady(ctx, cfg, "start-app", appID, false)
	if err != nil {
		return nil, err
	}
	about := details{"app": appID, "version": app.meta.Version}
	startedAs, err := s.auditAppStart("start-app", about)
	if err != nil {
		return nil, err
	}
	err = s.startReady(ctx, cfg, app)
	if err == nil && !app.meta.EverFinished {
		app.meta.EverFinished = true
		err = writeAppMeta(app.dir, app.meta, cfg.SkipChown)
	}
	if err == nil {
		err = s.setDesiredAppState(appID, app.port, "running")
	}
	complete := s.auditAppEnd("start-app", startedAs, err == nil, about)
	if err != nil {
		return nil, mapDiskErr(err)
	}
	return &hostdv1.StartAppResponse{
		AppId:           appID,
		Version:         app.meta.Version,
		HostPort:        uint32(app.port),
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
	if r, err := s.appRestore(appID); req.GetDeleteData() && checkAppID(appID) == nil && (err != nil || r != nil) {
		return s.removeRestored(ctx, appID)
	}
	acquire := s.acquireAppOp
	if req.GetDeleteData() {
		acquire = func(ctx context.Context, appID string) (AppConfig, error) {
			cfg, _, err := s.acquireAnyApp(ctx, appID)
			return cfg, err
		}
	}
	cfg, err := acquire(ctx, appID)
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

	if err := takeDown(ctx, cfg, appID, req.GetDeleteData()); err != nil {
		s.auditAppEnd("remove-app", startedAs, false, about)
		return nil, err
	}

	if req.GetDeleteData() {
		err := s.mayDelete(appID) // the admin may have lost their rights since
		if err == nil {           // or an open update would bring the app back
			err = removeFile(s.updateFile(appID))
		}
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
	app, err := s.lookAtApp(ctx, cfg, appID, records[appID], cfg.Runtime.Ping(ctx) == nil)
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
	updates, err := s.updatedApps() // an update can have moved the folder away for a moment
	if err != nil {
		return nil, internal(err)
	}
	restored, err := s.restoredApps()
	if err != nil {
		return nil, internal(err)
	}
	ids := map[string]bool{}
	for _, name := range slices.Concat(updates, restored) {
		ids[name] = true
	}
	for _, folder := range folders {
		ids[folder.Name()] = true
	}
	dockerOK := cfg.Runtime.Ping(ctx) == nil
	out := &hostdv1.ListAppsResponse{}
	for _, appID := range slices.Sorted(maps.Keys(ids)) {
		if checkAppID(appID) != nil { // such as one that is just being made
			continue
		}
		app, err := s.lookAtApp(ctx, cfg, appID, records[appID], dockerOK)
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

func (s *Server) lookAtApp(ctx context.Context, cfg AppConfig, appID string, rec hostAppRecord, dockerOK bool) (*hostdv1.GetAppResponse, error) {
	out := &hostdv1.GetAppResponse{AppId: appID, DockerAvailable: dockerOK}
	if r, err := s.appRestore(appID); err != nil {
		return nil, err
	} else if r != nil {
		out.Version, out.HostPort, out.EverFinished = r.Version, uint32(r.Port), true
		out.State = hostdv1.AppState_APP_STATE_RESTORING
		return out, nil
	}
	last, err := s.lastUpdate(appID)
	if err != nil {
		return nil, err
	}
	busy := s.isBusy(appID)
	if last.Open() && !busy { // it may have begun or ended just now
		if last, err = s.lastUpdate(appID); err != nil {
			return nil, err
		}
		busy = s.isBusy(appID)
	}
	out.LastUpdate = describeUpdate(last)
	if last.Open() {
		out.Version, out.HostPort, out.EverFinished = last.From, uint32(rec.HostPort), true
		out.State = hostdv1.AppState_APP_STATE_UPDATE_STUCK
		if busy {
			out.State = hostdv1.AppState_APP_STATE_UPDATING
		}
		return out, nil
	}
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
	if _, ok := status.FromError(err); ok {
		return err // it has its reason already
	}
	if errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT) || errors.Is(err, platform.ErrNoSpace) {
		return refuse(codes.ResourceExhausted, "NO_SPACE", "not enough free disk space")
	}
	return internal(err)
}
