package appstore

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/catalogue"
	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/gateway"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/jobs"
	"github.com/acasaorg/acasa/internal/live"
)

// The kinds of jobs, one for each thing that can be done with an app.
const (
	JobInstall = "install-app"
	JobStart   = "start-app"
	JobStop    = "stop-app"
	JobRemove  = "remove-app"
	JobDelete  = "delete-app" // with its data
	JobUpdate  = "update-app"

	subjects = "app:"
)

// State says how an app is. Apps treat one that they don't know like StateUnknown.
type State string

// The states. Only the first two and StateUnfinished aren't installed.
const (
	StateNotInstalled State = "not_installed"
	StateRemoved      State = "removed"    // its data is kept
	StateUnfinished   State = "unfinished" // it was never healthy
	StateRunning      State = "running"
	StateStopped      State = "stopped"
	StateDamaged      State = "damaged"
	StateNoDocker     State = "docker_unavailable"
	StateUpdating     State = "updating"
	StateUpdateStuck  State = "update_stuck" // not even the old version starts
	StateRestoring    State = "restoring"    // it comes back from a backup
	StateUnknown      State = "unknown"      // acasa-hostd doesn't answer
)

// Offers says how the signed list of apps is. Without it, nothing new can be installed.
type Offers string

// How the list can be.
const (
	OffersNone        Offers = "not_yet" // this version of acasa trusts no list
	OffersLoading     Offers = "loading"
	OffersReady       Offers = "ready"
	OffersUnreachable Offers = "unreachable"
	OffersUntrusted   Offers = "untrusted"
	OffersExpired     Offers = "expired"
)

// What a person can read about a job that failed. The reason of acasa-hostd is in
// its audit log.
var (
	ErrBusy            = &Error{Code: "app_busy"}
	ErrNotInstalled    = &Error{Code: "app_not_installed"}
	ErrNotAvailable    = &Error{Code: "app_not_available"}
	ErrListUnreachable = &Error{Code: "app_list_unreachable"}
	ErrListUntrusted   = &Error{Code: "app_list_untrusted"}
	ErrListExpired     = &Error{Code: "app_list_expired"}
	// ErrNoUpdate is for an app that doesn't run, or has the newest version.
	ErrNoUpdate     = &Error{Code: "app_no_update"}
	ErrInUse        = &Error{Code: "app_in_use"}
	ErrUpdateFailed = &Error{Code: "app_update_failed"} // and the old version is back
	ErrUpdateStuck  = &Error{Code: "app_update_stuck"}
	// ErrSetupUnavailable answers everything that changes the setup of an app, until
	// acasa really uses such a setup.
	ErrSetupUnavailable = &Error{Code: "app_setup_unavailable"}
)

const (
	// lookTime is longer than acasa-hostd waits for a new look.
	lookTime    = time.Minute
	maxManifest = 64 << 10
	maxCompose  = 32 << 10

	listAge = 10 * time.Minute
)

// App is an app on this server.
type App struct {
	ID           string
	State        State
	Version      string
	EverFinished bool // it was healthy once, so its data may be precious
	Removed      bool
	Port         uint16 // on 127.0.0.1
	InstalledAt  time.Time
	LastUpdate   *LastUpdate // nil without one
	ComesUp      bool        // Docker starts it again and again until it runs
}

// Installed says whether the app counts as installed for a person.
func (a App) Installed() bool {
	return !a.Removed && (a.EverFinished || a.State == StateDamaged)
}

// Runner installs, starts, stops and removes apps. acasa-hostd does the work and
// knows the truth, so nothing about it is saved here.
type Runner struct {
	gate Gate // see settle
	born time.Time
	busy map[string]*sync.Mutex // by app: a job or Settle works on it

	host   hostdv1.HostServiceClient
	source channel.Source
	keys   map[string]ed25519.PublicKey
	hub    *live.Hub
	jobs   *jobs.Service
	now    func() time.Time

	again chan struct{} // the gateway may not match an app. See KeepSettled
	warn  Warn

	pause, patience, hostGone, dockerLate time.Duration // shorter in a test

	// By app, while the door is closed for an update: the last update of which the
	// admins know already. Both need the lock of the app.
	updates map[string]string

	mu       sync.Mutex
	starting map[string]bool // by app: Do or Delete is starting a job
	loading  chan struct{}   // closed when the list that is loaded now is here
	tried    time.Time
	problem  Offers
	signed   *signedList
}

type signedList struct {
	index *catalogue.VerifiedIndex
}

// Changed is the news that an app isn't any more what it was.
type Changed struct{}

// Gate is the gateway, the only way to an app.
type Gate interface {
	Add(ctx context.Context, app string, target netip.AddrPort) (gateway.App, error)
	Open(ctx context.Context, app string) error
	Close(ctx context.Context, app string, within time.Duration) error
	Remove(ctx context.Context, app string, within time.Duration) error
	List(ctx context.Context, who accounts.Account) ([]gateway.App, error)
}

// NewRunner needs UseJobs and UseGate before the first job.
func NewRunner(host hostdv1.HostServiceClient, source channel.Source, keys map[string]ed25519.PublicKey, hub *live.Hub) *Runner {
	return &Runner{
		host: host, source: source, keys: keys, hub: hub, now: time.Now,
		pause: 2 * time.Second, patience: 10 * time.Minute, hostGone: time.Minute, dockerLate: 2 * time.Minute,
		born: time.Now(), busy: map[string]*sync.Mutex{}, starting: map[string]bool{}, updates: map[string]string{},
		again: make(chan struct{}, 1), warn: func(context.Context, string, LastUpdate) {},
	}
}

// Kinds are the jobs. Each finds out itself what is already done, so all of them
// run again after acasad stopped in the middle.
func (r *Runner) Kinds() []jobs.Kind {
	return []jobs.Kind{
		{Name: JobInstall, Again: true, Run: r.runs(r.install)},
		{Name: JobStart, Again: true, Run: r.runs(r.start)},
		{Name: JobStop, Again: true, Run: r.runs(r.stop)},
		{Name: JobRemove, Again: true, Run: r.runs(r.remove)},
		{Name: JobDelete, Again: true, Run: r.runs(r.deleteAll)},
		{Name: JobUpdate, Again: true, Run: r.runs(r.update)},
	}
}

// UseJobs says where the jobs run.
func (r *Runner) UseJobs(j *jobs.Service) { r.jobs = j }

// UseGate says how people reach the apps.
func (r *Runner) UseGate(g Gate) { r.gate = g }

// Apps asks acasa-hostd for every app. An error means that nobody knows.
func (r *Runner) Apps(ctx context.Context) (map[string]App, error) {
	res, err := r.host.ListApps(ctx, &hostdv1.ListAppsRequest{})
	if err != nil {
		return nil, err
	}
	out := make(map[string]App, len(res.GetApps()))
	for _, a := range res.GetApps() {
		out[a.GetAppId()] = fromHost(a)
	}
	return out, nil
}

func fromHost(a *hostdv1.GetAppResponse) App {
	out := App{ID: a.GetAppId(), Version: a.GetVersion(), EverFinished: a.GetEverFinished(), Removed: a.GetRemoved(), State: StateUnknown}
	out.Port = uint16(a.GetHostPort()) //nolint:gosec // acasa-hostd keeps them as uint16
	out.LastUpdate = lastUpdate(a.GetLastUpdate())
	out.ComesUp = slices.ContainsFunc(a.GetContainers(), func(c *hostdv1.AppContainer) bool { return c.GetState() == "restarting" })
	if a.GetInstalledAt() != nil {
		out.InstalledAt = a.GetInstalledAt().AsTime()
	}
	state := a.GetState()
	switch {
	case state == hostdv1.AppState_APP_STATE_DAMAGED:
		out.State = StateDamaged
	case state == hostdv1.AppState_APP_STATE_NOT_INSTALLED:
		out.State = StateNotInstalled
	case state == hostdv1.AppState_APP_STATE_UPDATING:
		out.State = StateUpdating
	case state == hostdv1.AppState_APP_STATE_RESTORING:
		out.State = StateRestoring
	case state == hostdv1.AppState_APP_STATE_UPDATE_STUCK:
		out.State = StateUpdateStuck
	case out.Removed && state != hostdv1.AppState_APP_STATE_RUNNING:
		out.State = StateRemoved
	case !out.EverFinished: // also when a container runs
		out.State = StateUnfinished
	case state == hostdv1.AppState_APP_STATE_RUNNING:
		out.State = StateRunning
	case state == hostdv1.AppState_APP_STATE_STOPPED:
		out.State = StateStopped
	case state == hostdv1.AppState_APP_STATE_DOCKER_UNAVAILABLE:
		out.State = StateNoDocker
	}
	return out
}

// Jobs returns the newest job of each app, by the ID of the app.
func (r *Runner) Jobs(ctx context.Context) (map[string]jobs.Job, error) {
	newest, err := r.jobs.Newest(ctx, subjects)
	if err != nil {
		return nil, err
	}
	out := make(map[string]jobs.Job, len(newest))
	for subject, job := range newest {
		out[strings.TrimPrefix(subject, subjects)] = job
	}
	return out, nil
}

type input struct {
	App     string `json:"app"`
	Version string `json:"version,omitempty"`
	Before  string `json:"before,omitempty"` // the update that had ended before this one
}

func (r *Runner) tryReserve(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.starting[id] {
		return false
	}
	r.starting[id] = true
	return true
}

func (r *Runner) releaseReserve(id string) {
	r.mu.Lock()
	delete(r.starting, id)
	r.mu.Unlock()
}

// Do starts a job for an app. Its name says what to do.
func (r *Runner) Do(ctx context.Context, kind, id, account string) (jobs.Job, error) {
	if len(id) > 64 || !validAppID.MatchString(id) {
		return jobs.Job{}, ErrNotFound
	}
	if !r.tryReserve(id) {
		return jobs.Job{}, ErrBusy
	}
	defer r.releaseReserve(id)
	in := input{App: id}
	if kind == JobUpdate {
		app, err := r.app(ctx, id)
		if err != nil {
			return jobs.Job{}, known(err)
		}
		offered, err := r.newest(ctx, id)
		if err != nil {
			return jobs.Job{}, err
		}
		if in.Version = app.UpdateTo(offered); in.Version == "" {
			return jobs.Job{}, ErrNoUpdate
		}
		if app.LastUpdate != nil {
			in.Before = app.LastUpdate.ID
		}
	}
	if kind == JobInstall {
		app, err := r.app(ctx, id)
		if err != nil {
			return jobs.Job{}, known(err)
		}
		// The data of an app that was healthy once belongs to its version.
		if in.Version = app.Version; !app.EverFinished {
			if in.Version, err = r.newest(ctx, id); err != nil {
				return jobs.Job{}, err
			}
		}
	}
	return r.begin(ctx, kind, account, in)
}

// Delete starts to delete an app with all its data. prove asks acasa-hostd to
// allow that, with the password of an admin.
func (r *Runner) Delete(ctx context.Context, id, account string, prove func(*hostdv1.MakePlanRequest) error) (jobs.Job, error) {
	if len(id) > 64 || !validAppID.MatchString(id) {
		return jobs.Job{}, ErrNotFound
	}
	if !r.tryReserve(id) {
		return jobs.Job{}, ErrBusy
	}
	defer r.releaseReserve(id)
	newest, err := r.Jobs(ctx)
	if err != nil {
		return jobs.Job{}, err
	}
	if newest[id].State == jobs.Running {
		return jobs.Job{}, ErrBusy // before an approval that nobody would use
	}
	if err := prove(&hostdv1.MakePlanRequest{Action: &hostdv1.MakePlanRequest_DeleteApp{DeleteApp: &hostdv1.DeleteApp{AppId: id}}}); err != nil {
		return jobs.Job{}, known(err)
	}
	return r.begin(ctx, JobDelete, account, input{App: id})
}

func (r *Runner) begin(ctx context.Context, kind, account string, in input) (jobs.Job, error) {
	// The browser may be gone already, but the admin has decided.
	job, err := r.jobs.Start(context.WithoutCancel(ctx), kind, subjects+in.App, account, in)
	if errors.Is(err, jobs.ErrBusy) {
		err = ErrBusy
	}
	return job, err
}

func (r *Runner) app(ctx context.Context, id string) (App, error) {
	all, err := r.Apps(ctx)
	if err != nil {
		return App{}, err
	}
	if app, ok := all[id]; ok {
		return app, nil
	}
	return App{ID: id, State: StateNotInstalled}, nil
}

// runs repeats a step while acasa-hostd is busy, for example because it still ends
// the work of an acasad that stopped, or while acasa itself is updated.
func (r *Runner) runs(step func(context.Context, input) error) func(context.Context, *jobs.Work) error {
	return func(ctx context.Context, w *jobs.Work) error {
		var in input
		if err := w.Input(&in); err != nil {
			return err
		}
		defer r.changed()
		lock := r.lockOf(in.App)
		lock.Lock()
		defer lock.Unlock()
		began := time.Now()
		var goneSince time.Time
		for {
			err := step(ctx, in)
			reason := accounts.HostReason(err)
			gone := reason == "" && status.Code(err) == codes.Unavailable
			if !gone {
				goneSince = time.Time{}
			} else if goneSince.IsZero() {
				goneSince = time.Now()
			}
			busy := reason == "BUSY" || reason == "UPDATE_OPEN" || reason == "CANCELED" ||
				reason == "DOCKER_UNAVAILABLE" && time.Since(r.born) < r.dockerLate // both start with the server
			wait := busy && time.Since(began) < r.patience || gone && time.Since(goneSince) < r.hostGone
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !wait {
				late := r.settle(ctx, in.App)
				if late != nil {
					r.settleAgain()
				}
				if err == nil {
					err = late
				}
				var code *Error
				if err = known(err); errors.As(err, &code) {
					slog.Warn("something with an app failed", "app", in.App, "error", err) // with the reason of acasa-hostd
					return &jobs.Error{Code: code.Code}
				}
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(r.pause):
			}
		}
	}
}

func (r *Runner) install(ctx context.Context, in input) error {
	app, err := r.app(ctx, in.App)
	if err != nil {
		return err
	}
	if app.Removed || app.State == StateNotInstalled {
		// The gateway may not know yet that it was gone. Nobody gets it back by that.
		if err := r.gate.Remove(ctx, in.App, leaveWithin); err != nil && !errors.Is(err, accounts.ErrNotFound) {
			return err
		}
	}
	if app.EverFinished {
		if app.State == StateRunning && !app.Removed { // else it came back only half
			return nil
		}
		// Its files are still here. This also works without the internet.
		_, err := r.host.StartApp(ctx, &hostdv1.StartAppRequest{AppId: in.App})
		if accounts.HostReason(err) != "CONTAINER_START_FAILED" {
			return err
		}
		slog.Warn("an app doesn't start again, so its image is downloaded", "app", in.App)
		in.Version = app.Version
	}
	manifest, compose, err := r.release(ctx, in)
	if err != nil {
		return err
	}
	_, err = r.host.InstallApp(ctx, &hostdv1.InstallAppRequest{
		AppId: in.App, Version: in.Version, ManifestJson: manifest, ComposeYaml: compose,
	})
	return err
}

// release loads the files of a version, and compares them with the list.
func (r *Runner) release(ctx context.Context, in input) (manifest, compose []byte, err error) {
	list, err := r.load(ctx)
	if err != nil {
		return nil, nil, err
	}
	folder := "apps/" + in.App + "/" + in.Version + "/"
	if _, err := list.index.LookupRelease(in.App, in.Version); err != nil {
		return nil, nil, err // before anything untrusted is part of an address
	}
	if manifest, err = r.source.Small(ctx, folder+"manifest.json", maxManifest); err != nil {
		return nil, nil, err
	}
	if compose, err = r.source.Small(ctx, folder+"compose.yaml", maxCompose); err != nil {
		return nil, nil, err
	}
	_, _, err = list.index.VerifyReleasePayloads(in.App, in.Version, manifest, compose)
	return manifest, compose, err
}

func (r *Runner) start(ctx context.Context, in input) error {
	app, err := r.app(ctx, in.App)
	switch {
	case err != nil:
		return err
	case app.Removed, app.State == StateNotInstalled: // perhaps the page was old
		return ErrNotInstalled
	case app.State == StateRunning:
		return nil
	}
	_, err = r.host.StartApp(ctx, &hostdv1.StartAppRequest{AppId: in.App})
	return err
}

func (r *Runner) stop(ctx context.Context, in input) error {
	app, err := r.app(ctx, in.App)
	if err != nil || app.State == StateRemoved || app.State == StateNotInstalled {
		return err
	}
	return r.behindDoor(ctx, in.App, func() error {
		_, err := r.host.StopApp(ctx, &hostdv1.StopAppRequest{AppId: in.App})
		return err
	})
}

// remove keeps the data.
func (r *Runner) remove(ctx context.Context, in input) error {
	app, err := r.app(ctx, in.App)
	if err != nil || app.State == StateRemoved || app.State == StateNotInstalled {
		return err
	}
	return r.behindDoor(ctx, in.App, func() error {
		_, err := r.host.RemoveApp(ctx, &hostdv1.RemoveAppRequest{AppId: in.App})
		return err
	})
}

// deleteAll needs the approval of acasa-hostd. See Delete.
func (r *Runner) deleteAll(ctx context.Context, in input) error {
	all, err := r.Apps(ctx)
	if err != nil {
		return err
	}
	if _, ok := all[in.App]; !ok {
		return nil
	}
	return r.behindDoor(ctx, in.App, func() error {
		_, err := r.host.RemoveApp(ctx, &hostdv1.RemoveAppRequest{AppId: in.App, DeleteData: true})
		return err
	})
}

// Offered returns what can be installed, by ID, and how the list is. It waits only
// shortly for a new list, which then arrives in the background.
func (r *Runner) Offered(ctx context.Context, wait time.Duration) (map[string]string, Offers) {
	if !r.source.Known() || len(r.keys) == 0 {
		return nil, OffersNone
	}
	arrived := r.refresh(listAge)
	select {
	case <-arrived:
	case <-time.After(wait):
	case <-ctx.Done():
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.signed == nil {
		if r.loading != nil {
			return nil, OffersLoading
		}
		return nil, r.problem
	}
	if r.signed.index.IsExpired(r.now()) {
		if r.loading != nil {
			return nil, OffersLoading
		}
		return nil, OffersExpired
	}
	return r.signed.index.AllNewest(), OffersReady
}

func (r *Runner) newest(ctx context.Context, id string) (string, error) {
	offered, how := r.Offered(ctx, 30*time.Second)
	if version, ok := offered[id]; ok {
		return version, nil
	}
	switch how {
	case OffersUnreachable, OffersLoading:
		return "", ErrListUnreachable
	case OffersUntrusted:
		return "", ErrListUntrusted
	case OffersExpired:
		return "", ErrListExpired
	}
	return "", ErrNotAvailable
}

// load returns a list that isn't older than a minute, because acasa-hostd may know
// a newer one.
func (r *Runner) load(ctx context.Context) (*signedList, error) {
	if !r.source.Known() || len(r.keys) == 0 {
		return nil, ErrNotAvailable
	}
	select {
	case <-r.refresh(time.Minute):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.signed != nil:
		return r.signed, nil
	case r.problem == OffersUntrusted:
		return nil, ErrListUntrusted
	}
	return nil, ErrListUnreachable
}

// refresh loads the list when the last try is older than this. The channel is
// closed as soon as the list is here or can't be.
func (r *Runner) refresh(age time.Duration) <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.loading != nil {
		return r.loading
	}
	if r.signed == nil {
		age = min(age, 10*time.Second)
	}
	done := make(chan struct{})
	if !r.tried.IsZero() && r.now().Sub(r.tried) < age {
		close(done)
		return done
	}
	r.loading = done
	go func() { // fetch ends by itself
		signed, problem := r.fetch(context.Background())
		r.mu.Lock()
		defer r.mu.Unlock()
		r.tried, r.problem, r.loading = r.now(), problem, nil
		if signed != nil {
			r.signed = signed // else the last good one stays
		}
		close(done)
	}()
	return done
}

func (r *Runner) fetch(ctx context.Context) (*signedList, Offers) {
	ctx, stop := context.WithTimeout(ctx, lookTime)
	defer stop()
	res, err := r.host.GetLists(ctx, &hostdv1.GetListsRequest{Look: true})
	if err != nil || !res.GetApps().GetNewest() {
		slog.Warn("the list of apps can't be loaded", "error", err)
		return nil, OffersUnreachable
	}
	raw := res.GetApps().GetText()
	r.mu.Lock()
	lowest := uint64(1)
	if r.signed != nil {
		lowest = r.signed.index.Sequence()
	}
	r.mu.Unlock()
	index, err := catalogue.VerifyIndexBytes(raw, catalogue.VerifyOptions{TrustedKeys: maps.Clone(r.keys), MinSequence: lowest, Now: r.now})
	if err != nil {
		slog.Warn("the list of apps can't be trusted", "error", err)
		return nil, OffersUntrusted
	}
	return &signedList{index: index}, OffersReady
}

// codesOf are the words for the reasons of acasa-hostd.
var codesOf = map[string]string{
	"APP_DATA_DAMAGED":             "app_damaged",
	"APP_DATA_NOT_COPYABLE":        "app_not_copyable",
	"APP_HAS_PORTS":                "app_no_update",
	"APP_NOT_RUNNING":              "app_not_running",
	"APP_NOT_FOUND":                "app_not_available",
	"APP_NOT_INSTALLED":            "app_not_installed",
	"AUDIT_LOG_BROKEN":             "audit_log_broken",
	"BUSY":                         "app_busy",
	"CANCELED":                     "host_unavailable",
	"LIST_ENDED":                   "app_list_expired",
	"LIST_MISSING":                 "app_list_unreachable",
	"CATALOGUE_EXPIRED":            "app_list_expired",
	"CATALOGUE_INVALID":            "app_list_untrusted",
	"CATALOGUE_ROLLBACK":           "app_list_old",
	"CATALOGUE_UNTRUSTED":          "app_list_untrusted",
	"CONTAINER_REMOVE_FAILED":      "app_remove_failed",
	"CONTAINER_START_FAILED":       "app_start_failed",
	"CONTAINER_STOP_FAILED":        "app_stop_failed",
	"CREDENTIALS_DAMAGED":          "credentials_damaged",
	"DIGEST_MISMATCH":              "app_untrusted",
	"DOCKER_UNAVAILABLE":           "docker_unavailable",
	"EXCEPTION_NOT_ALLOWED":        "app_unsafe",
	"APP_RESTORING":                "app_restoring",
	"HEALTH_CHECK_FAILED":          "app_unhealthy",
	"IMAGE_PULL_FAILED":            "app_download_failed",
	"INTERRUPTED":                  "app_update_interrupted",
	"NO_APP_PORTS":                 "app_no_port",
	"NOT_NEWEST":                   "app_not_available",
	"NOT_APPROVED":                 "app_delete_again",
	"NO_CATALOGUE_KEY":             "app_not_available",
	"NO_SPACE":                     "no_space",
	"UNSUPPORTED_MANIFEST_FEATURE": "app_not_supported",
	"UPDATE_OPEN":                  "updating",
	"UPDATE_STUCK":                 "app_update_stuck",
	"VERSION_BLOCKED":              "app_blocked",
	"VERSION_MISMATCH":             "app_other_version",
}

// codeFor turns a reason of acasa-hostd into a code, or into nothing.
func codeFor(reason string) string {
	code, ok := codesOf[reason]
	switch {
	case ok:
		return code
	case reason == "COMPOSE_FOLDER":
		return "app_damaged"
	case reason == "COMPOSE_PORT":
		return "app_no_port"
	case strings.HasPrefix(reason, "COMPOSE_"):
		return "app_unsafe"
	}
	return ""
}

// known turns an error into one that a person can understand, without any text of
// Docker, Compose or the app.
func known(err error) error {
	reason := accounts.HostReason(err)
	code := codeFor(reason)
	switch {
	case err == nil:
		return nil
	case code != "":
	case reason == "" && status.Code(err) == codes.Unavailable:
		code = accounts.ErrHostDown.Code
	case errors.Is(err, gateway.ErrNoPort):
		code = "app_no_port"
	case errors.Is(err, channel.ErrUnreachable):
		code = ErrListUnreachable.Code
	case errors.Is(err, catalogue.ErrVersionBlocked):
		code = "app_blocked"
	case errors.Is(err, catalogue.ErrAppNotFound):
		code = ErrNotAvailable.Code
	case errors.Is(err, catalogue.ErrExpiredIndex):
		code = ErrListExpired.Code
	case errors.Is(err, catalogue.ErrDigestMismatch), errors.Is(err, catalogue.ErrInvalidManifest):
		code = "app_untrusted"
	default:
		return err
	}
	return fmt.Errorf("%w (%w)", &Error{Code: code}, err)
}
