package hostd

import (
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/mod/semver"
	"golang.org/x/sys/unix"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/acasaorg/acasa/internal/apps"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/platform"
	"github.com/acasaorg/acasa/internal/updates/appupdate"
)

const (
	appUpdatesDir = "app-updates" // not in the state folder, which an older acasa gets back

	keepCopies  = 7 * 24 * time.Hour
	sweepEvery  = 6 * time.Hour
	copyTimeout = time.Hour
	backTimeout = 24 * time.Hour   // nothing gets better by stopping that
	giveUpAfter = 10 * time.Minute // on an old version that doesn't start either
	dockerWaits = 3                // times as long, for Docker to start
	longestWait = 30 * time.Second

	fullDisk uint64 = 16 << 20 // with less, an app can fail without saying why
)

func (s *Server) updateFile(appID string) string {
	return filepath.Join(s.dir, appUpdatesDir, appID+".json")
}

// lastUpdate returns the journal of the last update, which can be open. Without one,
// it has no step.
func (s *Server) lastUpdate(appID string) (appupdate.Update, error) {
	var u appupdate.Update
	err := readJSON(s.updateFile(appID), &u)
	if errors.Is(err, fs.ErrNotExist) {
		return appupdate.Update{}, nil
	}
	if err == nil && (u.App != appID || u.ID == "" || u.Step == "") {
		err = errors.New("the record of an update is damaged")
	}
	return u, err
}

// updatedApps returns the apps that have a journal.
func (s *Server) updatedApps() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, appUpdatesDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var ids []string
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".json"); ok && checkAppID(id) == nil {
			ids = append(ids, id)
		}
	}
	return ids, err
}

func (s *Server) isBusy(appID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.appBusy[appID]
}

func describeUpdate(u appupdate.Update) *hostdv1.AppUpdate {
	if u.Step == "" {
		return nil
	}
	out := &hostdv1.AppUpdate{Id: u.ID, FromVersion: u.From, ToVersion: u.To}
	if !u.Open() {
		out.Reason, out.EndedAt = u.Reason, timestamppb.New(u.Ended)
		out.Result = map[appupdate.Result]hostdv1.AppUpdateResult{
			appupdate.Updated:  hostdv1.AppUpdateResult_APP_UPDATE_RESULT_UPDATED,
			appupdate.Kept:     hostdv1.AppUpdateResult_APP_UPDATE_RESULT_KEPT,
			appupdate.Returned: hostdv1.AppUpdateResult_APP_UPDATE_RESULT_RETURNED,
		}[u.Result]
	}
	return out
}

// copies is the last update of an app, which says what else is still needed.
type copies appupdate.Update

func (c copies) keeps(folder string, now time.Time) bool {
	u := appupdate.Update(c)
	if u.Result == appupdate.Kept {
		u.ID = u.Previous
	}
	if u.Step == "" || u.ID == "" || !now.Before(u.Ended.Add(keepCopies)) {
		return false
	}
	return folder == nameFor(appBackPrefix, u) || folder == nameFor(appFailedPrefix, u)
}

func nameFor(prefix string, u appupdate.Update) string { return prefix + u.App + "-" + u.ID }

// PrepareAppUpdate implements the contract.
func (s *Server) PrepareAppUpdate(ctx context.Context, req *hostdv1.PrepareAppUpdateRequest) (*hostdv1.PrepareAppUpdateResponse, error) {
	const action = "update-app"
	appID, version := req.GetAppId(), req.GetVersion()
	cfg, err := s.acquireAppOp(ctx, appID)
	if err != nil {
		return nil, err
	}
	defer s.releaseAppOp(appID)
	wanted, err := s.verifyRelease(ctx, cfg, action, req)
	if err != nil {
		return nil, err
	}
	if !wanted.newest {
		return nil, errNotNewest()
	}
	manifest := wanted.manifest
	from, err := s.mayUpdate(ctx, cfg, appID, version)
	if err != nil {
		return nil, err
	}
	old, _, _, err := s.storedRelease(ctx, cfg, action, appID, from)
	if err != nil {
		return nil, err
	}
	if len(old.Ports) > 0 || len(manifest.Ports) > 0 {
		return nil, refuse(codes.FailedPrecondition, "APP_HAS_PORTS", "people could reach this app during its check, without the gateway")
	}
	if err := checkInstallSpace(ctx, cfg); err != nil {
		return nil, err
	}
	dir := filepath.Join(cfg.AppsDir, appID)
	size, err := copyable(ctx, dir)
	if err != nil {
		return nil, err
	}
	if err := spaceForCopies(cfg, dir, size); err != nil {
		return nil, err
	}

	port, otherPorts, err := s.ensureHostPort(appID)
	if err != nil {
		return nil, err
	}
	resolved, err := apps.Check(ctx, req.GetComposeYaml(), s.buildAppSpec(manifest, dir, port, otherPorts, true))
	if err != nil {
		return nil, s.handleCheckRefusal(action, appID, version, err)
	}
	if err := storeRelease(dir, version, req.GetManifestJson(), req.GetComposeYaml(), cfg.SkipChown); err != nil {
		return nil, mapDiskErr(err)
	}
	folder := releaseFolder(dir, version)
	file := filepath.Join(folder, appResolvedName)
	if err := writeRootFile(file, resolved, 0o600, cfg.SkipChown); err != nil {
		return nil, mapDiskErr(err)
	}
	pullCtx, cancel := context.WithTimeout(ctx, cfg.PullTimeout)
	defer cancel()
	if err := cfg.Runtime.Pull(pullCtx, folder, apps.Project(appID), file); err != nil {
		if errors.Is(err, platform.ErrNoSpace) {
			return nil, mapDiskErr(err)
		}
		return nil, refuse(codes.FailedPrecondition, "IMAGE_PULL_FAILED", "failed to pull the app image")
	}
	if err := spaceForCopies(cfg, dir, size); err != nil { // the image may be on the same disk
		return nil, err
	}
	return &hostdv1.PrepareAppUpdateResponse{}, nil
}

func spaceForCopies(cfg AppConfig, dir string, size uint64) error {
	if cfg.SharesBlocks(dir) {
		return nil
	}
	free, err := cfg.FreeSpace(cfg.AppsDir)
	if err != nil {
		return internal(err)
	}
	if free < 2*size+minAppsFreeBytes {
		return refuse(codes.ResourceExhausted, "NO_SPACE", "not enough free disk space for a copy of the app and a way back")
	}
	return nil
}

// mayUpdate returns the version that an app has now.
func (s *Server) mayUpdate(ctx context.Context, cfg AppConfig, appID, version string) (string, error) {
	if err := cfg.Runtime.Ping(ctx); err != nil {
		return "", refuse(codes.Unavailable, "DOCKER_UNAVAILABLE", "Docker is not running or unreachable")
	}
	meta, exists, err := readAppMeta(filepath.Join(cfg.AppsDir, appID))
	if err != nil {
		return "", refuse(codes.FailedPrecondition, "APP_DATA_DAMAGED", "the stored app metadata cannot be read")
	}
	if !exists {
		return "", refuse(codes.NotFound, "APP_NOT_INSTALLED", "this app is not installed")
	}
	if semver.Compare("v"+version, "v"+meta.Version) <= 0 {
		return "", refuse(codes.FailedPrecondition, "NOT_NEWER", "this app has that version or a newer one")
	}
	containers, err := cfg.Runtime.Containers(ctx, apps.Project(appID))
	if err != nil {
		return "", refuse(codes.Unavailable, "DOCKER_UNAVAILABLE", "Docker is not running or unreachable")
	}
	if !meta.EverFinished || !anyRuns(containers) {
		return "", refuse(codes.FailedPrecondition, "APP_NOT_RUNNING", "only a running app shows whether its update works")
	}
	return meta.Version, nil
}

// copyable returns how much space a copy takes. The unit of acasa-hostd may not make
// some kinds of files, and an app must not find that out from a copy without them.
func copyable(ctx context.Context, dir string) (size uint64, _ error) {
	seen := map[uint64]bool{} // files with several names
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err = errors.Join(err, ctx.Err()); err != nil {
			if errors.Is(err, fs.ErrNotExist) && path != dir {
				return nil // the app runs, and has just deleted it
			}
			return err
		}
		info, err := e.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		special := info.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeDevice|fs.ModeCharDevice) != 0
		if info.Mode().IsRegular() && !special {
			n, err := unix.Lgetxattr(path, "security.capability", nil)
			special = err == nil && n > 0
		}
		if special {
			return refuse(codes.FailedPrecondition, "APP_DATA_NOT_COPYABLE", "the app keeps a file with special rights, which acasa can't copy")
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && !seen[st.Ino] {
			seen[st.Ino] = st.Nlink > 1 && !e.IsDir()
			size += uint64(st.Blocks) * 512 //nolint:gosec // never negative
		}
		return nil
	})
	if err != nil {
		return 0, mapDiskErr(err)
	}
	return size, nil
}

// UpdateApp implements the contract.
func (s *Server) UpdateApp(ctx context.Context, req *hostdv1.UpdateAppRequest) (*hostdv1.UpdateAppResponse, error) {
	appID, version := req.GetAppId(), req.GetVersion()
	cfg, err := s.acquireAppOp(ctx, appID)
	if err != nil {
		return nil, err
	}
	begun := false
	defer func() {
		if !begun {
			s.releaseAppOp(appID)
		}
	}()
	s.endDeletion(appID) // the app is wanted
	if !semver.IsValid("v" + version) {
		return nil, refuse(codes.InvalidArgument, "BAD_VERSION", "this is not a valid app version")
	}
	from, err := s.mayUpdate(ctx, cfg, appID, version)
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(filepath.Join(releaseFolder(filepath.Join(cfg.AppsDir, appID), version), appResolvedName)); err != nil {
		return nil, refuse(codes.FailedPrecondition, "NOT_PREPARED", "this version was not prepared")
	}
	if err := makeDirOwned(filepath.Join(s.dir, appUpdatesDir), 0o700, cfg.SkipChown); err != nil {
		return nil, mapDiskErr(err)
	}
	about := details{"app": appID, "from": from, "version": version}
	startedAs, err := s.auditAppStart("update-app", about)
	if err != nil {
		return nil, err
	}
	last, err := s.lastUpdate(appID)
	if err != nil {
		return nil, internal(err)
	}
	u := appupdate.Update{ID: strings.ToLower(rand.Text()), App: appID, From: from, To: version, Began: s.now().UTC(), Previous: last.ID}
	if last.Result == appupdate.Kept {
		u.Previous = last.Previous
	}
	begun = true
	ended := make(chan error, 1)
	go func() { // it ends also when acasad goes away
		ctx := context.WithoutCancel(ctx)
		err := appupdate.Run(ctx, &updating{s, cfg}, &u)
		ended <- s.endUpdate(ctx, cfg, u, err, startedAs)
	}()
	select {
	case err := <-ended:
		if err != nil {
			return nil, mapDiskErr(err)
		}
		return &hostdv1.UpdateAppResponse{}, nil
	case <-ctx.Done():
		return nil, statusFromContext(ctx.Err())
	}
}

// startStuck tries again to go back. The app stays reserved until that has ended.
func (s *Server) startStuck(ctx context.Context, cfg AppConfig, u appupdate.Update) (*hostdv1.StartAppResponse, error) {
	ended := make(chan error, 1)
	go func() {
		ctx := context.WithoutCancel(ctx)
		err := appupdate.Finish(ctx, &updating{s, cfg}, &u)
		if err != nil { // the admin sees it, and can press again
			s.releaseAppOp(u.App)
			ended <- err
			return
		}
		ended <- s.endUpdate(ctx, cfg, u, nil, 0)
	}()
	select {
	case err := <-ended:
		if err != nil {
			return nil, mapDiskErr(err)
		}
	case <-ctx.Done():
		return nil, statusFromContext(ctx.Err())
	}
	_, records, err := s.appRecords()
	if err != nil {
		return nil, err
	}
	return &hostdv1.StartAppResponse{AppId: u.App, Version: u.From, HostPort: uint32(records[u.App].HostPort)}, nil
}

// reserveOpenUpdates makes sure that nothing happens to an app before its update ends,
// which the power or acasa-hostd has interrupted, or which is stuck. The lock must be
// held.
func (s *Server) reserveOpenUpdates() {
	ids, err := s.updatedApps()
	if err != nil {
		slog.Error("the updates of the apps can't be read", "error", err)
	}
	for _, id := range ids {
		u, err := s.lastUpdate(id)
		if err != nil {
			slog.Error("the last update of an app can't be read", "app", id, "error", err)
		} else if u.Open() && !s.appBusy[id] {
			s.appBusy[id] = true
			s.openUpdates = append(s.openUpdates, u)
		}
	}
}

func (s *Server) finishUpdates() {
	s.mu.Lock()
	cfg, open := s.appCfg, s.openUpdates
	s.openUpdates = nil
	s.mu.Unlock()
	for _, u := range open {
		go func() {
			ctx := context.Background()
			if err := s.endUpdate(ctx, cfg, u, appupdate.Finish(ctx, &updating{s, cfg}, &u), 0); err != nil {
				slog.Error("an interrupted update of an app is stuck", "app", u.App, "error", err)
			}
		}()
	}
}

// endUpdate tries again until the update has ended or nobody can hope any more. Then
// the app is free again. An error means that it is stuck, or never began.
func (s *Server) endUpdate(ctx context.Context, cfg AppConfig, u appupdate.Update, err error, startedAs int64) error {
	defer s.releaseAppOp(u.App)
	wait := time.Second
	first := time.Now()
	for began := first; err != nil && u.Open() && time.Since(began) < s.giveUp; wait = min(2*wait, longestWait) {
		slog.Warn("an app can't go back from its update yet", "app", u.App, "step", u.Step, "error", err)
		pause(ctx, min(wait, s.giveUp))
		if cfg.Runtime.Ping(ctx) != nil && time.Since(first) < dockerWaits*s.giveUp {
			began = time.Now() // Docker may start much later than the server
			continue
		}
		err = appupdate.Finish(ctx, &updating{s, cfg}, &u)
	}
	about := details{"app": u.App, "from": u.From, "version": u.To, "result": string(u.Result)}
	if u.Open() {
		about["result"] = "stuck"
	}
	if u.Reason != "" {
		about["reason"] = u.Reason
	}
	s.auditAppEnd("update-app", startedAs, err == nil && u.Result == appupdate.Updated, about)
	if err != nil {
		return err
	}
	if err := s.setDesiredAppState(u.App, 0, "running"); err != nil {
		slog.Error("the state of an app can't be saved", "app", u.App, "error", err)
	}
	switch u.Result {
	case appupdate.Updated:
		forgetOtherReleases(filepath.Join(cfg.AppsDir, u.App), u.To)
	case appupdate.Returned:
		forgetOtherReleases(filepath.Join(cfg.AppsDir, u.App), u.From)
	case appupdate.Kept: // the next try needs the same files
	}
	if err := s.sweepApp(ctx, cfg, u.App); err != nil {
		slog.Error("the rest of an update can't be deleted", "app", u.App, "error", err)
	}
	return nil
}

// forgetOtherReleases deletes the signed files of versions that the app hasn't any
// more. The copy to go back to has its own.
func forgetOtherReleases(appDir, version string) {
	folder := filepath.Dir(releaseFolder(appDir, version))
	entries, err := os.ReadDir(folder)
	for _, e := range entries {
		if e.Name() != version {
			err = errors.Join(err, os.RemoveAll(filepath.Join(folder, e.Name())))
		}
	}
	if err != nil {
		slog.Warn("the files of an old version stay", "error", err)
	}
}

// updating does the steps of appupdate.
type updating struct {
	s   *Server
	cfg AppConfig
}

func (w *updating) path(prefix string, u appupdate.Update) string {
	return filepath.Join(w.cfg.AppsDir, nameFor(prefix, u))
}

func (w *updating) app(u appupdate.Update) string { return filepath.Join(w.cfg.AppsDir, u.App) }

func (w *updating) Save(u appupdate.Update) error {
	if !u.Open() {
		u.Ended = w.s.now().UTC()
	}
	return replaceJSON(w.s.updateFile(u.App), u)
}

func (w *updating) Reason(err error) string {
	if reason := reasonOf(mapDiskErr(err)); reason != "" {
		return reason
	}
	return "FAILED"
}

func (w *updating) TakeDown(ctx context.Context, u appupdate.Update) error {
	return takeDown(ctx, w.cfg, u.App, false)
}

func (w *updating) Copy(ctx context.Context, u appupdate.Update) error {
	back := w.path(appBackPrefix, u)
	return w.copyTo(ctx, copyTimeout, w.app(u), back+partSuffix, back)
}

// copyTo makes a copy that has its name only when it is complete.
func (w *updating) copyTo(ctx context.Context, limit time.Duration, from, part, to string) error {
	if err := os.RemoveAll(part); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	if err := platform.CopyFolder(ctx, from, part); err != nil {
		return errors.Join(err, os.RemoveAll(part))
	}
	return w.rename(part, to)
}

func (w *updating) rename(from, to string) error {
	if err := unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	return syncFolder(w.cfg.AppsDir)
}

func (w *updating) UseNew(ctx context.Context, u appupdate.Update) error {
	dir := w.app(u)
	meta, exists, err := readAppMeta(dir)
	if err != nil || !exists {
		return refuse(codes.FailedPrecondition, "APP_DATA_DAMAGED", "the stored app metadata cannot be read")
	}
	manifest, digests, _, err := w.s.storedRelease(ctx, w.cfg, "update-app", u.App, u.To)
	if err != nil {
		return err
	}
	for _, name := range manifest.Data {
		folder := filepath.Join(dir, name)
		_, err := os.Lstat(folder)
		if errors.Is(err, fs.ErrNotExist) { // others belong to the app already
			err = makeDirOwned(folder, 0o755, w.cfg.SkipChown)
		}
		if err != nil {
			return err
		}
	}
	meta.Version, meta.Digests = u.To, digests
	return writeAppMeta(dir, meta, w.cfg.SkipChown)
}

func (w *updating) Start(ctx context.Context, u appupdate.Update, version string) error {
	app, err := w.s.makeReady(ctx, w.cfg, "update-app", u.App, version == u.From)
	if err != nil {
		return err
	}
	if app.meta.Version != version {
		return refuse(codes.Internal, "APP_DATA_DAMAGED", "the folder of the app has another version")
	}
	return w.s.startReady(ctx, w.cfg, app)
}

// BringBack puts a fresh copy in place of the app. Nothing ever writes to the first
// copy, so each step can come again.
func (w *updating) BringBack(ctx context.Context, u appupdate.Update) error {
	app, failed := w.app(u), w.path(appFailedPrefix, u)
	back, fresh := w.path(appBackPrefix, u), w.path(appFreshPrefix, u)
	if err := os.RemoveAll(fresh); err != nil {
		return err
	}
	if err := w.copyTo(ctx, backTimeout, back, fresh+partSuffix, fresh); err != nil {
		return err
	}
	if err := w.moveAside(app, failed); err != nil {
		return err
	}
	return w.rename(fresh, app)
}

// MakeRoom never touches the complete copy. Nobody could save anything in the new
// version, so its folder can go.
func (w *updating) MakeRoom(ctx context.Context, u appupdate.Update, err error) bool {
	if free, freeErr := w.cfg.FreeSpace(w.cfg.AppsDir); w.Reason(err) != "NO_SPACE" && (freeErr != nil || free >= fullDisk) {
		return false
	}
	app, failed := w.app(u), w.path(appFailedPrefix, u)
	var gone error
	switch u.Step {
	case appupdate.Stopping:
		gone = os.RemoveAll(w.path(appBackPrefix, u) + partSuffix)
	case appupdate.Starting, appupdate.Returning: // the folder is the new one, or a copy
		if gone = w.TakeDown(ctx, u); gone == nil {
			gone = errors.Join(w.moveAside(app, failed), os.RemoveAll(failed))
		}
	default:
		if _, err := os.Lstat(failed); err != nil {
			return false // there is nothing more to delete
		}
		gone = os.RemoveAll(failed)
	}
	if gone != nil {
		slog.Error("an app can't make room to go back", "app", u.App, "error", gone)
	}
	return gone == nil
}

// moveAside leaves no folder with the name of the app. When another one is aside
// already, this one is only a copy.
func (w *updating) moveAside(app, failed string) error {
	err := w.rename(app, failed)
	switch {
	case errors.Is(err, fs.ErrExist):
		return os.RemoveAll(app)
	case errors.Is(err, fs.ErrNotExist):
		return nil
	}
	return err
}

// takeDown removes the containers of an app.
func takeDown(ctx context.Context, cfg AppConfig, appID string, volumes bool) error {
	folder := filepath.Join(cfg.AppsDir, appID, appMetaDirName)
	file := filepath.Join(folder, appResolvedName)
	if _, err := os.Lstat(file); err != nil {
		containers, err := cfg.Runtime.Containers(ctx, apps.Project(appID))
		if err != nil || len(containers) > 0 {
			return refuse(codes.FailedPrecondition, "APP_DATA_DAMAGED", "cannot remove running containers because resolved.yaml is missing")
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.OpTimeout)
	defer cancel()
	if err := cfg.Runtime.Down(ctx, folder, apps.Project(appID), file, volumes); err != nil {
		return refuse(codes.FailedPrecondition, "CONTAINER_REMOVE_FAILED", "failed to remove app containers")
	}
	return nil
}
