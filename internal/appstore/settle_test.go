package appstore

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/appstore/storetest"
	"github.com/acasaorg/acasa/internal/gateway"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/jobs"
)

func (b *bench) door(want string) {
	b.Helper()
	if got := b.gate.Door(kuma); got != want {
		b.Errorf("the door is %s, want %s", got, want)
	}
}

func TestTheDoorFollowsTheApp(t *testing.T) {
	b := newBench(t)
	b.want("", "install")(b.do(JobInstall))
	b.door("open")
	b.want("", "stop")(b.do(JobStop))
	b.door("closed")
	b.want("", "start")(b.do(JobStart))
	b.door("open")
	b.host.Fail("stop", storetest.Refuse("CONTAINER_STOP_FAILED"))
	b.want("app_stop_failed", "stop")(b.do(JobStop))
	b.door("open") // it still runs
	b.want("", "remove")(b.do(JobRemove))
	b.door("none")

	// An app runs, and the gateway couldn't take it. "Start" does only what is missing.
	b.gate.Err = gateway.ErrNoPort
	b.want("app_no_port", "start")(b.do(JobInstall))
	b.door("none")
	b.gate.Err = nil
	b.want("")(b.do(JobStart))
	b.door("open")
}

// The gateway couldn't write that the app is gone. Installing it again must not
// give it back to the members who had it.
func TestNobodyKeepsAnAppThatWasGone(t *testing.T) {
	b := newBench(t)
	b.want("", "install")(b.do(JobInstall))
	b.gate.Err = errors.New("the disk is full")
	if code := b.do(JobRemove); code == "" {
		t.Error("it is gone, but the gateway still has it")
	}
	b.want("", "remove")("")
	b.door("closed")
	if code := b.do(JobInstall); code == "" {
		t.Error("it opens with the old rights")
	}
	b.want("")("")
	b.gate.Err = nil
	b.want("", "start")(b.do(JobInstall))
	b.door("open")
}

func TestAnAppThatDoesNotStopStaysOpen(t *testing.T) {
	b := newBench(t)
	b.want("", "install")(b.do(JobInstall))
	b.host.Put(&hostdv1.GetAppResponse{AppId: kuma, Version: "2.5.13", EverFinished: true, State: hostdv1.AppState_APP_STATE_DOCKER_UNAVAILABLE})
	for _, kind := range []string{JobStop, JobRemove} {
		b.host.Fail(strings.TrimSuffix(kind, "-app"), storetest.Refuse("DOCKER_UNAVAILABLE"))
		b.want("docker_unavailable", strings.TrimSuffix(kind, "-app"))(b.do(kind))
		b.door("open")
	}
}

// acasad stopped after acasa-hostd had removed the app, and before the gateway knew.
func TestARightEndsWithTheApp(t *testing.T) {
	b := newBench(t)
	b.want("", "install")(b.do(JobInstall))
	b.host.Put(&hostdv1.GetAppResponse{AppId: kuma, Version: "2.5.13", EverFinished: true, Removed: true, State: hostdv1.AppState_APP_STATE_REMOVED})
	b.want("")(b.do(JobRemove))
	b.door("none")
}

func TestSettleAfterAPowerCut(t *testing.T) {
	b := newBench(t)
	running := &hostdv1.GetAppResponse{AppId: kuma, Version: "2.5.13", EverFinished: true, State: hostdv1.AppState_APP_STATE_RUNNING, HostPort: storetest.Port}
	b.host.Put(&hostdv1.GetAppResponse{AppId: kuma, Version: "2.5.13", EverFinished: true, State: hostdv1.AppState_APP_STATE_DOCKER_UNAVAILABLE})
	b.host.Fail("list", status.Error(codes.Unavailable, "later"))
	if b.settleAll(t.Context()) {
		t.Error("ready without acasa-hostd")
	}
	if b.settleAll(t.Context()) {
		t.Error("ready without Docker")
	}
	b.door("none")
	b.host.Put(running)

	lock := b.lockOf(kuma)
	lock.Lock()
	if !b.settleAll(t.Context()) {
		t.Error("waits for a job")
	}
	b.door("none")
	lock.Unlock()

	b.Settle(t.Context())
	b.door("open")
	b.want("")("") // it changed nothing at acasa-hostd
}

func TestSettleForgetsAnAppThatIsGone(t *testing.T) {
	b := newBench(t)
	if _, err := b.gate.Add(t.Context(), kuma, netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), storetest.Port)); err != nil {
		t.Fatal(err)
	}
	b.door("closed")
	b.Settle(t.Context())
	b.door("none")
}

func TestDockerMayStartLater(t *testing.T) {
	b := newBench(t)
	b.dockerLate = time.Hour
	b.host.Fail("install", storetest.Refuse("DOCKER_UNAVAILABLE"))
	b.want("", "install", "install")(b.do(JobInstall))
}

func TestDeleteNeedsAProof(t *testing.T) {
	b := newBench(t)
	b.want("", "install")(b.do(JobInstall))
	var asked string
	prove := func(err error) func(*hostdv1.MakePlanRequest) error {
		return func(plan *hostdv1.MakePlanRequest) error {
			asked = plan.GetDeleteApp().GetAppId()
			return err
		}
	}
	if _, err := b.Delete(t.Context(), kuma, "", prove(accounts.ErrWrongPassword)); !errors.Is(err, accounts.ErrWrongPassword) || asked != kuma {
		t.Errorf("got %v for %q", err, asked)
	}
	b.want("")("")
	b.door("open")

	deletes := func() string {
		t.Helper()
		if _, err := b.Delete(t.Context(), kuma, "", prove(nil)); err != nil {
			t.Fatal(err)
		}
		return b.end()
	}
	// After a restart, acasa-hostd doesn't know the approval any more.
	b.host.Fail("delete", storetest.Refuse("NOT_APPROVED"))
	b.want("app_delete_again", "delete")(deletes())
	b.door("open")
	b.want("", "delete")(deletes())
	b.door("none")
	b.want("")(deletes()) // nothing is left to do
}

func TestNoProofWhileSomethingRuns(t *testing.T) {
	b := newBench(t)
	for range 1000 {
		b.host.Fail("install", storetest.Refuse("BUSY"))
	}
	if _, err := b.Do(t.Context(), JobInstall, kuma, ""); err != nil {
		t.Fatal(err)
	}
	_, err := b.Delete(t.Context(), kuma, "", func(*hostdv1.MakePlanRequest) error {
		t.Error("asks for a password")
		return nil
	})
	if !errors.Is(err, ErrBusy) {
		t.Errorf("got %v", err)
	}
	b.end()
}

// While Delete is confirming the admin password, no other job may start for
// the same app and strand a live 15-minute deletion approval in acasa-hostd.
func TestDeleteSerializesWithConcurrentJob(t *testing.T) {
	b := newBench(t)
	b.want("", "install")(b.do(JobInstall))
	inProve := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := b.Delete(t.Context(), kuma, "", func(*hostdv1.MakePlanRequest) error {
			close(inProve)
			<-release
			return nil
		})
		done <- err
	}()
	<-inProve
	if _, err := b.Do(t.Context(), JobStop, kuma, ""); !errors.Is(err, ErrBusy) {
		t.Errorf("concurrent Do during Delete prove: got %v, want ErrBusy", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("Delete returned %v", err)
	}
	b.want("", "delete")(b.end())
	b.door("none")
}

// When acasad stops in the middle of stopping or removing an app, behindDoor
// must keep the door closed in SQLite so a restart does not let visitors back in.
func TestBehindDoorStaysClosedOnCancel(t *testing.T) {
	b := newBench(t)
	b.want("", "install")(b.do(JobInstall))
	ctx, cancel := context.WithCancel(t.Context())
	err := b.behindDoor(ctx, kuma, func() error {
		cancel()
		return context.Canceled
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
	b.door("closed")
}

// If another program temporarily holds the app's port (NoPort) while its door
// is open in SQLite, a failed stop must keep the door open in SQLite.
func TestBehindDoorRestoresOpenWhenPortTaken(t *testing.T) {
	b := newBench(t)
	b.want("", "install")(b.do(JobInstall))
	b.gate.NoPort = true
	b.host.Put(&hostdv1.GetAppResponse{AppId: kuma, Version: "2.5.13", EverFinished: true, State: hostdv1.AppState_APP_STATE_DOCKER_UNAVAILABLE})
	b.host.Fail("stop", storetest.Refuse("DOCKER_UNAVAILABLE"))
	b.want("docker_unavailable", "stop")(b.do(JobStop))
	b.door("open")
}

// end waits for the newest job and returns its error code.
func (b *bench) end() string {
	b.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		now, err := b.Jobs(b.Context())
		if err != nil {
			b.Fatal(err)
		}
		if got := now[kuma]; got.State != jobs.Running {
			if (got.State == jobs.Done) != (got.ErrorCode == "") {
				b.Fatalf("got %+v", got)
			}
			return got.ErrorCode
		}
	}
	b.Fatal("the job doesn't end")
	return ""
}
