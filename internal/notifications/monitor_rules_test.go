package notifications

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/doctor"
	"github.com/acasaorg/acasa/internal/live"
)

// watch is a monitor whose checks and clock the test decides.
type watch struct {
	*testing.T
	svc   *Service
	mon   *Monitor
	now   time.Time
	found []doctor.Check
	read  int
}

func newWatch(t *testing.T) *watch {
	t.Helper()
	w := &watch{T: t, now: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)}
	w.svc, _ = openTestServiceWithClock(t, &w.now)
	w.restart()
	return w
}

func (w *watch) restart() {
	svc := New(w.svc.db, &live.Hub{})
	svc.now = func() time.Time { return w.now }
	w.Cleanup(svc.Close)
	w.svc = svc
	w.mon = NewMonitor(svc, doctor.Config{}, MonitorOptions{
		Now: func() time.Time { return w.now }, RunDoctor: func(context.Context) doctor.Report { return doctor.Report{Checks: w.found} },
	})
}

// after runs the checks n times, and wants these new alerts.
func (w *watch) after(n int, check doctor.Check, want ...string) {
	w.Helper()
	w.found = []doctor.Check{check}
	for range n {
		w.now = w.now.Add(defaultMonitorInterval)
		w.mon.Step(w.Context())
	}
	w.want(want...)
}

func (w *watch) want(want ...string) {
	w.Helper()
	codes := w.all()
	got := codes[w.read:]
	w.read = len(codes)
	if !slices.Equal(got, want) {
		w.Fatalf("got %q, want %q", got, want)
	}
}

// all is in the order of coming, whatever the clock said.
func (w *watch) all() []string {
	w.Helper()
	rows, err := w.svc.db.Read().QueryContext(w.Context(), "SELECT code || coalesce(' ' || json_extract(params, '$.count'), '') FROM alerts ORDER BY rowid")
	if err != nil {
		w.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var codes []string
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			w.Fatal(err)
		}
		codes = append(codes, code)
	}
	if err := rows.Err(); err != nil {
		w.Fatal(err)
	}
	return codes
}

func disk(percent int) doctor.Check {
	c := doctor.Check{Name: "storage", Status: doctor.StatusOK, Code: "ok", Details: map[string]string{
		"readonly": "false", "free_bytes": strconv.Itoa(percent << 30), "total_bytes": strconv.Itoa(100 << 30), "free_percent": strconv.Itoa(percent),
	}}
	if percent < 5 {
		c.Status, c.Code = doctor.StatusFail, "disk_critical"
	} else if percent < 10 {
		c.Status, c.Code = doctor.StatusWarn, "disk_low"
	}
	return c
}

func btrfs(missing, readonly int) doctor.Check {
	c := doctor.Check{Name: "btrfs", Status: doctor.StatusOK, Code: "ok", Details: map[string]string{
		"missing_devices": strconv.Itoa(missing), "readonly_mounts": strconv.Itoa(readonly),
	}}
	if missing > 0 {
		c.Status, c.Code = doctor.StatusFail, "missing_device"
	} else if readonly > 0 {
		c.Status, c.Code = doctor.StatusFail, "readonly"
	}
	return c
}

func hostd(code string) doctor.Check {
	status := doctor.StatusFail
	if code == "ok" {
		status = doctor.StatusOK
	}
	return doctor.Check{Name: "hostd", Status: status, Code: code}
}

func TestThePauseAfterAnAlert(t *testing.T) {
	w := newWatch(t)
	w.after(2, disk(8), "disk_space_low")
	w.after(2, disk(40), "disk_space_ok")
	w.after(2, disk(8)) // nothing for half an hour
	w.restart()
	w.after(3, disk(8))
	w.after(1, disk(8), "disk_space_low")

	w.after(2, disk(40), "disk_space_ok")
	w.after(2, disk(3), "disk_space_critical") // doesn't wait
}

func TestAClockThatWentBackDoesntSilenceWarnings(t *testing.T) {
	w := newWatch(t)
	right := w.now
	w.now = right.AddDate(5, 0, 0)
	w.after(2, disk(8), "disk_space_low")
	w.after(2, disk(40), "disk_space_ok")
	w.now = right
	w.restart()
	w.after(2, disk(8), "disk_space_low")
}

func TestDeletingAlertsDoesntHideTheNextProblem(t *testing.T) {
	w := newWatch(t)
	w.after(2, disk(8), "disk_space_low")
	w.after(2, disk(40), "disk_space_ok")
	alerts, err := w.svc.ListAlerts(t.Context(), ServerAlerts, 1)
	if err != nil || alerts[0].Code != "disk_space_ok" {
		t.Fatal(alerts, err)
	}
	if err := w.svc.DeleteAlert(t.Context(), ServerAlerts, alerts[0].ID); err != nil {
		t.Fatal(err)
	}
	w.read--
	w.now = w.now.Add(time.Hour)
	w.restart()
	w.after(2, disk(8), "disk_space_low")

	// And the other way round: a deleted problem isn't reported again.
	if _, err := w.svc.db.Read().ExecContext(t.Context(), "DELETE FROM alerts"); err == nil {
		t.Fatal("reading must not write")
	}
	alerts, err = w.svc.ListAlerts(t.Context(), ServerAlerts, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range alerts {
		if err := w.svc.DeleteAlert(t.Context(), ServerAlerts, a.ID); err != nil {
			t.Fatal(err)
		}
	}
	w.read = 0
	w.restart()
	w.after(100, disk(8))
}

func TestWhatWasSaidIsReadLater(t *testing.T) {
	w := newWatch(t)
	w.after(1, btrfs(1, 0), "btrfs_missing_device 1")
	w.restart()
	healthy := w.svc.read
	closed, _, _ := openTestService(t)
	if err := closed.db.Close(); err != nil {
		t.Fatal(err)
	}
	w.svc.read = closed.read
	w.after(1, btrfs(1, 0)) // can't know whether that was said
	w.svc.read = healthy
	w.after(3, btrfs(1, 0))

	// It doesn't wait for ever: this may be the problem.
	w.restart()
	w.svc.read = closed.read
	w.after(2, btrfs(1, 0), "btrfs_missing_device 1")
	w.svc.read = healthy
	w.after(3, btrfs(1, 0))
}

func TestASecondFaultIsReported(t *testing.T) {
	w := newWatch(t)
	w.after(1, btrfs(1, 0), "btrfs_missing_device 1")
	w.after(3, btrfs(2, 0), "btrfs_missing_device 2")
	w.after(3, btrfs(1, 0))
	w.after(3, btrfs(2, 0))
	w.after(3, btrfs(2, 1), "btrfs_readonly 1")
	w.restart()
	w.after(400, btrfs(2, 1)) // more than a day
	w.after(2, btrfs(0, 0), "btrfs_ok")

	w.after(2, doctor.Check{Name: "storage", Status: doctor.StatusFail, Code: "statfs_failed", Details: map[string]string{"readonly": "false"}}, "disk_unreadable")
	w.after(2, disk(40), "disk_writable")
}

func TestAProblemThatComesBackAfterADay(t *testing.T) {
	w := newWatch(t)
	w.after(3, disk(3), "disk_space_critical")
	w.after(12, disk(8)) // better, but not well
	w.after(12, disk(3))
	w.after(300, disk(8))
	w.after(3, disk(3), "disk_space_critical")
}

// 288 checks are one day.
func TestAFaultThatComesAndGoesHasALimit(t *testing.T) {
	for name, at := range map[string]func(i int) doctor.Check{
		"every ten minutes":     func(i int) doctor.Check { return btrfs(0, i/2%2) },
		"every half hour":       func(i int) doctor.Check { return btrfs(0, i/6%2) },
		"between two faults":    func(i int) doctor.Check { return hostd([]string{"audit_log_broken", "credentials_damaged"}[i%2]) },
		"one, two, one missing": func(i int) doctor.Check { return btrfs(1+i%2, 0) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWatch(t)
			for i := range 288 {
				w.found = []doctor.Check{at(i)}
				w.now = w.now.Add(defaultMonitorInterval)
				w.mon.Step(t.Context())
			}
			codes := w.all()
			if len(codes) < 2 || len(codes) > 10 {
				t.Errorf("%d alerts in a day: %q", len(codes), codes)
			}
			if last := codes[len(codes)-1]; last == "btrfs_ok" {
				t.Error("the last word is that all is well")
			}
		})
	}
	w := newWatch(t)
	for range 4 {
		w.after(1, btrfs(0, 1), "btrfs_readonly 1")
		w.after(72, btrfs(0, 0), "btrfs_ok")
	}
	w.now = w.now.Add(25 * time.Hour) // stays away for a day: a new problem
	w.after(1, btrfs(0, 1), "btrfs_readonly 1")
	w.after(2, btrfs(0, 0), "btrfs_ok")
}

func TestChecksThatHang(t *testing.T) {
	w := newWatch(t)
	hanging := make(chan struct{})
	runs := 0
	w.mon.patience = time.Millisecond
	w.mon.runDoctor = func(context.Context) doctor.Report {
		runs++
		<-hanging
		return doctor.Report{Checks: []doctor.Check{btrfs(1, 0)}}
	}
	for range 3 {
		w.mon.Step(t.Context())
	}
	w.want()
	close(hanging)
	w.mon.patience = time.Minute
	w.mon.Step(t.Context())
	w.want("btrfs_missing_device 1")
	if runs != 1 {
		t.Error(fmt.Sprint(runs, " checks beside each other"))
	}
}

func TestTheUsualIntervals(t *testing.T) {
	m := NewMonitor(nil, doctor.Config{})
	if m.startupDelay != 30*time.Second || m.interval != 5*time.Minute || m.cooldown != 30*time.Minute || m.patience != time.Minute {
		t.Errorf("%+v", m)
	}
	if !slices.Contains(backgroundDoctorChecks, "btrfs") || len(backgroundDoctorChecks) != 6 {
		t.Error(backgroundDoctorChecks)
	}
}

// The numbers in the design note, at which low values count as well again.
func TestWhenLowValuesEnd(t *testing.T) {
	const gib, mib = 1 << 30, 1 << 20
	for _, c := range []struct {
		free, total uint64
		well        bool
	}{
		{12 * gib, 100 * gib, true},
		{12*gib - 1, 100 * gib, false},
		{25 * gib, 1000 * gib, true},
		{25*gib - 1, 1000 * gib, false},
		{3 * gib, 10 * gib, true},
		{3*gib - 1, 10 * gib, false},
	} {
		_, obs := observeStorage(doctor.Check{Name: "storage", Status: doctor.StatusOK, Code: "ok", Details: map[string]string{
			"free_bytes": strconv.FormatUint(c.free, 10), "total_bytes": strconv.FormatUint(c.total, 10),
		}})
		if (obs.kind == obsHealthy) != c.well || (obs.kind == obsHysteresis) == c.well {
			t.Errorf("%d of %d: %+v", c.free, c.total, obs)
		}
	}
	for available, want := range map[int]obsKind{192 * mib: obsHealthy, 192*mib - 1: obsHysteresis} {
		if _, obs := observeSystem(doctor.Check{Name: "system", Status: doctor.StatusOK, Code: "ok", Details: map[string]string{"memory_available_bytes": strconv.Itoa(available)}}); obs.kind != want {
			t.Errorf("memory %d: %+v", available, obs)
		}
	}
	if obs := observeHostd(doctor.Check{Name: "hostd", Status: doctor.StatusWarn, Code: "version_mismatch"}); obs.kind != obsNone {
		t.Errorf("another version isn't well: %+v", obs)
	}
}
