package appstore

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/appstore/storetest"
	"github.com/acasaorg/acasa/internal/catalogue/testsign"
	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/jobs"
	"github.com/acasaorg/acasa/internal/live"
)

const kuma = "uptime-kuma"

type bench struct {
	*testing.T
	host *storetest.Host
	site *storetest.Site
	now  time.Time
	*Runner
}

func newBench(t *testing.T) *bench {
	t.Helper()
	d, err := database.Open(t.Context(), filepath.Join(t.TempDir(), "acasa.db"), db.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	b := &bench{T: t, host: &storetest.Host{}, now: time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)}
	b.site = storetest.NewSite(t, b.now, map[string]string{kuma: "2.5.13"})
	hub := &live.Hub{}
	b.Runner = NewRunner(b.host, b.site.Source(), testsign.TrustedKeys(), hub)
	b.Runner.now = func() time.Time { return b.now }
	b.pause, b.patience, b.hostGone = time.Millisecond, 200*time.Millisecond, 100*time.Millisecond
	work := jobs.New(d, hub, b.Kinds()...)
	t.Cleanup(work.Close)
	b.UseJobs(work)
	return b
}

// do returns the error code of the finished job.
func (b *bench) do(kind string) string {
	b.Helper()
	job, err := b.Do(b.Context(), kind, kuma, "")
	if err != nil {
		b.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		now, err := b.Jobs(b.Context())
		if err != nil {
			b.Fatal(err)
		}
		if got := now[kuma]; got.ID == job.ID && got.State != jobs.Running {
			if (got.State == jobs.Done) != (got.ErrorCode == "") {
				b.Fatalf("got %+v", got)
			}
			return got.ErrorCode
		}
	}
	b.Fatal("the job doesn't end")
	return ""
}

func (b *bench) want(code string, calls ...string) func(string) {
	b.Helper()
	return func(got string) {
		b.Helper()
		if did := b.host.Calls(); got != code || !slices.Equal(did, calls) {
			b.Errorf("got %q and %v, want %q and %v", got, did, code, calls)
		}
	}
}

func (b *bench) state(want State) {
	b.Helper()
	all, err := b.Apps(b.Context())
	if err != nil || all[kuma].State != want {
		b.Errorf("got %q (%v), want %q", all[kuma].State, err, want)
	}
}

func TestTheLifeOfAnApp(t *testing.T) {
	b := newBench(t)
	b.want("", "install")(b.do(JobInstall))
	b.state(StateRunning)
	b.want("")(b.do(JobInstall)) // a second time changes nothing
	b.want("")(b.do(JobStart))
	b.want("", "stop")(b.do(JobStop))
	b.state(StateStopped)
	b.want("", "start")(b.do(JobStart))
	b.want("", "remove")(b.do(JobRemove))
	b.state(StateRemoved)
	b.want("")(b.do(JobRemove))
	b.want("")(b.do(JobStop))
	b.want("app_not_installed")(b.do(JobStart)) // an old page must not bring it back

	// Its data is kept, so the same version comes back, also without the website
	// and when a newer version is out.
	b.site.Sign(t, 2, b.now, map[string]string{kuma: "3.0.0"})
	b.now = b.now.Add(time.Hour)
	b.want("", "start")(b.do(JobInstall))
	all, _ := b.Apps(t.Context())
	if all[kuma].Version != "2.5.13" {
		t.Errorf("the data is now used by %s", all[kuma].Version)
	}
}

func TestReinstallWithoutTheImage(t *testing.T) {
	b := newBench(t)
	b.host.Put(&hostdv1.GetAppResponse{AppId: kuma, Version: "2.5.13", EverFinished: true, Removed: true, State: hostdv1.AppState_APP_STATE_REMOVED})
	b.host.Fail("start", storetest.Refuse("CONTAINER_START_FAILED"))
	b.want("", "start", "install")(b.do(JobInstall))
}

// The container runs, but acasa-hostd stopped before it wrote that down.
func TestAnAppThatCameBackHalf(t *testing.T) {
	half := &hostdv1.GetAppResponse{AppId: kuma, Version: "2.5.13", EverFinished: true, Removed: true, State: hostdv1.AppState_APP_STATE_RUNNING}
	b := newBench(t)
	b.host.Put(half)
	b.want("", "start")(b.do(JobInstall))
	all, err := b.Apps(t.Context())
	if err != nil || !all[kuma].Installed() {
		t.Errorf("got %+v, %v", all[kuma], err)
	}
	b.host.Put(half)
	b.want("", "stop")(b.do(JobStop))
}

// The time that a long step took before doesn't count.
func TestTheHostComesBack(t *testing.T) {
	b := newBench(t)
	b.hostGone = 50 * time.Millisecond
	b.host.Slow = 100 * time.Millisecond
	b.host.Fail("install", status.Error(codes.Unavailable, "gone"))
	b.want("", "install", "install")(b.do(JobInstall))
}

func TestBusyIsNoFailure(t *testing.T) {
	b := newBench(t)
	b.host.Fail("install", storetest.Refuse("BUSY"), storetest.Refuse("UPDATE_OPEN"), status.Error(codes.Unavailable, "gone"))
	b.want("", "install", "install", "install", "install")(b.do(JobInstall))

	for range 1000 {
		b.host.Fail("stop", storetest.Refuse("BUSY"))
	}
	if got := b.do(JobStop); got != "app_busy" {
		t.Errorf("got %q", got)
	}
}

func TestWhatGoesWrongHasAWord(t *testing.T) {
	b := newBench(t)
	for reason, want := range map[string]string{
		"NO_SPACE": "no_space", "DOCKER_UNAVAILABLE": "docker_unavailable", "HEALTH_CHECK_FAILED": "app_unhealthy",
		"IMAGE_PULL_FAILED": "app_download_failed", "VERSION_BLOCKED": "app_blocked", "COMPOSE_EXCEPTION": "app_unsafe",
		"COMPOSE_PORT": "app_no_port", "AUDIT_LOG_BROKEN": "audit_log_broken",
	} {
		b.host.Fail("install", storetest.Refuse(reason))
		b.want(want, "install")(b.do(JobInstall))
	}
}

func TestOnlySignedFilesReachTheHost(t *testing.T) {
	b := newBench(t)
	b.site.Set("/apps/"+kuma+"/2.5.13/compose.yaml", []byte("services: {}\n"))
	b.want("app_untrusted")(b.do(JobInstall))
	b.site.Set("/apps/"+kuma+"/2.5.13/compose.yaml", nil)
	b.want("app_list_unreachable")(b.do(JobInstall))
}

func TestWhatIsOffered(t *testing.T) {
	b := newBench(t)
	offered := func(want Offers, apps int) {
		t.Helper()
		b.now = b.now.Add(11 * time.Minute)
		if got, how := b.Offered(t.Context(), 10*time.Second); how != want || len(got) != apps {
			t.Errorf("got %v %s, want %d %s", got, how, apps, want)
		}
	}
	good := b.now
	offered(OffersReady, 1)
	b.site.Set("/apps/index.json", []byte(`{}`))
	offered(OffersReady, 1) // the last good one stays
	b.now = good.Add(8 * 24 * time.Hour)
	offered(OffersExpired, 0) // but not for ever
	if _, err := b.Do(t.Context(), JobInstall, kuma, ""); !errors.Is(err, ErrListExpired) {
		t.Errorf("got %v", err)
	}

	empty := NewRunner(b.host, channel.Source{}, testsign.TrustedKeys(), &live.Hub{})
	if _, how := empty.Offered(t.Context(), time.Second); how != OffersNone {
		t.Errorf("got %s", how)
	}
	gone := newBench(t)
	gone.site.Set("/apps/index.json", nil)
	if _, how := gone.Offered(t.Context(), 10*time.Second); how != OffersUnreachable {
		t.Errorf("got %s", how)
	}
	if _, err := gone.Do(t.Context(), JobInstall, kuma, ""); !errors.Is(err, ErrListUnreachable) {
		t.Errorf("got %v", err)
	}
	fake := newBench(t)
	fake.site.Set("/apps/index.json", []byte(`{}`))
	if _, how := fake.Offered(t.Context(), 10*time.Second); how != OffersUntrusted {
		t.Errorf("got %s", how)
	}
}

func TestOnlyKnownAppsGetAJob(t *testing.T) {
	b := newBench(t)
	for _, id := range []string{"", "../etc", "No", "a/b"} {
		if _, err := b.Do(t.Context(), JobStop, id, ""); !errors.Is(err, ErrNotFound) {
			t.Errorf("%q: got %v", id, err)
		}
	}
	if _, err := b.Do(t.Context(), JobInstall, "unknown-app", ""); !errors.Is(err, ErrNotAvailable) {
		t.Errorf("got %v", err)
	}
	b.host.Fail("list", status.Error(codes.Unavailable, "gone"))
	var code *Error
	if _, err := b.Do(t.Context(), JobInstall, kuma, ""); !errors.As(err, &code) || code.Code != "host_unavailable" {
		t.Errorf("got %v", err)
	}
}
