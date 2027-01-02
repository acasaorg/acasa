package selfupdate

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/jobs"
	"github.com/acasaorg/acasa/internal/release"
)

func (s *server) begin() error {
	_, err := s.Start(s.t.Context(), s.owner, "192.168.1.5", password, "v1.1.0")
	return err
}

// until waits for a state, and returns it.
func (s *server) until(what string, is func(Status) bool) Status {
	s.t.Helper()
	var status Status
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		var err error
		status, err = s.Status(s.t.Context())
		s.ok(err)
		if is(status) {
			return status
		}
	}
	s.t.Fatalf("%s never comes: %+v, job %+v", what, status, status.Job)
	return status
}

func installing(status Status) bool { return status.Job != nil && status.Job.Step == "installing" }

func failed(code string) func(Status) bool {
	return func(status Status) bool {
		return status.Job != nil && status.Job.State == jobs.Failed && status.Job.ErrorCode == code
	}
}

// ends is what acasa-updater writes.
func (s *server) ends(id string, worked bool) {
	s.t.Helper()
	r := release.Result{ID: id, From: installed, To: "v1.1.0", Worked: worked, Time: s.clock}
	if !worked {
		r.Reason = "it hangs"
	}
	s.ok(r.Save(filepath.Join(s.root, "updater")))
}

func (s *server) arrived() {
	s.t.Helper()
	if text, err := os.ReadFile(release.Archive(filepath.Join(s.root, "hostd"), "v1.1.0")); err != nil || !bytes.Equal(text, archive) || s.updates.Load() != 1 {
		s.t.Errorf("%d bytes arrived, %v, and %d updates started", len(text), err, s.updates.Load())
	}
}

func offered(t *testing.T) *server {
	t.Helper()
	s := start(t)
	s.publish(1, nil, version("v1.1.0", 0))
	s.wants(s.look(false), NoProblem, "v1.1.0")
	return s
}

func TestAnUpdateThatWorks(t *testing.T) {
	s := offered(t)
	member := s.Hub.Read("a member", false)
	defer member.Close()
	s.ok(s.begin())
	s.until("the installation", installing)
	s.arrived()
	if err := s.begin(); !errors.Is(err, accounts.ErrUpdating) {
		t.Errorf("twice: %v", err)
	}
	if err := s.Stop(t.Context()); !errors.Is(err, accounts.ErrUpdating) {
		t.Errorf("stopped too late: %v", err)
	}
	events, _, err := member.Next(t.Context())
	if err != nil || len(events) != 1 || events[0].Data != (Updating{Version: "v1.1.0"}) {
		t.Errorf("an open page hears %v, %v", events, err)
	}

	s.restart() // acasad is replaced
	s.until("the installation after a restart", installing)

	// The updater says how it ended, and still cleans up.
	updater := filepath.Join(s.root, "updater")
	journal := release.Journal{ID: "one", From: installed, To: "v1.1.0", Step: release.Asked}
	s.ok(journal.Save(updater))
	s.ends("one", true)
	time.Sleep(3 * pause)
	if status, err := s.Status(t.Context()); err != nil || !installing(status) {
		t.Errorf("it ended too early: %+v, %v", status.Job, err)
	}
	s.ok(journal.Close(updater))
	status := s.until("the end", func(now Status) bool { return now.Job == nil })
	if status.Result == nil || !status.Result.Worked || status.Result.To != "v1.1.0" {
		t.Fatalf("got %+v", status.Result)
	}
	status, err = s.SawResult(t.Context(), status.Result.Number)
	if err != nil || status.Result != nil {
		t.Errorf("it is shown again: %+v, %v", status.Result, err)
	}
}

func TestAnUpdateThatGoesBack(t *testing.T) {
	s := offered(t)
	s.ok(s.begin())
	s.until("the installation", installing)
	reader := s.Hub.Read("a member", false)
	defer reader.Close()
	s.ends("one", false)
	status := s.until("the end", failed("went_back"))
	if status.Result == nil || status.Result.Worked || status.Result.Reason != "it hangs" || !status.Offer.WentBack {
		t.Errorf("got %+v, %+v", status.Result, status.Offer)
	}
	if events, _, err := reader.Next(t.Context()); err != nil || len(events) != 1 || events[0].Data != (Updating{}) {
		t.Errorf("an open page hears %v, %v", events, err)
	}
	s.updates.Store(0)
	s.ok(s.begin()) // trying again
	s.until("the installation", installing)
	s.arrived()
	s.ends("two", true)
	status = s.until("the end", func(now Status) bool { return now.Job == nil })
	if status.Offer.WentBack {
		t.Error("it still counts as one that went back")
	}
}

func TestADownloadThatIsCutOff(t *testing.T) {
	s := offered(t)
	s.most, s.hold = 100_000, make(chan struct{})
	s.ok(s.begin())
	s.until("a part", func(now Status) bool { return now.Job != nil && now.Job.Done == 100_000 })
	s.restart()
	s.until("the next part", func(now Status) bool { return now.Job != nil && now.Job.Done > 100_000 })
	s.mu.Lock()
	s.most = 0
	close(s.hold)
	s.hold = nil
	s.mu.Unlock()
	s.until("the installation", installing)
	s.arrived()
}

func TestStoppingADownload(t *testing.T) {
	s := offered(t)
	s.most, s.hold = 100_000, make(chan struct{})
	s.ok(s.begin())
	s.until("a part", func(now Status) bool { return now.Job != nil && now.Job.Done == 100_000 })
	s.ok(s.Stop(t.Context()))
	s.until("the end", failed("stopped"))
	if left, err := os.ReadDir(release.Downloads(filepath.Join(s.root, "hostd"))); err != nil || len(left) != 0 || s.updates.Load() != 0 {
		t.Errorf("left: %v, %v", left, err)
	}
}

// The website was taken over, but not the key.
func TestAnotherArchive(t *testing.T) {
	s := offered(t)
	s.archive = append([]byte("x"), archive[1:]...)
	s.ok(s.begin())
	s.until("the end", failed("update_untrusted"))
	if s.updates.Load() != 0 {
		t.Error("it started")
	}
}

// A power cut can leave zeros in what had arrived. That isn't the fault of the website.
func TestADamagedPart(t *testing.T) {
	s := offered(t)
	folder := release.Downloads(filepath.Join(s.root, "hostd"))
	s.ok(errors.Join(os.Mkdir(folder, 0o700), os.WriteFile(filepath.Join(folder, checksum+".part"), make([]byte, 50_000), 0o600)))
	s.ok(s.begin())
	s.until("the installation", installing)
	s.arrived()
}

func TestWhatCannotStart(t *testing.T) {
	s := offered(t)
	if _, err := s.Start(t.Context(), s.owner, "192.168.1.5", "a wrong password", "v1.1.0"); !errors.Is(err, accounts.ErrWrongPassword) {
		t.Errorf("a wrong password: %v", err)
	}
	if _, err := s.Start(t.Context(), s.owner, "192.168.1.5", password, "v1.2.0"); !errors.Is(err, ErrChanged) {
		t.Errorf("a version that isn't offered: %v", err)
	}
	s.space = func() (int64, int64, error) { return 1000, 500, nil }
	status, err := s.Status(t.Context())
	if err != nil || status.Offer.Missing != int64(len(archive))-500 {
		t.Errorf("too little space: %+v, %v", status.Offer, err)
	}
	if err := s.begin(); !errors.Is(err, ErrNoSpace) {
		t.Errorf("too little space: %v", err)
	}
	if s.until("nothing", func(Status) bool { return true }).Job != nil || s.updates.Load() != 0 {
		t.Error("it started")
	}
}

// acasa-hostd writes it down when somebody offers a wrong list.
func TestAWrongListIsRecorded(t *testing.T) {
	s := offered(t)
	s.publish(2, func(l *channel.List) { l.Channel = "beta" })
	s.wants(s.look(false), Untrusted, "v1.1.0")
	s.publish(3, func(l *channel.List) { l.Releases = append(l.Releases, channel.Release{Version: "no version"}) })
	s.wants(s.look(false), Untrusted, "v1.1.0")
	text, err := os.ReadFile(filepath.Join(s.root, "hostd/audit.jsonl"))
	if err != nil || bytes.Count(text, []byte(`"action":"approve-update","result":"refused"`)) != 2 {
		t.Errorf("got %s, %v", text, err)
	}
}
