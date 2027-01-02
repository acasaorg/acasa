// Command acasa-hostd is the root helper. It listens only on a Unix socket and
// accepts a fixed list of typed requests. It has no "run this command" request.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"

	"github.com/acasaorg/acasa/internal/apps"
	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/catalogue"
	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/hostd"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/lists"
	"github.com/acasaorg/acasa/internal/release"
	"github.com/acasaorg/acasa/internal/service"
)

func main() {
	socket := flag.String("socket", "", "Unix socket to listen on")
	fake := flag.Bool("fake", false, "development mode: needs no root and never touches this computer")
	dir := flag.String("dir", "", "folder for credentials and the audit log")
	appsDir := flag.String("apps-dir", "", "folder for installed app data (default /var/lib/acasa/apps, or <dir>/apps in --fake)")
	composeBin := flag.String("compose", "", "path to bundled acasa-compose binary (default sibling of acasa-hostd)")
	releases := flag.String("releases", "", "with --fake: website with the lists of versions and apps. For tests")
	newCode := flag.Bool("new-setup-code", false, "print the code that claims a fresh server, and stop")
	flag.Parse()

	ctx, stop := service.Context()
	defer stop()
	var err error
	if *newCode {
		err = printSetupCode(os.Stdout, *dir)
	} else {
		err = run(ctx, options{
			socket:     *socket,
			dir:        *dir,
			appsDir:    *appsDir,
			composeBin: *composeBin,
			fake:       *fake,
			releases:   *releases,
			uid:        os.Geteuid(),
		})
	}
	if err != nil {
		slog.Error("acasa-hostd stopped", "error", err)
		os.Exit(1)
	}
}

type options struct {
	socket, dir, appsDir, composeBin, releases string
	fake                                       bool
	uid                                        int
}

func run(ctx context.Context, o options) error {
	if o.socket == "" || o.dir == "" {
		return errors.New("--socket and --dir are required")
	}
	if !o.fake && o.uid != 0 {
		return errors.New("acasa-hostd needs root. For development, use --fake")
	}
	if o.fake {
		if err := prepareFake(o.dir); err != nil {
			return err
		}
	}
	startUpdate := func(context.Context) error { return release.AskForDownloadUnit(o.dir) }
	if o.fake {
		startUpdate = func(context.Context) error {
			slog.Info("a real server would now replace acasa")
			return nil
		}
	}
	host := hostd.New(o.dir, brand.Version(), channel.OfflineKey(), startUpdate)
	where, err := listsFor(o)
	if err != nil {
		return err
	}
	host.ConfigureLists(where)
	configureApps(host, o)

	ln, err := service.ListenUnix(ctx, o.socket, 0o660) // the group is how acasad reaches it
	if err != nil {
		return err
	}

	srv := grpc.NewServer(hostd.ServerOptions()...)
	hostdv1.RegisterHostServiceServer(srv, host)
	checks := health.NewServer()
	grpc_health_v1.RegisterHealthServer(srv, checks)

	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()
	service.Ready()
	go host.CleanUp(ctx)
	go host.FinishRestores(ctx)
	slog.Info("acasa-hostd is ready", "socket", o.socket, "fake", o.fake)

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	checks.Shutdown()
	host.Close()
	force := time.AfterFunc(service.StopTimeout, srv.Stop)
	defer force.Stop()
	srv.GracefulStop()
	return nil
}

// listsFor is nil when this version looks for nothing.
func listsFor(o options) (*hostd.Lists, error) {
	source, name := channel.Built(), channel.Of(brand.Version())
	if !o.fake {
		if o.releases != "" {
			return nil, errors.New("--releases needs --fake")
		}
		if !source.Known() || name == "" {
			return nil, nil
		}
		return hostd.ListsOnServer(o.dir), nil
	}
	if o.releases != "" {
		source.Site = o.releases
	}
	if !source.Known() || name == "" {
		return nil, nil
	}
	folder := filepath.Join(o.dir, "lists")
	load := func(ctx context.Context) error { return lists.Fetch(ctx, source, name, folder) }
	return &hostd.Lists{Folder: folder, Load: load}, os.MkdirAll(folder, 0o700)
}

func configureApps(host *hostd.Server, o options) {
	appsDir := o.appsDir
	if appsDir == "" {
		if o.fake {
			appsDir = filepath.Join(o.dir, "apps")
			_ = os.MkdirAll(appsDir, 0o700)
		} else {
			appsDir = release.At("/").Apps
		}
	}
	if o.fake {
		host.ConfigureApps(hostd.AppConfig{
			AppsDir:       appsDir,
			Runtime:       &fakeRuntime{running: map[string]bool{}},
			CatalogueKeys: catalogue.TrustedKeys(),
			CheckFolders:  func(apps.App) error { return nil },
			SkipChown:     true,
			PretendDir:    release.At("/").Apps,
		})
		return
	}
	compose := o.composeBin
	if compose == "" {
		if self, err := os.Executable(); err == nil {
			compose = filepath.Join(filepath.Dir(self), "acasa-compose")
		}
	}
	// The service file or the installer made it. CheckFolders wants root:root 0700.
	if err := ensureAppsDirRoot(appsDir); err != nil {
		slog.Error("failed to normalize apps directory ownership", "dir", appsDir, "error", err)
	}
	host.ConfigureApps(hostd.AppConfig{
		AppsDir:       appsDir,
		Runtime:       apps.NewDockerRuntime(compose, apps.DefaultDockerSocket),
		CatalogueKeys: catalogue.TrustedKeys(),
	})
}

// fakeRuntime keeps --fake mode completely isolated from host Docker.
type fakeRuntime struct {
	mu      sync.Mutex
	running map[string]bool
}

func (f *fakeRuntime) Ping(context.Context) error               { return nil }
func (f *fakeRuntime) DataRoot(context.Context) (string, error) { return "", nil }
func (f *fakeRuntime) Containers(_ context.Context, project string) ([]apps.ContainerStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	running, ok := f.running[project]
	if !ok {
		return nil, nil
	}
	state := "exited"
	if running {
		state = "running"
	}
	return []apps.ContainerStatus{{Service: project, State: state, Status: state}}, nil
}
func (f *fakeRuntime) Pull(context.Context, string, string, string) error { return nil }
func (f *fakeRuntime) Up(_ context.Context, _, project, _ string, _ bool) error {
	f.mu.Lock()
	f.running[project] = true
	f.mu.Unlock()
	return nil
}

func (f *fakeRuntime) Stop(_ context.Context, _, project, _ string) error {
	f.mu.Lock()
	f.running[project] = false
	f.mu.Unlock()
	return nil
}

func (f *fakeRuntime) Start(_ context.Context, _, project, _ string) error {
	f.mu.Lock()
	f.running[project] = true
	f.mu.Unlock()
	return nil
}

func (f *fakeRuntime) RemoveImage(context.Context, string) error { return nil }

func (f *fakeRuntime) Down(_ context.Context, _, project, _ string, _ bool) error {
	f.mu.Lock()
	delete(f.running, project)
	f.mu.Unlock()
	return nil
}

// HealthCheck fails for the version of the test website that is broken.
func (f *fakeRuntime) HealthCheck(ctx context.Context, _ uint16, path string) error {
	if path != "/upload/broken" {
		return nil
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second): // for everybody who wants to see "Updating"
	}
	return apps.ErrHealthCheckFailed
}

// ensureAppsDirRoot normalizes an existing apps directory to root:root 0700
// by opening it directly (avoiding mkdir on the read-only ProtectSystem=strict
// parent /var/lib/acasa, which returns EROFS before EEXIST), falling back to
// release.MakeFolder only when the directory does not exist yet.
func ensureAppsDirRoot(path string) error {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY, 0) //nolint:gosec // root-owned apps dir
	if errors.Is(err, fs.ErrNotExist) {
		return release.MakeFolder(path, 0o700, 0, 0)
	}
	if err != nil {
		return err
	}
	return errors.Join(f.Chown(0, 0), f.Chmod(0o700), f.Close())
}

// printSetupCode is for the installer, which has made the folder.
func printSetupCode(w io.Writer, dir string) error {
	if dir == "" {
		return errors.New("--dir is required")
	}
	code, err := hostd.CreateSetupCode(dir)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, code)
	return err
}

// prepareFake does what the installer does on a real server.
func prepareFake(dir string) error {
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return printSetupCode(os.Stderr, dir)
}
