package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/hostd"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

// App is what set.json says about an app. Its folder is in the file of appFile.
type App struct {
	ID       string `json:"id"`
	Version  string `json:"version,omitempty"`
	HostPort uint16 `json:"host_port,omitempty"` // on 127.0.0.1
	State    string `json:"state,omitempty"`
	Missing  string `json:"missing,omitempty"` // a code for why the set doesn't have it
}

// The states that an app can come back in.
const (
	AppRuns    = "running"
	AppStopped = "stopped"
	AppRemoved = "removed" // and its data kept
)

// allApps stands for the apps of a server that didn't say which ones it has.
const allApps = "*"

// MissingError names the apps that a good backup doesn't have.
type MissingError struct{ Apps []App }

func (e *MissingError) Error() string {
	var all []string
	for _, a := range e.Apps {
		if a.ID == allApps {
			return fmt.Sprintf("the backup is good, but without any app, because acasa-hostd didn't answer (%s)", a.Missing)
		}
		all = append(all, fmt.Sprintf("%s (%s)", a.ID, a.Missing))
	}
	return "the backup is good, but without these apps: " + strings.Join(all, ", ")
}

var (
	appID      = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	appVersion = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$`)
	reasonCode = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
)

// IsNamed is false for the one that stands for all apps.
func (a App) IsNamed() bool { return a.ID != allApps }

func appFile(id string) string { return "app-" + id + ".tar" }

func isAppFile(name string) bool {
	return strings.HasPrefix(name, "app-") && strings.HasSuffix(name, ".tar")
}

// checkApps compares the apps of a set with its files. Whoever has the key can
// write a set, so nothing in it is believed.
func checkApps(s Set, files map[string]bool) bool {
	seen := map[string]bool{}
	packed := 0
	for _, a := range s.Apps {
		switch {
		case seen[a.ID]:
			return false
		case a.Missing != "":
			if !reasonCode.MatchString(a.Missing) || (a.ID != allApps && !isID(a.ID)) || files[appFile(a.ID)] {
				return false
			}
		case !isID(a.ID) || !appVersion.MatchString(a.Version) || !files[appFile(a.ID)] ||
			!slices.Contains([]string{AppRuns, AppStopped, AppRemoved}, a.State):
			return false
		default:
			packed++
		}
		seen[a.ID] = true
	}
	for name := range files {
		if isAppFile(name) {
			packed--
		}
	}
	return packed == 0
}

func isID(id string) bool { return len(id) >= 2 && len(id) <= 48 && appID.MatchString(id) }

// Missing returns the apps that the set doesn't have.
func (s Set) Missing() (apps []App) {
	for _, a := range s.Apps {
		if a.Missing != "" {
			apps = append(apps, a)
		}
	}
	return apps
}

// host is the part of acasa-hostd that knows the apps.
type host interface {
	ListApps(ctx context.Context, in *hostdv1.ListAppsRequest, opts ...grpc.CallOption) (*hostdv1.ListAppsResponse, error)
	ExpectApp(ctx context.Context, in *hostdv1.ExpectAppRequest, opts ...grpc.CallOption) (*hostdv1.ExpectAppResponse, error)
	PackApp(ctx context.Context, in *hostdv1.PackAppRequest, opts ...grpc.CallOption) (*hostdv1.PackAppResponse, error)
}

func dial(socket string) (host, func() error, error) {
	conn, err := grpc.NewClient("unix:"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, nil, err
	}
	return hostdv1.NewHostServiceClient(conn), conn.Close, nil
}

const (
	listTime = time.Minute
	busyTime = 10 * time.Minute // for an app that is being changed
)

// gatherApps puts a tar file of each app into folder. An app that can't be packed is
// named in the set, and doesn't stop the backup of the others.
func (s *Server) gatherApps(ctx context.Context, folder string) (apps []App, files []File, _ error) {
	h, hangUp, err := s.hostd()
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = hangUp() }()
	listing, stop := context.WithTimeout(ctx, listTime)
	defer stop()
	list, err := h.ListApps(listing, &hostdv1.ListAppsRequest{}, grpc.WaitForReady(true)) // it may just be starting
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if err != nil {
		return []App{{ID: allApps, Missing: codeOf(err)}}, nil, nil
	}
	for _, known := range list.GetApps() {
		if !known.GetEverFinished() && known.GetState() != hostdv1.AppState_APP_STATE_DAMAGED {
			continue // nobody has used it yet
		}
		app := App{ID: known.GetAppId()}
		got, err := s.pack(ctx, h, app.ID)
		var file File
		if err == nil {
			app.Version, app.HostPort, app.State = got.GetVersion(), uint16(got.GetHostPort()), AppStopped //nolint:gosec // always a port
			switch got.GetState() {
			case hostdv1.AppState_APP_STATE_RUNNING:
				app.State = AppRuns
			case hostdv1.AppState_APP_STATE_REMOVED:
				app.State = AppRemoved
			}
			file, err = take(ctx, hostd.PackedApp(s.Paths.Hostd, app.ID), filepath.Join(folder, appFile(app.ID)))
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		switch code := codeOf(err); code {
		case "":
			files = append(files, file)
		case "APP_NOT_INSTALLED", "APP_UNFINISHED": // somebody has just deleted it
			continue
		default:
			if errors.Is(err, ErrStrangeApp) {
				code = "NOT_RESTORABLE"
				slog.Error("an app can't be in the backup", "app", app.ID, "error", err)
			}
			app = App{ID: app.ID, Missing: code}
		}
		apps = append(apps, app)
	}
	return apps, files, nil
}

func (s *Server) pack(ctx context.Context, h host, id string) (*hostdv1.PackAppResponse, error) {
	for began := time.Now(); ; {
		got, err := h.PackApp(ctx, &hostdv1.PackAppRequest{AppId: id})
		if codeOf(err) != "BUSY" || time.Since(began) >= s.busy {
			return got, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(min(5*time.Second, s.busy/4)):
		}
	}
}

// codeOf is the reason of acasa-hostd, or FAILED. Without an error, it is empty.
func codeOf(err error) string {
	if err == nil {
		return ""
	}
	for _, d := range status.Convert(err).Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok && reasonCode.MatchString(info.GetReason()) {
			return info.GetReason()
		}
	}
	return "FAILED"
}

// take moves a file that acasa-hostd has made into the set.
func take(ctx context.Context, from, to string) (File, error) {
	if err := os.Rename(from, to); err != nil { //nolint:forbidigo // a new name in our own, empty folder
		return File{}, err
	}
	f, err := openNormal(to)
	if err != nil {
		return File{}, err
	}
	defer func() { _ = f.Close() }()
	// What a restore would refuse is no backup, and the owner has to know it today.
	sum, n := sha256.New(), &counter{}
	all := io.TeeReader(whileWanted{ctx, f}, io.MultiWriter(sum, n))
	if err := checkNames(all); err != nil {
		return File{}, errors.Join(err, os.Remove(to))
	}
	_, err = io.Copy(io.Discard, all)
	return File{filepath.Base(to), n.n, hex.EncodeToString(sum.Sum(nil))}, err
}

// whileWanted ends a long read when nobody waits for it any more.
type whileWanted struct {
	ctx context.Context
	r   io.Reader
}

func (w whileWanted) Read(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.r.Read(p)
}

// gatherSeen adds which versions of apps the list has blocked. A server that never
// saw a list has none.
func (s *Server) gatherSeen(folder string) ([]File, error) {
	text, err := os.ReadFile(filepath.Join(s.Paths.Hostd, seenFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	file, err := writeNew(filepath.Join(folder, seenFile), func(w io.Writer) error {
		_, err := io.Copy(w, bytes.NewReader(text))
		return err
	})
	return []File{file}, err
}

// blockedIn reads what gatherSeen has added. Whoever has the key can write it.
func blockedIn(path string) (map[string][]string, error) {
	text, err := os.ReadFile(path) //nolint:gosec // our own path
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var seen struct {
		Blocked map[string]map[string]string `json:"blocked"`
	}
	if err := json.Unmarshal(text, &seen); err != nil {
		return nil, fmt.Errorf("%w: %s can't be read", ErrDamaged, seenFile)
	}
	blocked := map[string][]string{}
	for id, versions := range seen.Blocked {
		blocked[id] = slices.Sorted(maps.Keys(versions))
	}
	return blocked, nil
}

// grows is about how much a set adds to the backups. restic stores only the pieces of
// an app that the last backup doesn't have, and nobody knows before which these are.
func grows(files []File, last map[string]int64) (size int64) {
	for _, f := range files {
		if was, ok := last[f.Name]; ok && isAppFile(f.Name) {
			size += max(f.Size-was, 0) + f.Size/16
			continue
		}
		size += f.Size + f.Size/8
	}
	return size
}
