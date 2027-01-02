package appstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/appstore/storetest"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

const (
	running   = hostdv1.AppState_APP_STATE_RUNNING
	updating  = hostdv1.AppState_APP_STATE_UPDATING
	restoring = hostdv1.AppState_APP_STATE_RESTORING
	stuck     = hostdv1.AppState_APP_STATE_UPDATE_STUCK
	open      = hostdv1.AppUpdateResult_APP_UPDATE_RESULT_UNSPECIFIED
	worked    = hostdv1.AppUpdateResult_APP_UPDATE_RESULT_UPDATED
	returned  = hostdv1.AppUpdateResult_APP_UPDATE_RESULT_RETURNED
)

// offered is a server on which an app runs that has a newer version.
func offered(t *testing.T) (*bench, *[]LastUpdate) {
	b := newBench(t)
	b.want("", "install")(b.do(JobInstall))
	if _, err := b.Do(t.Context(), JobUpdate, kuma, ""); !errors.Is(err, ErrNoUpdate) {
		t.Errorf("the newest version can be updated: %v", err)
	}
	b.site.Sign(t, 2, b.now, map[string]string{kuma: "2.6.0"})
	b.now = b.now.Add(time.Hour)
	var warned []LastUpdate
	b.UseWarn(func(_ context.Context, _ string, last LastUpdate) { warned = append(warned, last) })
	return b, &warned
}

func TestUpdate(t *testing.T) {
	b, warned := offered(t)
	b.host.OnUpdate = func(from, to string) error {
		b.door("closed")
		b.host.Updated(kuma, from, to, open, updating)
		if b.settleAll(t.Context()) {
			t.Error("ready during an update")
		}
		b.door("closed")
		b.host.Updated(kuma, from, to, worked, running)
		return nil
	}
	b.want("", "prepare", "update")(b.do(JobUpdate))
	b.door("open")
	if all, err := b.Apps(t.Context()); err != nil || all[kuma].Version != "2.6.0" || !all[kuma].LastUpdate.Worked || len(*warned) > 0 {
		t.Errorf("got %+v, %v and the alerts %v", all, err, *warned)
	}
}

func TestAnUpdateThatGoesBack(t *testing.T) {
	b, warned := offered(t)
	b.host.OnUpdate = func(from, to string) error { b.host.Updated(kuma, from, to, returned, running); return nil }
	b.want("app_update_failed", "prepare", "update")(b.do(JobUpdate))
	b.door("open")
	if len(*warned) != 1 || (*warned)[0].Reason != "app_unhealthy" || (*warned)[0].From != "2.5.13" {
		t.Errorf("the alerts are %+v", *warned)
	}

	// The next press tries again, and now not even the old version starts.
	b.host.OnUpdate = func(from, to string) error {
		b.host.Updated(kuma, from, to, open, stuck)
		app := &hostdv1.GetAppResponse{AppId: kuma, Version: from, EverFinished: true, State: stuck, LastUpdate: &hostdv1.AppUpdate{Id: "second", FromVersion: from, ToVersion: to}}
		b.host.Put(app)
		return storetest.Refuse("HEALTH_CHECK_FAILED")
	}
	b.want("app_update_stuck", "prepare", "update")(b.do(JobUpdate))
	b.door("closed")
	if len(*warned) != 2 || !(*warned)[1].Ended.IsZero() {
		t.Errorf("the alerts are %+v", *warned)
	}
	b.want("", "start")(b.do(JobStart))
	b.door("open")
}

func TestAnUpdateThatNeverBegins(t *testing.T) {
	b, _ := offered(t)
	b.host.Fail("prepare", storetest.Refuse("NO_SPACE"))
	b.want("no_space", "prepare")(b.do(JobUpdate))
	b.door("open")
	b.gate.Stays = errors.New("somebody is inside")
	b.want("app_in_use", "prepare")(b.do(JobUpdate))
	b.gate.Stays = nil
	b.door("open")
	b.host.Fail("update", storetest.Refuse("NO_SPACE"))
	b.want("no_space", "prepare", "update")(b.do(JobUpdate))
	b.door("open")
}

// acasa-hostd stops in the middle, and ends the update after its start. Then there is
// no second one.
func TestAnUpdateIsNeverRepeated(t *testing.T) {
	for _, result := range []hostdv1.AppUpdateResult{worked, returned} {
		b, _ := offered(t)
		b.host.OnUpdate = func(from, to string) error {
			b.host.Updated(kuma, from, to, open, updating)
			b.host.Fail("list", status.Error(codes.Unavailable, "gone"))
			go func() {
				time.Sleep(20 * time.Millisecond)
				b.host.Updated(kuma, from, to, result, running)
			}()
			return status.Error(codes.Unavailable, "gone")
		}
		code := ""
		if result == returned {
			code = "app_update_failed"
		}
		b.want(code, "prepare", "update")(b.do(JobUpdate))
		b.door("open")
	}
}

// acasa-hostd is away for longer than a job waits. The door opens later all the same.
func TestTheDoorOpensLater(t *testing.T) {
	b, _ := offered(t)
	b.hostGone = 0
	gone := status.Error(codes.Unavailable, "gone")
	b.host.OnUpdate = func(from, to string) error {
		b.host.Updated(kuma, from, to, worked, running)
		b.host.Fail("list", gone, gone, gone)
		return gone
	}
	b.want("host_unavailable", "prepare", "update")(b.do(JobUpdate))
	b.door("closed")
	select {
	case <-b.again:
		b.Settle(t.Context())
	default:
		t.Error("nobody looks again")
	}
	b.door("open")
}

// The new version restarts itself after its check, or Docker goes away. The door is
// open again when the app is.
func TestTheDoorOpensAfterEveryUpdate(t *testing.T) {
	for _, state := range []hostdv1.AppState{hostdv1.AppState_APP_STATE_STOPPED, hostdv1.AppState_APP_STATE_DOCKER_UNAVAILABLE} {
		b, _ := offered(t)
		b.host.OnUpdate = func(from, to string) error { b.host.Updated(kuma, from, to, worked, state); return nil }
		b.want("", "prepare", "update")(b.do(JobUpdate))
		b.door("open")
	}
	b, _ := offered(t)
	b.host.OnUpdate = func(_, _ string) error {
		b.host.Put(&hostdv1.GetAppResponse{AppId: kuma, Version: "2.5.13", EverFinished: true, State: hostdv1.AppState_APP_STATE_DOCKER_UNAVAILABLE})
		return storetest.Refuse("NO_SPACE")
	}
	b.want("no_space", "prepare", "update")(b.do(JobUpdate))
	b.door("open")
}

// The job is gone when the update ends. The admins hear of it all the same, and only once.
func TestTheWarningComesLater(t *testing.T) {
	b, warned := offered(t)
	b.hostGone = 0
	gone := status.Error(codes.Unavailable, "gone")
	b.host.OnUpdate = func(from, to string) error {
		b.host.Updated(kuma, from, to, open, stuck)
		b.host.Fail("list", gone, gone, gone)
		return gone
	}
	b.want("host_unavailable", "prepare", "update")(b.do(JobUpdate))
	for range 2 {
		b.settleAll(t.Context())
		b.door("closed")
	}
	b.host.Updated(kuma, "2.5.13", "2.6.0", returned, running)
	if !b.settleAll(t.Context()) {
		t.Error("still not ready")
	}
	b.door("open")
	if len(*warned) != 1 {
		t.Errorf("the alerts are %+v", *warned)
	}
}

// After a restore, acasad starts before the app is back. Its members must stay.
func TestAnAppFromABackup(t *testing.T) {
	b, _ := offered(t)
	b.host.Put(&hostdv1.GetAppResponse{AppId: kuma, Version: "2.5.13", State: restoring, EverFinished: true})
	if b.settleAll(t.Context()) {
		t.Error("ready before the app is back")
	}
	b.door("closed")
	if all, err := b.Apps(t.Context()); err != nil || all[kuma].State != StateRestoring || !all[kuma].Installed() {
		t.Errorf("got %+v, %v", all, err)
	}
	// It fails, and Docker starts it again.
	b.host.Put(&hostdv1.GetAppResponse{
		AppId: kuma, Version: "2.5.13", State: hostdv1.AppState_APP_STATE_STOPPED, EverFinished: true,
		Containers: []*hostdv1.AppContainer{{Service: "app", State: "restarting"}},
	})
	if b.settleAll(t.Context()) {
		t.Error("nobody would open the door later")
	}
	b.host.Put(&hostdv1.GetAppResponse{AppId: kuma, Version: "2.5.13", State: running, EverFinished: true, HostPort: storetest.Port})
	if !b.settleAll(t.Context()) {
		t.Error("it isn't ready")
	}
	b.door("open")
}
