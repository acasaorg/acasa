// Command acasad faces the network: API and web interface. It has no root
// rights and no access to the Docker socket.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/activity"
	"github.com/acasaorg/acasa/internal/api"
	"github.com/acasaorg/acasa/internal/appstore"
	"github.com/acasaorg/acasa/internal/backup/dbcopy"
	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/doctor"
	"github.com/acasaorg/acasa/internal/gateway"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/jobs"
	"github.com/acasaorg/acasa/internal/live"
	"github.com/acasaorg/acasa/internal/mcp"
	"github.com/acasaorg/acasa/internal/metrics"
	"github.com/acasaorg/acasa/internal/network"
	"github.com/acasaorg/acasa/internal/notifications"
	"github.com/acasaorg/acasa/internal/pairing"
	"github.com/acasaorg/acasa/internal/remoteaccess"
	"github.com/acasaorg/acasa/internal/selfupdate"
	"github.com/acasaorg/acasa/internal/service"
	"github.com/acasaorg/acasa/internal/settings"
	"github.com/acasaorg/acasa/internal/storage"
	"github.com/acasaorg/acasa/web"
)

func main() {
	var o options
	flag.StringVar(&o.listen, "listen", "127.0.0.1:8080", "address to listen on, unless systemd passes a port")
	flag.StringVar(&o.database, "database", "", "file with accounts and settings, created when missing")
	flag.StringVar(&o.fronts, "fronts", "/run/acasad", "folder of acasad for the sockets to which remote access brings visitors")
	flag.StringVar(&o.hostSocket, "host-socket", "", "Unix socket of acasa-hostd")
	flag.StringVar(&o.releases, "releases", "", "website to look for new versions, instead of the one that this version knows. For tests")
	copyTo := flag.String("copy-database", "", "copy the database to this new file, and stop")
	flag.BoolVar(&o.fake, "fake", false, "development mode: shows example disks instead of this computer's")
	sendCopy := flag.Bool("send-copy", false, "write a copy of the database to the output, and stop")
	prepareCopy := flag.Bool("prepare-copy", false, "read a database from the input, prepare it for this version, write it to the output, and stop")
	size := flag.Int64("database-size", 0, "with prepare-copy: so many bytes are the database, and its -wal follows")
	flag.Parse()

	ctx, stop := service.Context()
	defer stop()
	start := run
	switch {
	case *copyTo != "":
		start = func(ctx context.Context, o options) error { return copyDatabase(ctx, o.database, *copyTo) }
	case *sendCopy:
		start = func(ctx context.Context, o options) error { return dbcopy.Send(ctx, o.database, os.Stdout) }
	case *prepareCopy:
		start = func(ctx context.Context, o options) error {
			return dbcopy.Prepare(ctx, o.database, os.Stdin, *size, os.Stdout)
		}
	}
	if err := start(ctx, o); err != nil {
		slog.Error("acasad stopped", "error", err)
		if errors.Is(err, database.ErrNewer) {
			os.Exit(dbcopy.ExitNewer)
		}
		os.Exit(1)
	}
}

type options struct {
	listen, database, hostSocket, releases, fronts string
	fake                                           bool
	ready                                          func()                       // for a test
	monitor                                        notifications.MonitorOptions // for a test
}

func run(ctx context.Context, o options) (err error) {
	if o.database == "" || o.hostSocket == "" {
		return errors.New("--database and --host-socket are required")
	}
	measurements := filepath.Join(filepath.Dir(o.database), "metrics.db")
	if filepath.Base(o.database) == filepath.Base(measurements) {
		return errors.New("--database must not be metrics.db, which is for the measurements beside it")
	}
	store, err := database.Open(ctx, o.database, db.Migrations())
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, store.Close()) }()

	socket, err := filepath.Abs(o.hostSocket)
	if err != nil {
		return err
	}
	// This doesn't connect yet, so acasad also starts without acasa-hostd. The
	// socket's folder and group protect it, not a certificate.
	host, err := grpc.NewClient("unix:"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer func() { _ = host.Close() }()
	hub := &live.Hub{}
	absDB, err := filepath.Abs(o.database)
	if err != nil {
		absDB = o.database
	}
	dataDir := filepath.Dir(absDB)
	if filepath.Base(dataDir) == "core" {
		dataDir = filepath.Dir(dataDir)
	}
	source := channel.Built(brand.Version())
	if o.releases != "" {
		source = channel.At(o.releases)
	}
	people := accounts.New(store, hostdv1.NewHostServiceClient(host))
	news := selfupdate.New(selfupdate.Options{
		DB: store, Hub: hub, Host: hostdv1.NewHostServiceClient(host), Accounts: people,
		Source: source, Installed: brand.Version(), Folder: filepath.Dir(o.database),
	})
	runner := appstore.NewRunner(hostdv1.NewHostServiceClient(host), source, hub)
	work := jobs.New(store, hub, append(runner.Kinds(), news.Kind())...)
	runner.UseJobs(work)
	storeSvc, err := appstore.New(store)
	if err != nil {
		return err
	}
	var features api.Services
	pages := sync.OnceValue(func() http.Handler { return routes(features) }) // once they are all there
	var raConnector remoteaccess.Connector
	var provision remoteaccess.ControlPlaneProvisioner
	if o.fake {
		raConnector = remoteaccess.NewFakeConnector()
		// On a real server, Headscale would need a public address that acasa can't give it yet.
		provision = func(ctx context.Context, serverURL, baseDomain string, headplaneEnabled bool) error {
			hp := "false"
			if headplaneEnabled {
				hp = "true"
			}
			envText := fmt.Sprintf("HEADSCALE_SERVER_URL=%s\nHEADSCALE_BASE_DOMAIN=%s\nHEADPLANE_ENABLED=%s\nTZ=UTC\n", serverURL, baseDomain, hp)
			_, installErr := storeSvc.InstallFromCatalogue(ctx, "headscale", appstore.InstallInput{
				EnvText: envText,
			})
			if installErr == nil {
				return nil
			}
			var ae *appstore.Error
			if errors.As(installErr, &ae) && ae.Code == appstore.ErrAlreadyInstalled.Code {
				_, _, saveErr := storeSvc.SaveConfig(ctx, "headscale", appstore.ConfigInput{
					EnvText: envText,
				})
				return saveErr
			}
			return installErr
		}
	} else {
		raConnector = remoteaccess.NewKeeper(remoteaccess.KeeperOptions{
			Sockets: filepath.Dir(filepath.Dir(socket)), Fronts: o.fronts,
			Ways: func(ctx context.Context) ([]remoteaccess.Way, error) { return ways(ctx, features.Apps, pages()) },
		})
	}
	raCtrl := remoteaccess.NewController(remoteaccess.ControllerOptions{
		DB:                    store,
		Hub:                   hub,
		Connector:             raConnector,
		ProvisionControlPlane: provision,
	})
	defer func() { err = errors.Join(err, raCtrl.Close()) }()
	specsFn := metrics.ReadSpecs
	if o.fake {
		specsFn = metrics.FakeSpecs
	}
	features = api.Services{
		Accounts:      people,
		BackupsStatus: backupStatus(hostdv1.NewHostServiceClient(host)),
		Activity:      activity.New(work, hostdv1.NewHostServiceClient(host), hub),
		Doctor: doctor.Config{
			DataDir:      dataDir,
			DatabasePath: absDB,
			HostSocket:   socket,
			SelfHealthy:  true,
		},
		Jobs:          work,
		Live:          hub,
		Metrics:       metrics.New(ctx, measurements, hub),
		Network:       network.Inspect,
		Disks:         storage.List,
		Notifications: notifications.New(store, hub),
		RemoteAccess:  raCtrl,
		Settings:      settings.New(store),
		Specs:         specsFn,
		Store:         storeSvc,
		AppRunner:     runner,
		Updates:       news,
	}
	if o.fake {
		features.Disks = storage.Example
	}
	defer func() { err = errors.Join(err, features.Metrics.Close()) }()
	mcpSrv, err := mcp.NewWithDB(ctx, store)
	if err != nil {
		return err
	}
	if err := mcp.RegisterDiagnosticTools(mcpSrv, mcp.DiagnosticDeps{
		Doctor:        features.Doctor,
		Network:       features.Network,
		Metrics:       features.Metrics,
		Activity:      features.Activity,
		Disks:         features.Disks,
		Notifications: features.Notifications,
	}); err != nil {
		return err
	}
	features.MCP = mcpSrv
	hostname, _ := os.Hostname()
	serverCert, certErr := pairing.LoadOrCreateServerCert(filepath.Join(filepath.Dir(absDB), "pairing-certs"), hostname, nil)
	if certErr != nil {
		slog.Warn("device pairing certificate unavailable; starting without QR pairing", "error", certErr)
		pairMgr, err := pairing.NewManagerWithoutCert(store)
		if err != nil {
			return err
		}
		features.Pairing = pairMgr
	} else {
		pairMgr, err := pairing.NewManagerWithDB(store, serverCert)
		if err != nil {
			return err
		}
		features.Pairing = pairMgr
	}
	news.UseJobs(features.Jobs)

	ln, err := service.Inherited()
	if ln == nil && err == nil {
		var lc net.ListenConfig
		ln, err = lc.Listen(ctx, "tcp", o.listen)
	}
	if err != nil {
		return err
	}

	at, err := netip.ParseAddrPort(ln.Addr().String())
	if err != nil {
		return errors.Join(fmt.Errorf("acasad needs a network address, not %s", ln.Addr()), ln.Close())
	}
	features.Apps = gateway.NewService(store, features.Accounts, at)
	people.OnEnd(features.Apps.Recheck)
	if err := features.Apps.LoadSealKey(filepath.Join(filepath.Dir(absDB), "gateway-seal.key")); err != nil {
		return errors.Join(err, ln.Close())
	}

	defer features.Notifications.Close()
	features.Notifications.Resume(ctx)

	ctx, stop := context.WithCancel(ctx)
	var background sync.WaitGroup
	defer background.Wait() // before the database closes
	defer stop()
	monitor := notifications.NewMonitor(features.Notifications, features.Doctor, o.monitor)
	background.Go(func() { features.Accounts.FollowAdmins(ctx) })
	background.Go(func() { features.Activity.Follow(ctx) })
	background.Go(func() { features.Metrics.Run(ctx) })
	background.Go(func() { features.Updates.Run(ctx) })
	background.Go(func() { monitor.Run(ctx) })
	defer features.Apps.Stop()
	features.Apps.Start(ctx) // before the jobs, which may update an app
	features.AppRunner.UseGate(features.Apps)
	features.AppRunner.UseWarn(warnOfUpdate(features.Store, features.Notifications))
	defer features.Jobs.Close()
	features.Jobs.Resume(ctx)
	background.Go(func() { features.AppRunner.KeepSettled(ctx) })
	if err := raCtrl.Resume(ctx); err != nil {
		slog.Error("remote access stays off", "error", err)
	}
	background.Go(func() { <-ctx.Done(); hub.Close() }) // or open pages would delay the stop

	service.Ready()
	slog.Info("acasad is ready", "address", "http://"+ln.Addr().String(), "fake", o.fake)
	if o.ready != nil {
		o.ready()
	}
	return service.ServeHTTP(ctx, ln, pages())
}

// ways are what people can reach through remote access: acasa, and each app on the
// port that it has at home. So the store finds them in the same way.
func ways(ctx context.Context, apps *gateway.Service, pages http.Handler) ([]remoteaccess.Way, error) {
	known, err := apps.List(ctx, accounts.Account{Role: accounts.Admin})
	if err != nil {
		return nil, err
	}
	out := []remoteaccess.Way{{ID: remoteaccess.Home, Name: remoteaccess.Home, Serve: remoteaccess.WhileKnown(pages)}}
	for _, app := range known {
		out = append(out, remoteaccess.Way{
			ID: "app-" + app.ID, Name: app.ID, Port: uint32(app.Port),
			Serve: func(w http.ResponseWriter, r *http.Request, v remoteaccess.Visitor) {
				apps.Through(app.ID, v.Home, func(r *http.Request) (accounts.Peer, error) {
					peer, err := v.Ask(r.Context())
					if err != nil && r.Context().Err() == nil {
						return peer, gateway.ErrNotAllowed
					}
					return peer, err
				}).ServeHTTP(w, r)
			},
		})
	}
	return out, nil
}

// backupStatus asks acasa-hostd, because acasad can't see the backups.
func backupStatus(host hostdv1.HostServiceClient) func(context.Context) (api.BackupStatus, error) {
	return func(ctx context.Context) (api.BackupStatus, error) {
		got, err := host.GetBackupStatus(ctx, &hostdv1.GetBackupStatusRequest{})
		if err != nil || !got.GetSetUp() {
			return api.BackupStatus{State: "not_configured"}, err
		}
		out := api.BackupStatus{State: "healthy", DestinationKind: "local", SnapshotCount: int(got.GetGood())}
		if at := got.GetLastGood(); at != nil {
			last := at.AsTime()
			out.LastVerifiedAt = &last
		}
		switch {
		case got.GetProblem() != "":
			out.State = "failed"
		case got.GetLate():
			out.State = "warning"
		}
		return out, nil
	}
}

// warnOfUpdate tells the admins about an update of an app that didn't work.
func warnOfUpdate(apps *appstore.Service, alerts *notifications.Service) appstore.Warn {
	return func(ctx context.Context, id string, last appstore.LastUpdate) {
		name := id
		if app, ok := apps.CatalogueApp(id); ok {
			name = app.App.Name
		}
		severity, code := notifications.SeverityWarning, "app_update_failed"
		if last.Ended.IsZero() {
			severity, code = notifications.SeverityCritical, "app_update_stuck"
		}
		if _, err := alerts.Notify(ctx, "", severity, code, map[string]string{"name": name, "version": last.To, "old": last.From}); err != nil {
			slog.Error("nobody hears that the update of an app didn't work", "app", id, "error", err)
		}
	}
}

// copyDatabase is for acasa-updater, which has stopped the other acasad. This one
// has no root rights either, because the file could be prepared to do harm.
func copyDatabase(ctx context.Context, path, to string) error {
	store, err := database.Open(ctx, path, db.Migrations())
	if err != nil {
		return err
	}
	return errors.Join(store.Copy(ctx, to), store.Close())
}

func routes(features api.Services) http.Handler {
	mux := http.NewServeMux()
	api.Register(mux, features)
	mux.Handle("/", web.Handler())
	protected := api.Protect(mux)
	if features.MCP == nil {
		return protected
	}
	root := http.NewServeMux()
	root.Handle("/mcp", features.MCP)
	root.Handle("/", protected)
	return root
}
