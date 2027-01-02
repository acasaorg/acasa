package hostd

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/acasaorg/acasa/internal/apps"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/platform"
)

const (
	packedDir   = "packed"    // tar files that wait for the backup
	appHoldsDir = "app-holds" // one file for each app that stopped only for a backup

	packTimeout = 2 * time.Hour
	packReserve = 256 << 20
)

// PackedApp is where acasa-hostd puts the tar file of an app. The backup takes it
// from there.
func PackedApp(dir, appID string) string { return filepath.Join(dir, packedDir, appID+".tar") }

func (s *Server) holdFile(appID string) string { return filepath.Join(s.dir, appHoldsDir, appID) }

// PackApp implements the contract.
func (s *Server) PackApp(ctx context.Context, req *hostdv1.PackAppRequest) (*hostdv1.PackAppResponse, error) {
	if !callerIsUs(ctx) {
		return nil, refuse(codes.PermissionDenied, "NOT_ROOT", "only root on the server may do this")
	}
	return s.packApp(ctx, req.GetAppId())
}

func (s *Server) packApp(ctx context.Context, appID string) (*hostdv1.PackAppResponse, error) {
	cfg, err := s.reserve(ctx, appID, false) // also on a server without an owner
	if err != nil {
		return nil, err
	}
	begun := false
	defer func() {
		if !begun {
			s.releaseAppOp(appID)
		}
	}()
	if err := notRestoring(s.appRestore(appID)); err != nil {
		return nil, err
	}
	if last, err := s.lastUpdate(appID); err != nil {
		return nil, refuse(codes.FailedPrecondition, "APP_DATA_DAMAGED", "the record of the last update cannot be read")
	} else if last.Open() {
		return nil, refuse(codes.FailedPrecondition, "UPDATE_STUCK", "an update of this app could not go back yet")
	}
	dir := filepath.Join(cfg.AppsDir, appID)
	meta, exists, err := readAppMeta(dir)
	switch {
	case err != nil:
		return nil, refuse(codes.FailedPrecondition, "APP_DATA_DAMAGED", "the stored app metadata cannot be read")
	case !exists:
		return nil, refuse(codes.NotFound, "APP_NOT_INSTALLED", "this app is not installed")
	case !meta.EverFinished:
		return nil, refuse(codes.FailedPrecondition, "APP_UNFINISHED", "the installation of this app never finished")
	}
	if err := cfg.Runtime.Ping(ctx); err != nil { // nobody knows whether the app runs
		return nil, refuse(codes.Unavailable, "DOCKER_UNAVAILABLE", "Docker is not running or unreachable")
	}
	containers, err := cfg.Runtime.Containers(ctx, apps.Project(appID))
	if err != nil {
		return nil, refuse(codes.Unavailable, "DOCKER_UNAVAILABLE", "Docker is not running or unreachable")
	}
	size, err := copyable(ctx, dir)
	if err != nil {
		return nil, err
	}
	if free, err := cfg.FreeSpace(s.dir); err != nil {
		return nil, internal(err)
	} else if free < size+size/8+packReserve {
		return nil, refuse(codes.ResourceExhausted, "NO_SPACE", "not enough free disk space to pack this app")
	}
	_, records, err := s.appRecords()
	if err != nil {
		return nil, err
	}
	runs := slices.ContainsFunc(containers, mayRun)
	out := &hostdv1.PackAppResponse{Version: meta.Version, HostPort: uint32(records[appID].HostPort), State: hostdv1.AppState_APP_STATE_STOPPED}
	switch {
	case runs || records[appID].DesiredState == "running": // also when it didn't start again after the last backup
		out.State = hostdv1.AppState_APP_STATE_RUNNING
	case records[appID].DesiredState == "removed":
		out.State = hostdv1.AppState_APP_STATE_REMOVED
	}
	begun = true
	ended := make(chan error, 1)
	go func() { // the app runs again also when the command is killed
		defer s.releaseAppOp(appID)
		ended <- s.packNow(context.WithoutCancel(ctx), cfg, appID, runs)
	}()
	select {
	case err := <-ended:
		if err != nil {
			return nil, mapDiskErr(err)
		}
		return out, nil
	case <-ctx.Done():
		return nil, statusFromContext(ctx.Err())
	}
}

// mayRun also counts a container that Docker starts again and again.
func mayRun(c apps.ContainerStatus) bool {
	return !slices.Contains([]string{"exited", "created", "dead"}, c.State)
}

// packNow packs an app, which stops for that time when it runs.
func (s *Server) packNow(ctx context.Context, cfg AppConfig, appID string, runs bool) error {
	for _, name := range []string{packedDir, appHoldsDir} {
		if err := makeDirOwned(filepath.Join(s.dir, name), 0o700, cfg.SkipChown); err != nil {
			return err
		}
	}
	to := PackedApp(s.dir, appID)
	part := to + partSuffix
	for _, old := range []string{to, part} {
		if err := removeFile(old); err != nil {
			return err
		}
	}
	var err error
	if runs {
		if err := writeRootFile(s.holdFile(appID), nil, 0o600, cfg.SkipChown); err != nil {
			return errors.Join(err, removeFile(s.holdFile(appID)))
		}
		err = s.composeApp(ctx, cfg, appID, cfg.Runtime.Stop)
		if err != nil {
			err = refuse(codes.FailedPrecondition, "CONTAINER_STOP_FAILED", "failed to stop app containers")
		}
	}
	if err == nil {
		err = s.packStopped(ctx, cfg, appID, part)
	}
	if runs {
		err = errors.Join(err, s.endHold(ctx, cfg, appID))
	}
	if err != nil {
		return errors.Join(err, removeFile(part))
	}
	// The name says that the app stood still until the end.
	if err := os.Rename(part, to); err != nil { //nolint:forbidigo // removed above, and only root can write there
		return err
	}
	return syncFolder(filepath.Dir(to))
}

func (s *Server) packStopped(ctx context.Context, cfg AppConfig, appID, part string) error {
	ctx, cancel := context.WithTimeout(ctx, packTimeout)
	defer cancel()
	// Something could have come until the app stopped. A restore refuses it.
	dir := filepath.Join(cfg.AppsDir, appID)
	if _, err := copyable(ctx, dir); err != nil {
		return err
	}
	if err := platform.PackFolder(ctx, dir, part); err != nil {
		if errors.Is(err, platform.ErrNoSpace) {
			return err
		}
		slog.Error("an app can't be packed", "app", appID, "error", err)
		return refuse(codes.Internal, "PACK_FAILED", "the files of the app could not be packed")
	}
	return nil
}

func (s *Server) composeApp(ctx context.Context, cfg AppConfig, appID string, do func(ctx context.Context, dir, project, file string) error) error {
	ctx, cancel := context.WithTimeout(ctx, cfg.OpTimeout)
	defer cancel()
	folder := filepath.Join(cfg.AppsDir, appID, appMetaDirName)
	return do(ctx, folder, apps.Project(appID), filepath.Join(folder, appResolvedName))
}

// endHold starts the containers that ran before, and tries again until they run or
// nobody can hope any more. It checks nothing anew: what ran until the backup runs
// after it. An app that doesn't come back keeps its hold, so the next start of
// acasa-hostd tries again.
func (s *Server) endHold(ctx context.Context, cfg AppConfig, appID string) error {
	wait, first := time.Second, time.Now()
	for began := first; ; wait = min(2*wait, longestWait) {
		err := s.composeApp(ctx, cfg, appID, cfg.Runtime.Start)
		if err != nil && cfg.Runtime.Ping(ctx) == nil {
			slog.Warn("an app doesn't start after its backup, so its containers are made again", "app", appID, "error", err)
			err = s.startAnew(ctx, cfg, appID)
		}
		if err == nil {
			var containers []apps.ContainerStatus
			if containers, err = cfg.Runtime.Containers(ctx, apps.Project(appID)); err == nil && !slices.ContainsFunc(containers, mayRun) {
				err = errors.New("no container runs")
			}
		}
		if err == nil {
			return removeFile(s.holdFile(appID))
		}
		slog.Warn("an app doesn't start after its backup yet", "app", appID, "error", err)
		if time.Since(began) >= s.giveUp {
			return refuse(codes.FailedPrecondition, "CONTAINER_START_FAILED", "the app did not start again after its backup")
		}
		pause(ctx, min(wait, s.giveUp))
		if cfg.Runtime.Ping(ctx) != nil && time.Since(first) < dockerWaits*s.giveUp {
			began = time.Now() // Docker may start much later than the server
		}
	}
}

// reserveHeldApps does for a backup what reserveOpenUpdates does for an update. The
// lock must be held.
func (s *Server) reserveHeldApps() {
	entries, err := os.ReadDir(filepath.Join(s.dir, appHoldsDir))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Error("nobody knows which apps stopped for a backup", "error", err)
		}
		return
	}
	for _, e := range entries {
		if id := e.Name(); checkAppID(id) == nil && !s.appBusy[id] {
			s.appBusy[id] = true
			s.heldApps = append(s.heldApps, id)
		}
	}
}

func (s *Server) finishHolds() {
	s.mu.Lock()
	cfg, held := s.appCfg, s.heldApps
	s.heldApps = nil
	s.mu.Unlock()
	for _, id := range held {
		go func() {
			defer s.releaseAppOp(id)
			if err := s.endHold(context.Background(), cfg, id); err != nil {
				slog.Error("an app that stopped for a backup doesn't start", "app", id, "error", err)
			}
		}()
	}
}
