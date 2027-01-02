package hostd

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"
	"google.golang.org/grpc/codes"

	"github.com/acasaorg/acasa/internal/apps"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

const (
	actionApproveDelete = "approve-delete-app"

	deletionLifetime = 15 * time.Minute
	dockerComesUp    = 2 * time.Minute // after the start of the server
)

// deletion is the word of an admin that an app may go with all its data.
type deletion struct {
	provenBy string
	expires  time.Time
}

// planDeletion lets one RemoveApp delete data. Deleting here would take too long,
// because nobody else gets an answer while a plan runs.
func (s *Server) planDeletion(req *hostdv1.DeleteApp) (plan, error) {
	id := req.GetAppId()
	if err := checkAppID(id); err != nil {
		return plan{}, err
	}
	return plan{
		action: actionApproveDelete, about: details{"app": id},
		allowed: func(string) error {
			if s.appBusy[id] {
				return refuse(codes.Aborted, "BUSY", "another operation is already running for this app")
			}
			st, err := s.loadHostAppsLocked()
			if err != nil {
				return internal(err)
			}
			if _, known := st.Apps[id]; known {
				return nil
			}
			if s.appCfg.AppsDir == "" {
				return refuse(codes.NotFound, "APP_NOT_INSTALLED", "this app is not installed")
			}
			if _, err := os.Lstat(s.restoreFile(id)); err == nil {
				return nil
			}
			if _, err := os.Lstat(filepath.Join(s.appCfg.AppsDir, id)); err != nil {
				return refuse(codes.NotFound, "APP_NOT_INSTALLED", "this app is not installed")
			}
			return nil
		},
		run: func(provenBy string) error {
			s.deletions[id] = deletion{provenBy: provenBy, expires: s.now().Add(deletionLifetime)}
			return nil
		},
	}, nil
}

func (s *Server) mayDelete(appID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d, ok := s.deletions[appID]; !ok || !s.now().Before(d.expires) {
		delete(s.deletions, appID)
		return refuse(codes.PermissionDenied, "NOT_APPROVED", "no admin has approved to delete this app, or it was too long ago")
	}
	return nil
}

func (s *Server) endDeletion(appID string) {
	s.mu.Lock()
	delete(s.deletions, appID)
	s.mu.Unlock()
}

// CleanUp finishes what a power cut has left of apps, and deletes what is kept only
// for some days. It can take long, so it runs while others get answers already. Each
// app is busy for that time.
func (s *Server) CleanUp(ctx context.Context) {
	for {
		s.finishUpdates()
		s.finishHolds()
		s.sweepApps(ctx)
		if !pause(ctx, sweepEvery) {
			return
		}
		s.mu.Lock()
		s.reserveOpenUpdates() // Docker may be there again
		s.reserveHeldApps()
		s.mu.Unlock()
	}
}

func (s *Server) sweepApps(ctx context.Context) {
	s.mu.Lock()
	cfg := s.appCfg
	s.mu.Unlock()
	if cfg.AppsDir == "" || cfg.Runtime == nil {
		return
	}
	entries, err := os.ReadDir(cfg.AppsDir)
	if err != nil {
		slog.Error("the folder of the apps can't be read", "error", err)
		return
	}
	ids := map[string]bool{}
	hasImages := false
	for _, e := range entries {
		id := e.Name()
		if prefix, of := leftover(id); prefix != "" {
			id = of
			hasImages = hasImages || prefix == appRemovePrefix || prefix == appBackPrefix || prefix == appFailedPrefix
		}
		if checkAppID(id) == nil {
			ids[id] = true
		}
	}
	if hasImages {
		for end := time.Now().Add(dockerComesUp); cfg.Runtime.Ping(ctx) != nil && time.Now().Before(end); {
			if !pause(ctx, time.Second) {
				return
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		_, _, err := s.acquireAnyApp(ctx, id)
		for err != nil && s.canWait(id) {
			if !pause(ctx, time.Second) {
				return
			}
			_, _, err = s.acquireAnyApp(ctx, id)
		}
		if err != nil {
			continue // such as a server without an owner. The next start tries again
		}
		if err := s.sweepApp(ctx, cfg, id); err != nil {
			slog.Error("the rest of an app can't be deleted", "app", id, "error", err)
		}
		s.releaseAppOp(id)
	}
}

// canWait says whether only other work is in the way.
func (s *Server) canWait(appID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.appBusy[appID] || s.isInstalling()
}

func pause(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// sweepApp deletes what isn't part of an app any more: folders that were never
// finished, and a deleted app with its images and its record.
func (s *Server) sweepApp(ctx context.Context, cfg AppConfig, appID string) error {
	ctx = context.WithoutCancel(ctx) // the folder goes last, and nobody would look for the images then
	var errs []error
	update, err := s.lastUpdate(appID)
	if err != nil {
		return err
	}
	if update.Open() {
		return nil // it still needs them
	}
	last := copies(update)
	entries, err := os.ReadDir(cfg.AppsDir)
	if err != nil {
		return err
	}
	emptied, err := filepath.Glob(filepath.Join(cfg.AppsDir, appID, appEmptyPrefix+"*"))
	errs = append(errs, err)
	for _, path := range emptied {
		errs = append(errs, os.RemoveAll(path))
	}
	for _, e := range entries {
		prefix, id := leftover(e.Name())
		if id != appID {
			continue
		}
		folder := filepath.Join(cfg.AppsDir, e.Name())
		switch {
		case prefix == appStagePrefix || prefix == appFreshPrefix || strings.HasSuffix(e.Name(), partSuffix):
			errs = append(errs, os.RemoveAll(folder))
			continue
		case prefix != appRemovePrefix && last.keeps(e.Name(), s.now()):
			continue
		}
		if errors.Is(s.removeImages(ctx, cfg, folder), apps.ErrDockerUnavailable) {
			// Only this folder still names the images, so its list waits for Docker.
			if prefix == appRemovePrefix {
				errs = append(errs, s.forgetRecord(cfg, appID))
			}
			errs = append(errs, onlyKeepsImages(folder))
			continue
		}
		if prefix != appRemovePrefix {
			errs = append(errs, os.RemoveAll(folder))
			continue
		}
		// The folder goes last, because it is the sign that there is still work.
		// But on a full disk, the record can only be written once it is gone.
		recordErr := s.forgetRecord(cfg, appID)
		errs = append(errs, os.RemoveAll(folder))
		if recordErr != nil {
			recordErr = s.forgetRecord(cfg, appID)
		}
		errs = append(errs, recordErr)
	}
	return errors.Join(append(errs, syncFolder(cfg.AppsDir))...)
}

// leftover returns the app to which such a folder belongs, or nothing.
func leftover(name string) (prefix, appID string) {
	for _, prefix := range []string{appStagePrefix, appRemovePrefix, appBackPrefix, appFailedPrefix, appFreshPrefix} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			return prefix, rest[:max(0, strings.LastIndexByte(rest, '-'))]
		}
	}
	return "", ""
}

func (s *Server) forgetRecord(cfg AppConfig, appID string) error {
	if _, err := os.Lstat(filepath.Join(cfg.AppsDir, appID)); !errors.Is(err, fs.ErrNotExist) {
		return err // it was installed again
	}
	return s.deleteHostAppRecord(appID)
}

// removeImages deletes the images of an app that is gone. One that stays only
// costs space, so that stops nothing. But without Docker it can work later.
func (s *Server) removeImages(ctx context.Context, cfg AppConfig, folder string) error {
	mine, err := imagesIn(folder)
	if err != nil || len(mine) == 0 {
		return nil //nolint:nilerr // it never got that far
	}
	entries, err := os.ReadDir(cfg.AppsDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if prefix, _ := leftover(e.Name()); !e.IsDir() || prefix == appRemovePrefix || e.Name() == filepath.Base(folder) || strings.HasPrefix(e.Name(), appRestorePrefix) {
			continue
		}
		others, err := imagesIn(filepath.Join(cfg.AppsDir, e.Name()))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("the images of a deleted app stay, because nobody knows what another one needs", "other", e.Name(), "error", err)
			return err
		}
		maps.DeleteFunc(mine, func(content, _ string) bool { return others[content] != "" })
	}
	var errs []error
	for _, content := range slices.Sorted(maps.Keys(mine)) {
		if err := cfg.Runtime.RemoveImage(ctx, mine[content]); err != nil {
			slog.Warn("the image of a deleted app stays", "image", mine[content], "error", err)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// onlyKeepsImages deletes all of a deleted app but the file that names its images.
func onlyKeepsImages(folder string) error {
	var errs []error
	for _, in := range []struct{ folder, keeps string }{{folder, appMetaDirName}, {filepath.Join(folder, appMetaDirName), appResolvedName}} {
		entries, err := os.ReadDir(in.folder)
		errs = append(errs, err)
		for _, e := range entries {
			if e.Name() != in.keeps {
				errs = append(errs, os.RemoveAll(filepath.Join(in.folder, e.Name())))
			}
		}
	}
	return errors.Join(errs...)
}

// imagesIn returns the images that the checked Compose files of an app name, also those
// for an update, by their digest. Two names can mean the same image, and Docker deletes
// it for both.
func imagesIn(folder string) (map[string]string, error) {
	images := map[string]string{}
	first := filepath.Join(folder, appMetaDirName, appResolvedName)
	prepared, err := filepath.Glob(filepath.Join(releaseFolder(folder, "*"), appResolvedName))
	if err != nil {
		return nil, err
	}
	for _, path := range append(prepared, first) {
		raw, err := os.ReadFile(path) //nolint:gosec // only root writes there
		if err != nil {
			return nil, err
		}
		var file struct {
			Services map[string]struct {
				Image string `yaml:"image"`
			} `yaml:"services"`
		}
		if err := yaml.Unmarshal(raw, &file); err != nil {
			return nil, err
		}
		for _, service := range file.Services {
			if service.Image == "" {
				continue
			}
			content := service.Image
			if _, digest, ok := strings.Cut(service.Image, "@"); ok {
				content = digest
			}
			images[content] = service.Image
		}
	}
	return images, nil
}
