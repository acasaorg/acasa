package hostd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"
	"google.golang.org/grpc/codes"

	"github.com/acasaorg/acasa/internal/apps"
	"github.com/acasaorg/acasa/internal/catalogue"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/platform"
	"github.com/acasaorg/acasa/internal/release"
)

const (
	appRestoresDir   = "app-restores"
	appRestorePrefix = ".acasa-restore-" // an app out of a backup, before it is the app

	restoresEvery   = 2 * time.Second // while the command restores acasa itself
	longestTry      = 5 * time.Minute // between two tries to get the images
	maxAppMetaSize  = 64 << 10
	maxBlockedInReq = 1000
)

// RestoredApp is the folder into which the command unpacks an app of a backup.
func RestoredApp(appsDir, appID string) string { return filepath.Join(appsDir, appRestorePrefix+appID) }

// RestoreRecord is the file that says that acasa-hostd takes care of such a folder.
func RestoreRecord(dir, folder string) string {
	return filepath.Join(dir, appRestoresDir, strings.TrimPrefix(filepath.Base(folder), appRestorePrefix)+".json")
}

// appRestore is the record of an app that comes back out of a backup. While it is
// there, nothing else happens to the app, except that an admin may delete it.
type appRestore struct {
	App     string `json:"app"`
	Version string `json:"version"`
	Port    uint16 `json:"port"`
	State   string `json:"state"`   // what it was: running, stopped or removed
	Restore string `json:"restore"` // the ID of the restore of acasa's own data
	Ready   bool   `json:"ready"`   // that restore worked, so there is no way back
}

func (s *Server) restoreFile(appID string) string {
	return filepath.Join(s.dir, appRestoresDir, appID+".json")
}

// appRestore returns nil when the app doesn't come back out of a backup.
func (s *Server) appRestore(appID string) (*appRestore, error) {
	var r appRestore
	err := readJSON(s.restoreFile(appID), &r)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err == nil && (r.App != appID || r.Version == "") {
		err = errors.New("the record of a restored app is damaged")
	}
	return &r, err
}

func (s *Server) saveRestore(r appRestore, skipChown bool) error {
	if err := makeDirOwned(filepath.Join(s.dir, appRestoresDir), 0o700, skipChown); err != nil {
		return err
	}
	text, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return writeRootFile(s.restoreFile(r.App), text, 0o600, skipChown)
}

func (s *Server) restoredApps() (ids []string, _ error) { return restoredIn(s.dir) }

// RestoreUnseen says whether acasa-hostd hasn't looked yet how the last restore ended.
// Another one must wait, or its result replaces the one that the apps wait for.
func RestoreUnseen(dir string) (bool, error) {
	ids, err := restoredIn(dir)
	for _, id := range ids {
		r, readErr := (&Server{dir: dir}).appRestore(id)
		if readErr != nil {
			return true, readErr
		}
		if r != nil && !r.Ready {
			return true, nil
		}
	}
	return false, err
}

func restoredIn(dir string) (ids []string, _ error) {
	entries, err := os.ReadDir(filepath.Join(dir, appRestoresDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".json"); ok && checkAppID(id) == nil {
			ids = append(ids, id)
		}
	}
	return ids, err
}

func notRestoring(r *appRestore, err error) error {
	if err != nil {
		return refuse(codes.FailedPrecondition, "APP_DATA_DAMAGED", "the record of the restored app cannot be read")
	}
	if r != nil {
		return refuse(codes.FailedPrecondition, "APP_RESTORING", "this app is still coming back from a backup")
	}
	return nil
}

// ExpectApp implements the contract.
func (s *Server) ExpectApp(ctx context.Context, req *hostdv1.ExpectAppRequest) (*hostdv1.ExpectAppResponse, error) {
	if !callerIsUs(ctx) {
		return nil, refuse(codes.PermissionDenied, "NOT_ROOT", "only root on the server may do this")
	}
	return s.expectApp(ctx, req)
}

func (s *Server) expectApp(ctx context.Context, req *hostdv1.ExpectAppRequest) (*hostdv1.ExpectAppResponse, error) {
	appID := req.GetAppId()
	cfg, err := s.reserve(ctx, appID, false)
	if err != nil {
		return nil, err
	}
	defer s.releaseAppOp(appID)
	if err := notRestoring(s.appRestore(appID)); err != nil {
		return nil, err
	}
	state, ok := map[hostdv1.AppState]string{
		hostdv1.AppState_APP_STATE_RUNNING: "running",
		hostdv1.AppState_APP_STATE_STOPPED: "stopped",
		hostdv1.AppState_APP_STATE_REMOVED: "removed",
	}[req.GetState()]
	if !ok || req.GetRestoreId() == "" || len(req.GetRestoreId()) > 64 || req.GetHostPort() > 65535 || len(req.GetBlockedVersions()) > maxBlockedInReq {
		return nil, refuse(codes.InvalidArgument, "BAD_REQUEST", "this is not how an app comes out of a backup")
	}
	if _, err := os.Lstat(filepath.Join(cfg.AppsDir, appID)); !errors.Is(err, fs.ErrNotExist) {
		return nil, refuse(codes.AlreadyExists, "APP_EXISTS", "this server has the app already")
	}
	if u, err := s.lastUpdate(appID); err != nil || u.Open() {
		return nil, refuse(codes.AlreadyExists, "APP_EXISTS", "this server has the app already")
	}
	if err := s.trustRestored(ctx, cfg, appID, req.GetVersion()); err != nil {
		return nil, err
	}
	if err := s.learnBlocked(appID, req.GetBlockedVersions()); err != nil {
		return nil, mapDiskErr(err)
	}
	r := appRestore{App: appID, Version: req.GetVersion(), Port: uint16(req.GetHostPort()), State: state, Restore: req.GetRestoreId()} //nolint:gosec // checked above
	if err := s.saveRestore(r, cfg.SkipChown); err != nil {
		return nil, mapDiskErr(err)
	}
	s.wakeRestores()
	return &hostdv1.ExpectAppResponse{}, nil
}

func (s *Server) learnBlocked(appID string, versions []string) error {
	if len(versions) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	seen, err := s.loadCatalogueSeenLocked()
	if err != nil {
		return err
	}
	more := map[string]string{}
	for _, v := range versions {
		if len(v) <= 64 {
			more[catalogue.CanonicalVersion(v)] = "blocked before the backup"
		}
	}
	// What this server knows itself counts more.
	seen.Blocked = catalogue.MergeBlocked(map[string]map[string]string{appID: more}, seen.Blocked)
	return s.saveCatalogueSeenLocked(seen)
}

// trustRestored makes an app folder out of what the command has unpacked. Whoever has
// the recovery key can write a backup. So only folders with data stay, and in .acasa
// nothing but what is checked here.
func (s *Server) trustRestored(ctx context.Context, cfg AppConfig, appID, version string) error {
	bad := func(why string) error {
		s.recordAppRefusal("restore-app", details{"app": appID, "reason": "APP_DATA_DAMAGED"})
		return refuse(codes.FailedPrecondition, "APP_DATA_DAMAGED", why)
	}
	dir := RestoredApp(cfg.AppsDir, appID)
	if !isFolder(dir) || !isFolder(filepath.Join(dir, appMetaDirName)) {
		return bad("the app has no folder of acasa")
	}
	if _, err := copyable(ctx, dir); err != nil {
		return err
	}
	raw, err := readPlain(filepath.Join(dir, appMetaDirName, appMetaFileName), maxAppMetaSize)
	if err != nil {
		return bad("app.json is not as acasa writes it")
	}
	var meta appMeta
	if err := json.Unmarshal(raw, &meta); err != nil || meta.Format != 1 || meta.App != appID || meta.Version != version || !meta.EverFinished {
		return bad("app.json belongs to something else")
	}
	if !platformSafeVersion(version) {
		return bad("the version is not a name of a folder")
	}
	if len(meta.Secrets) > 0 { // no app has any yet, see checkManifestPolicy
		return bad("app.json has secrets that no app can have")
	}
	files := releaseFolder(dir, version)
	if !isFolder(filepath.Dir(files)) || !isFolder(files) {
		return bad("the files of the version are missing")
	}
	var texts [2][]byte
	for i, f := range []struct {
		name string
		max  int64
	}{{"manifest.json", maxManifestReqSize}, {"compose.yaml", maxComposeReqSize}} {
		if texts[i], err = readPlain(filepath.Join(files, f.name), f.max); err != nil {
			return bad(f.name + " is not as acasa writes it")
		}
	}
	digests, err := s.checksumsOf(ctx, cfg, "restore-app", appID, version)
	if withoutList(err) {
		// The data comes back, and the app waits: makeReady needs the list again.
		slog.Warn("nobody knows yet whether the files of a restored app are right", "app", appID, "error", err)
		digests, err = checksumsIn(texts), nil
	}
	if err != nil {
		return err
	}
	manifest, err := s.checkFiles("restore-app", appID, version, digests, texts)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return internal(err)
	}
	for _, e := range entries {
		if e.Name() == appMetaDirName {
			continue
		}
		if slices.Contains(manifest.Data, e.Name()) {
			if !e.IsDir() {
				return bad("the data of the app is no folder")
			}
			continue
		}
		// An update leaves the folders of the version before. Nothing uses them, but
		// they may have data that somebody wants.
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			continue
		}
		slog.Warn("something in the folder of a restored app isn't part of it, and is left out", "app", appID)
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return internal(err)
		}
	}

	// Made anew, so that nothing in it has rights or a content that nobody has checked.
	err = errors.Join(os.RemoveAll(filepath.Join(dir, appMetaDirName)), makeDirOwned(dir, 0o700, cfg.SkipChown))
	if err == nil {
		err = makeDirOwned(filepath.Join(dir, appMetaDirName), 0o700, cfg.SkipChown)
	}
	if err == nil {
		err = storeRelease(dir, version, texts[0], texts[1], cfg.SkipChown)
	}
	for _, name := range manifest.Data {
		if _, statErr := os.Lstat(filepath.Join(dir, name)); err == nil && errors.Is(statErr, fs.ErrNotExist) {
			err = makeDirOwned(filepath.Join(dir, name), 0o755, cfg.SkipChown)
		}
	}
	if err == nil {
		err = writeAppMeta(dir, appMeta{Format: 1, App: appID, Version: version, Secrets: map[string]string{}, EverFinished: true, Digests: digests}, cfg.SkipChown)
	}
	if err == nil {
		err = platform.SyncDisk(dir)
	}
	if err != nil {
		return mapDiskErr(err)
	}
	return nil
}

func platformSafeVersion(v string) bool {
	return v != "" && len(v) <= 64 && filepath.Base(v) == v && filepath.IsLocal(v) && v != "."
}

func isFolder(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

// readPlain reads a small file, and nothing that only looks like one.
func readPlain(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0) //nolint:gosec // every folder above it is checked
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("%s is no small file", filepath.Base(path))
	}
	return io.ReadAll(io.LimitReader(f, limit))
}

func (s *Server) wakeRestores() {
	select {
	case s.restores <- struct{}{}:
	default: // it looks anyway
	}
}

// FinishRestores brings the apps of a restore back, once acasa itself works with the
// restored data. It needs nobody for that, because the power can go at any time, and
// Docker may be installed only days later.
func (s *Server) FinishRestores(ctx context.Context) {
	tries := map[string]time.Time{} // when to try again
	waits := map[string]time.Duration{}
	for {
		ids, err := s.restoredApps()
		if err != nil {
			slog.Error("nobody knows which apps come back from a backup", "error", err)
		}
		// All of them before the first one is loaded, which can take long.
		for _, id := range ids {
			if err := s.decideRestore(ctx, id); err != nil {
				slog.Warn("nobody knows yet whether an app comes back from a backup", "app", id, "error", err)
			}
		}
		for _, id := range ids {
			if time.Now().Before(tries[id]) {
				continue
			}
			if err := s.finishRestore(ctx, id); err != nil {
				waits[id] = min(max(2*waits[id], restoresEvery), longestTry)
				tries[id] = time.Now().Add(waits[id])
				slog.Warn("an app doesn't come back from a backup yet", "app", id, "next_try", waits[id].String(), "error", err)
			}
		}
		var again <-chan time.Time
		if len(ids) > 0 {
			again = time.After(restoresEvery)
		}
		select {
		case <-ctx.Done():
			return
		case <-again:
		case <-s.restores:
		}
	}
}

// decideRestore looks whether the restore of acasa itself has worked. It needs that
// only once: what happens to acasa later changes nothing for the app.
func (s *Server) decideRestore(ctx context.Context, appID string) error {
	r, err := s.appRestore(appID)
	if err != nil || r == nil || r.Ready {
		return err
	}
	cfg, err := s.reserve(ctx, appID, false)
	if err != nil {
		if s.canWait(appID) {
			return nil // the restore of acasa itself, or an admin who deletes the app
		}
		return err
	}
	defer s.releaseAppOp(appID)
	if r, err = s.appRestore(appID); err != nil || r == nil {
		return err
	}
	// The command holds the lock until acasa works with the restored data, or has the
	// one from before. This looks at the lock first: after that, the result is there.
	if held, err := release.Locked(s.installLock); err != nil || held {
		return err
	}
	s.mu.Lock()
	open := s.isInstalling() // or the command was killed just now, and the updater goes on
	s.mu.Unlock()
	if open {
		return nil
	}
	last, err := release.LastRestore(s.updater)
	if err != nil {
		return err
	}
	if last == nil || last.ID != r.Restore || !last.Worked {
		slog.Info("an app doesn't come back, because the restore didn't happen", "app", appID)
		return s.forgetRestore(cfg, appID)
	}
	r.Ready = true
	return s.saveRestore(*r, cfg.SkipChown)
}

// finishRestore does the next thing for one app. Without an error, there is nothing
// left to do, or it has to wait.
func (s *Server) finishRestore(ctx context.Context, appID string) error {
	if err := s.decideRestore(ctx, appID); err != nil {
		return err
	}
	cfg, err := s.reserve(ctx, appID, false)
	if err != nil {
		if s.canWait(appID) {
			return nil
		}
		return err
	}
	defer s.releaseAppOp(appID)
	r, err := s.appRestore(appID)
	if err != nil || r == nil || !r.Ready {
		return err
	}
	return s.adoptApp(ctx, cfg, *r)
}

// forgetRestore deletes an app that never was one. Its record goes last.
func (s *Server) forgetRestore(cfg AppConfig, appID string) error {
	if err := os.RemoveAll(RestoredApp(cfg.AppsDir, appID)); err != nil {
		return err
	}
	return removeFile(s.restoreFile(appID))
}

func (s *Server) adoptApp(ctx context.Context, cfg AppConfig, r appRestore) error {
	err := unix.Renameat2(unix.AT_FDCWD, RestoredApp(cfg.AppsDir, r.App), unix.AT_FDCWD, filepath.Join(cfg.AppsDir, r.App), unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.ENOENT) && isFolder(filepath.Join(cfg.AppsDir, r.App)) {
		err = nil // it has its name from an earlier try
	} else if errors.Is(err, unix.ENOENT) {
		// The power went while an admin deleted it.
		return errors.Join(s.deleteHostAppRecord(r.App), removeFile(s.restoreFile(r.App)))
	}
	if err == nil {
		err = syncFolder(cfg.AppsDir)
	}
	if err != nil {
		return err
	}
	port, err := s.portFor(r.App, r.Port)
	if err != nil {
		return err
	}
	if err := s.setDesiredAppState(r.App, port, r.State); err != nil {
		return err
	}
	reason := ""
	if r.State != "removed" { // such an app gets its images when somebody wants it back
		if err := s.fetchRestored(ctx, cfg, r); err != nil {
			if again := reasonOf(err); slices.Contains([]string{"DOCKER_UNAVAILABLE", "IMAGE_PULL_FAILED", "NO_SPACE", "FAILED", "CANCELED", ""}, again) || withoutList(err) {
				return err
			}
			// Trying again changes nothing. The app is here with its data, and the store
			// says why it doesn't start.
			reason = reasonOf(err)
			slog.Error("an app is back from a backup, but doesn't start", "app", r.App, "error", err)
		}
	}
	about := details{"app": r.App, "version": r.Version}
	if reason != "" {
		about["reason"] = reason
	}
	if err := removeFile(s.restoreFile(r.App)); err != nil {
		return err
	}
	s.auditAppEnd("restore-app", 0, reason == "", about)
	return nil
}

// portFor gives an app the port that it had, or another one when something uses it.
func (s *Server) portFor(appID string, old uint16) (uint16, error) {
	s.mu.Lock()
	listening := s.appCfg.Listening
	s.mu.Unlock()
	if slices.Contains(listening(), old) {
		old = 0
	}
	return s.reserveHostPort(appID, old)
}

// fetchRestored loads the images, which aren't in a backup, and starts what ran.
func (s *Server) fetchRestored(ctx context.Context, cfg AppConfig, r appRestore) error {
	app, err := s.makeReady(ctx, cfg, "restore-app", r.App, false)
	if err != nil {
		return err
	}
	folder := filepath.Join(app.dir, appMetaDirName)
	pulling, stop := context.WithTimeout(ctx, cfg.PullTimeout)
	defer stop()
	if err := cfg.Runtime.Pull(pulling, folder, apps.Project(r.App), filepath.Join(folder, appResolvedName)); err != nil {
		if errors.Is(err, platform.ErrNoSpace) {
			return refuse(codes.ResourceExhausted, "NO_SPACE", "not enough free disk space for the image of the app")
		}
		return refuse(codes.FailedPrecondition, "IMAGE_PULL_FAILED", "the image of the app could not be loaded")
	}
	if r.State != "running" {
		return nil
	}
	return s.startReady(ctx, cfg, app)
}

// removeRestored implements RemoveApp for such an app.
func (s *Server) removeRestored(ctx context.Context, appID string) (*hostdv1.RemoveAppResponse, error) {
	cfg, err := s.reserveApp(ctx, appID)
	if err != nil {
		return nil, err
	}
	defer s.releaseAppOp(appID)
	if err := s.mayDelete(appID); err != nil {
		return nil, err
	}
	about := details{"app": appID, "delete_data": "true"}
	startedAs, err := s.auditAppStart("remove-app", about)
	if err != nil {
		return nil, err
	}
	err = s.deleteRestored(ctx, cfg, appID)
	complete := s.auditAppEnd("remove-app", startedAs, err == nil, about)
	if err != nil {
		return nil, mapDiskErr(err)
	}
	s.endDeletion(appID)
	return &hostdv1.RemoveAppResponse{AuditIncomplete: !complete}, nil
}

// deleteRestored is for an admin who doesn't want to wait for an app any more. It
// needs no Docker, because such an app never started here.
func (s *Server) deleteRestored(ctx context.Context, cfg AppConfig, appID string) error {
	if isFolder(filepath.Join(cfg.AppsDir, appID)) && cfg.Runtime.Ping(ctx) == nil {
		if err := takeDown(ctx, cfg, appID, true); err != nil {
			return err
		}
	}
	err := os.RemoveAll(RestoredApp(cfg.AppsDir, appID))
	if err == nil && isFolder(filepath.Join(cfg.AppsDir, appID)) {
		err = setAppAside(cfg.AppsDir, appID)
	}
	if err == nil {
		err = removeFile(s.restoreFile(appID))
	}
	if err != nil {
		return mapDiskErr(err)
	}
	return errors.Join(s.sweepApp(ctx, cfg, appID), s.deleteHostAppRecord(appID))
}
