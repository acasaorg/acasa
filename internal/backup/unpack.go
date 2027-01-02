package backup

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"google.golang.org/grpc"

	"github.com/acasaorg/acasa/internal/backup/space"
	"github.com/acasaorg/acasa/internal/hostd"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/platform"
)

// ErrStrangeApp means that the file of an app has something that acasa never packs.
// Somebody has prepared it.
var ErrStrangeApp = errors.New("its files aren't as acasa packs them")

// checkNames reads a tar file before tar does. Every folder has to come before what
// is in it, so that nothing can go through a link, and nothing comes twice.
func checkNames(r io.Reader) error {
	strange := func(name, why string) error { return fmt.Errorf("%w: %q %s", ErrStrangeApp, name, why) }
	folders, files := map[string]bool{}, map[string]bool{}
	for first, archive := true, tar.NewReader(r); ; first = false {
		h, err := archive.Next()
		if errors.Is(err, io.EOF) && !first {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%w: %w", ErrStrangeApp, err)
		}
		name := strings.TrimPrefix(strings.TrimSuffix(h.Name, "/"), "./")
		switch {
		case first:
			if h.Typeflag != tar.TypeDir || h.Name != "./" {
				return strange(h.Name, "comes first")
			}
			folders["."] = true
			continue
		case !filepath.IsLocal(name) || path.Clean(name) != name || name == ".":
			return strange(h.Name, "leads somewhere else")
		case folders[name] || files[name]:
			return strange(h.Name, "comes twice")
		case !folders[path.Dir(name)]:
			return strange(h.Name, "has no folder")
		case h.Mode&^0o1777 != 0: // setuid and setgid
			return strange(h.Name, "has special rights")
		}
		switch h.Typeflag {
		case tar.TypeDir:
			folders[name] = true
			continue
		case tar.TypeLink:
			if to := strings.TrimPrefix(h.Linkname, "./"); !files[to] {
				return strange(h.Name, "is a second name of nothing")
			}
		case tar.TypeReg, tar.TypeSymlink, tar.TypeFifo:
		default:
			return strange(h.Name, "is no normal file")
		}
		files[name] = true
	}
}

// ErrUnseen means that acasa-hostd has to look at the last restore first.
var ErrUnseen = errors.New("the last restore is still finishing. Try again in a minute. If that doesn't help, look at acasa-hostd: systemctl status acasa-hostd")

// RefusedError says why an app can't come back.
type RefusedError struct {
	App string
	Err error
}

func (e *RefusedError) Error() string {
	if code := codeOf(e.Err); code != "FAILED" {
		return fmt.Sprintf("%s (%s)", e.App, code)
	}
	return fmt.Sprintf("%s (%s)", e.App, e.Err)
}

// MayRestore says whether acasa-hostd is done with the last restore.
func (s *Server) MayRestore() error {
	unseen, err := hostd.RestoreUnseen(s.Paths.Hostd)
	if err == nil && unseen {
		err = ErrUnseen
	}
	return err
}

// Returning splits the apps of a backup: the ones that can come back, and the ones
// that this server has already, which stay as they are.
func (s *Server) Returning(set Set) (back, here []App, err error) {
	for _, a := range set.Apps {
		if a.Missing != "" {
			continue
		}
		isHere := false
		for _, path := range []string{filepath.Join(s.Paths.Apps, a.ID), hostd.RestoreRecord(s.Paths.Hostd, a.ID)} {
			_, err := os.Lstat(path)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, nil, err
			}
			isHere = isHere || err == nil
		}
		if isHere {
			here = append(here, a)
		} else {
			back = append(back, a)
		}
	}
	return back, here, nil
}

// BringApps unpacks apps of a backup that passed Fetch, and gives them to acasa-hostd.
// It brings them back when the restore with this ID has worked, and else deletes them.
// The caller keeps every other command away, as installer.BeginRestore does. Only a
// full disk, a damaged backup or a stop ends it. What is wrong with one app is in
// refused.
func (s *Server) BringApps(ctx context.Context, p Place, good Good, apps []App, restore string) (refused []*RefusedError, err error) {
	err = s.alone(func() error {
		if err := s.forgetUnpacked(); err != nil { // after a power cut
			return err
		}
		if err := s.look(ctx, p); err != nil {
			return err
		}
		h, hangUp, err := s.hostd()
		if err != nil {
			return err
		}
		defer func() { _ = hangUp() }()
		for _, a := range apps {
			strange, err := s.bringApp(ctx, p, good, a, restore, h)
			if err != nil {
				return errors.Join(err, s.forgetUnpacked())
			}
			if strange != nil {
				refused = append(refused, &RefusedError{a.ID, strange})
			}
		}
		return s.forgetUnpacked()
	})
	return refused, err
}

func (s *Server) bringApp(ctx context.Context, p Place, good Good, a App, restore string, h host) (strange, _ error) {
	i := slices.IndexFunc(good.Set.Files, func(f File) bool { return f.Name == appFile(a.ID) })
	if i < 0 {
		return nil, fmt.Errorf("%w: it has no %s", ErrDamaged, appFile(a.ID))
	}
	want := good.Set.Files[i]
	if err := space.Need(s.work(), 2*want.Size); err != nil { // the file and the folder
		return nil, fmt.Errorf("%s: %w", a.ID, err)
	}
	file := filepath.Join(s.work(), want.Name)
	got, err := writeNew(file, func(w io.Writer) error { return s.read(ctx, p, good.Snapshot, want.Name, w, want.Size) })
	if err != nil {
		return nil, damaged(want.Name, err)
	}
	if got != want {
		return nil, fmt.Errorf("%w: %s isn't the file that was backed up", ErrDamaged, want.Name)
	}
	if strange, err := s.unpackApp(ctx, file, a.ID); strange != nil || err != nil {
		return strange, err
	}
	if err := os.Remove(file); err != nil { // the next one needs the space
		return nil, err
	}
	state := map[string]hostdv1.AppState{
		AppRuns: hostdv1.AppState_APP_STATE_RUNNING, AppStopped: hostdv1.AppState_APP_STATE_STOPPED, AppRemoved: hostdv1.AppState_APP_STATE_REMOVED,
	}[a.State]
	_, strange = h.ExpectApp(ctx, &hostdv1.ExpectAppRequest{
		AppId: a.ID, Version: a.Version, HostPort: uint32(a.HostPort), State: state, RestoreId: restore, BlockedVersions: good.blocked[a.ID],
	}, grpc.WaitForReady(true))
	return strange, ctx.Err()
}

// unpackApp puts an app into a new folder beside the others.
func (s *Server) unpackApp(ctx context.Context, file, id string) (strange, _ error) {
	f, err := openNormal(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if err := checkNames(whileWanted{ctx, f}); err != nil {
		return err, ctx.Err()
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	to := hostd.RestoredApp(s.Paths.Apps, id)
	if err := os.Mkdir(to, 0o700); err != nil {
		return nil, err
	}
	watched, stop := space.Watch(ctx, s.Paths.Apps)
	err = platform.UnpackFolder(watched, f, to)
	if full := stop(); full != nil {
		return nil, full
	}
	if ctx.Err() != nil || errors.Is(space.Full(err), space.ErrFull) {
		return nil, errors.Join(ctx.Err(), err)
	}
	return err, nil
}

// forgetUnpacked deletes the folders that acasa-hostd doesn't know about. It can't be
// told about one meanwhile, because only BringApps does that.
func (s *Server) forgetUnpacked() error {
	left, err := filepath.Glob(hostd.RestoredApp(s.Paths.Apps, "*"))
	if err != nil {
		return err
	}
	var errs []error
	for _, folder := range left {
		if _, err := os.Lstat(hostd.RestoreRecord(s.Paths.Hostd, folder)); errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, os.RemoveAll(folder))
		}
	}
	return errors.Join(errs...)
}

// How an app is after a restore. Empty means that it still waits.
type How string

// The ways in which an app can be back.
const (
	Runs   How = "runs"
	Stands How = "stands" // it is stopped, as it was, or because it doesn't start
)

// Look says how the apps are, and whether Docker answers.
func (s *Server) Look(ctx context.Context) (apps map[string]How, docker bool, err error) {
	h, hangUp, err := s.hostd()
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = hangUp() }()
	list, err := h.ListApps(ctx, &hostdv1.ListAppsRequest{})
	if err != nil {
		return nil, false, err
	}
	apps = map[string]How{}
	docker = true
	for _, a := range list.GetApps() {
		docker = docker && a.GetDockerAvailable()
		switch a.GetState() {
		case hostdv1.AppState_APP_STATE_RESTORING:
			apps[a.GetAppId()] = ""
		case hostdv1.AppState_APP_STATE_RUNNING:
			apps[a.GetAppId()] = Runs
		default:
			apps[a.GetAppId()] = Stands
		}
	}
	return apps, docker, nil
}
