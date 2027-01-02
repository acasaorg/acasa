package notifications

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/doctor"
	"github.com/acasaorg/acasa/internal/live"
)

func openTestServiceWithClock(t *testing.T, now *time.Time) (*Service, *database.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "acasa.db")
	storeDB, err := database.Open(t.Context(), path, db.Migrations())
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = storeDB.Close() })
	svc := New(storeDB, &live.Hub{})
	svc.now = func() time.Time { return *now }
	t.Cleanup(svc.Close)
	return svc, storeDB
}

func listCodes(t *testing.T, svc *Service) []string {
	t.Helper()
	alerts, err := svc.ListAlerts(t.Context(), ServerAlerts, 100)
	if err != nil {
		t.Fatalf("ListAlerts: %v", err)
	}
	// ListAlerts returns newest-first; reverse for chronological assertions.
	codes := make([]string, len(alerts))
	for i, a := range alerts {
		codes[len(alerts)-1-i] = a.Code
	}
	return codes
}

func assertCodeSet(t *testing.T, svc *Service, want ...string) {
	t.Helper()
	got := listCodes(t, svc)
	sortedGot := slices.Clone(got)
	sortedWant := slices.Clone(want)
	slices.Sort(sortedGot)
	slices.Sort(sortedWant)
	if !slices.Equal(sortedGot, sortedWant) {
		t.Fatalf("alerts = %v, want multiset %v", got, want)
	}
}

func TestMonitorDiskFlappingAndHysteresis(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	svc, _ := openTestServiceWithClock(t, &now)

	// 100 GiB total disk: doctor warns below 10% (10 GiB), hysteresis clears at >= 12% (12 GiB).
	const total = 100 << 30
	var freeBytes uint64 = 9 << 30 // 9%

	makeReport := func(context.Context) doctor.Report {
		pct := float64(freeBytes) * 100 / float64(total)
		status, code := doctor.StatusOK, "ok"
		if pct < 5 {
			status, code = doctor.StatusFail, "disk_critical"
		} else if pct < 10 {
			status, code = doctor.StatusWarn, "disk_low"
		}
		return doctor.Report{
			Checks: []doctor.Check{{
				Name:   "storage",
				Status: status,
				Code:   code,
				Details: map[string]string{
					"readonly":     "false",
					"free_bytes":   fmt.Sprintf("%d", freeBytes),
					"total_bytes":  fmt.Sprintf("%d", total),
					"free_percent": fmt.Sprintf("%.1f", pct),
				},
			}},
		}
	}

	mon := NewMonitor(svc, doctor.Config{}, MonitorOptions{
		Now:       func() time.Time { return now },
		RunDoctor: makeReport,
	})

	// First low reading does not alert yet (requires 2 consecutive readings).
	mon.Step(t.Context())
	assertCodeSet(t, svc)

	// Second consecutive low reading alerts once.
	now = now.Add(5 * time.Minute)
	mon.Step(t.Context())
	assertCodeSet(t, svc, "disk_space_low")

	// Value moves back and forth around the 10% limit without clearing 12% hysteresis:
	// must NOT send recovery or additional warning alerts.
	for _, gib := range []uint64{10, 9, 11, 8, 11, 9, 10, 9} {
		freeBytes = gib << 30
		now = now.Add(5 * time.Minute)
		mon.Step(t.Context())
	}
	assertCodeSet(t, svc, "disk_space_low")

	// Severity escalation to critical (< 5%) alerts immediately.
	freeBytes = 3 << 30 // 3%
	now = now.Add(5 * time.Minute)
	mon.Step(t.Context())
	assertCodeSet(t, svc, "disk_space_low", "disk_space_critical")

	// Downgrading back to warning (8%) stays active quietly without another alert.
	freeBytes = 8 << 30
	now = now.Add(5 * time.Minute)
	mon.Step(t.Context())
	assertCodeSet(t, svc, "disk_space_low", "disk_space_critical")

	// Freeing disk well above 12% clears after 2 consecutive healthy readings with an info alert.
	freeBytes = 30 << 30
	now = now.Add(5 * time.Minute)
	mon.Step(t.Context())
	assertCodeSet(t, svc, "disk_space_low", "disk_space_critical")

	now = now.Add(5 * time.Minute)
	mon.Step(t.Context())
	assertCodeSet(t, svc, "disk_space_low", "disk_space_critical", "disk_space_ok")

	alerts, err := svc.ListAlerts(t.Context(), ServerAlerts, 10)
	if err != nil {
		t.Fatalf("ListAlerts: %v", err)
	}
	if alerts[0].Severity != SeverityInfo {
		t.Fatalf("recovery severity = %q, want info", alerts[0].Severity)
	}
	if alerts[0].Params["free"] != "30.0 GiB" || alerts[0].Params["percent"] != "30.0" {
		t.Fatalf("recovery params = %+v", alerts[0].Params)
	}
}

func TestMonitorMemoryFlappingAndCooldown(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	svc, _ := openTestServiceWithClock(t, &now)

	var availMiB uint64 = 100
	makeReport := func(context.Context) doctor.Report {
		status, code := doctor.StatusOK, "ok"
		if availMiB < 128 {
			status, code = doctor.StatusWarn, "memory_low"
		}
		return doctor.Report{
			Checks: []doctor.Check{{
				Name:   "system",
				Status: status,
				Code:   code,
				Details: map[string]string{
					"memory_available_bytes": fmt.Sprintf("%d", availMiB<<20),
				},
			}},
		}
	}

	mon := NewMonitor(svc, doctor.Config{}, MonitorOptions{
		Now:       func() time.Time { return now },
		RunDoctor: makeReport,
	})

	// Two consecutive low readings raise one memory_low alert.
	mon.Step(t.Context())
	now = now.Add(5 * time.Minute)
	mon.Step(t.Context())
	assertCodeSet(t, svc, "memory_low")

	// Oscillating around 128 MiB without reaching 192 MiB hysteresis stays quiet.
	for _, mib := range []uint64{140, 115, 170, 120, 185, 110} {
		availMiB = mib
		now = now.Add(5 * time.Minute)
		mon.Step(t.Context())
	}
	assertCodeSet(t, svc, "memory_low")

	// Two consecutive readings >= 192 MiB raise info memory_ok.
	availMiB = 256
	now = now.Add(5 * time.Minute)
	mon.Step(t.Context())
	now = now.Add(5 * time.Minute)
	mon.Step(t.Context())
	assertCodeSet(t, svc, "memory_low", "memory_ok")

	// Dipping again 5 minutes later is suppressed while within the 30-minute cooldown.
	availMiB = 90
	now = now.Add(5 * time.Minute)
	mon.Step(t.Context())
	now = now.Add(5 * time.Minute)
	mon.Step(t.Context())
	assertCodeSet(t, svc, "memory_low", "memory_ok")

	// Once cooldown has passed, persistent low memory alerts again.
	now = now.Add(35 * time.Minute)
	mon.Step(t.Context())
	assertCodeSet(t, svc, "memory_low", "memory_ok", "memory_low")
}

func TestMonitorRestartDuringProblemDoesNotReAlert(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	svc, storeDB := openTestServiceWithClock(t, &now)

	diskLow := true
	btrfsBroken := true
	makeReport := func(context.Context) doctor.Report {
		storageCheck := doctor.Check{
			Name:   "storage",
			Status: doctor.StatusOK,
			Code:   "ok",
			Details: map[string]string{
				"readonly":     "false",
				"free_bytes":   fmt.Sprintf("%d", uint64(40<<30)),
				"total_bytes":  fmt.Sprintf("%d", uint64(100<<30)),
				"free_percent": "40.0",
			},
		}
		if diskLow {
			storageCheck.Status = doctor.StatusWarn
			storageCheck.Code = "disk_low"
			storageCheck.Details["free_bytes"] = fmt.Sprintf("%d", uint64(5<<30))
			storageCheck.Details["free_percent"] = "5.0"
		}
		btrfsCheck := doctor.Check{
			Name:    "btrfs",
			Status:  doctor.StatusOK,
			Code:    "ok",
			Details: map[string]string{"missing_devices": "0", "readonly_mounts": "0"},
		}
		if btrfsBroken {
			btrfsCheck.Status = doctor.StatusFail
			btrfsCheck.Code = "missing_device"
			btrfsCheck.Details["missing_devices"] = "1"
		}
		return doctor.Report{Checks: []doctor.Check{storageCheck, btrfsCheck}}
	}

	// Process 1 detects both problems.
	mon1 := NewMonitor(svc, doctor.Config{}, MonitorOptions{
		Now:       func() time.Time { return now },
		RunDoctor: makeReport,
	})
	mon1.Step(t.Context()) // btrfs_missing_device alerts immediately; disk_space_low pending (1/2)
	now = now.Add(5 * time.Minute)
	mon1.Step(t.Context()) // disk_space_low confirms (2/2)
	assertCodeSet(t, svc, "btrfs_missing_device", "disk_space_low")

	// Simulate acasad restart: brand-new Service and Monitor backed by the same SQLite DB.
	svc2 := New(storeDB, &live.Hub{})
	svc2.now = func() time.Time { return now }
	t.Cleanup(svc2.Close)
	mon2 := NewMonitor(svc2, doctor.Config{}, MonitorOptions{
		Now:       func() time.Time { return now },
		RunDoctor: makeReport,
	})

	// Running several cycles after restart while problems persist must NOT re-alert.
	for range 3 {
		now = now.Add(5 * time.Minute)
		mon2.Step(t.Context())
	}
	assertCodeSet(t, svc2, "btrfs_missing_device", "disk_space_low")

	// Once fixed after the restart, recovery info alerts are emitted.
	diskLow = false
	btrfsBroken = false
	now = now.Add(5 * time.Minute)
	mon2.Step(t.Context())
	now = now.Add(5 * time.Minute)
	mon2.Step(t.Context())
	assertCodeSet(t, svc2, "btrfs_missing_device", "disk_space_low", "disk_space_ok", "btrfs_ok")
}

func TestMonitorAllFamiliesAndIgnoredChecks(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	svc, _ := openTestServiceWithClock(t, &now)

	var current []doctor.Check
	mon := NewMonitor(svc, doctor.Config{}, MonitorOptions{
		Now:       func() time.Time { return now },
		RunDoctor: func(context.Context) doctor.Report { return doctor.Report{Checks: current} },
	})

	step := func(checks ...doctor.Check) {
		current = checks
		now = now.Add(5 * time.Minute)
		mon.Step(t.Context())
	}

	// Ignored / unknown / permission_denied checks must never alert.
	step(
		doctor.Check{Name: "storage", Status: doctor.StatusUnknown, Code: "permission_denied"},
		doctor.Check{Name: "btrfs", Status: doctor.StatusUnknown, Code: "permission_denied"},
		doctor.Check{Name: "hostd", Status: doctor.StatusWarn, Code: "version_mismatch"},
		doctor.Check{Name: "database", Status: doctor.StatusWarn, Code: "metrics_corrupt"},
		doctor.Check{Name: "updates", Status: doctor.StatusUnknown, Code: "permission_denied"},
		doctor.Check{Name: "network", Status: doctor.StatusWarn, Code: "no_gateway"},
	)
	step(current...)
	assertCodeSet(t, svc)

	// Hard faults alert immediately; transient faults (hostd unreachable, clock skew) confirm on 2nd run.
	step(
		doctor.Check{Name: "storage", Status: doctor.StatusFail, Code: "mount_readonly"},
		doctor.Check{Name: "btrfs", Status: doctor.StatusFail, Code: "readonly", Details: map[string]string{"readonly_mounts": "2"}},
		doctor.Check{Name: "hostd", Status: doctor.StatusFail, Code: "unreachable"},
		doctor.Check{Name: "database", Status: doctor.StatusFail, Code: "database_corrupt"},
		doctor.Check{Name: "system", Status: doctor.StatusWarn, Code: "clock_skew", Details: map[string]string{"year": "1970"}},
	)
	assertCodeSet(t, svc, "disk_readonly", "btrfs_readonly", "database_damaged")

	// Second run confirms hostd_unavailable and clock_wrong without repeating already-active hard faults.
	step(current...)
	assertCodeSet(t, svc, "disk_readonly", "btrfs_readonly", "database_damaged", "hostd_unavailable", "clock_wrong")

	// Distinct immediate critical hostd fault alerts once.
	step(
		doctor.Check{Name: "hostd", Status: doctor.StatusFail, Code: "audit_log_broken"},
		doctor.Check{Name: "hostd", Status: doctor.StatusFail, Code: "credentials_damaged"},
	)
	assertCodeSet(t, svc,
		"disk_readonly", "btrfs_readonly", "database_damaged",
		"hostd_unavailable", "clock_wrong",
		"hostd_audit_broken", "hostd_credentials_damaged",
	)

	// All recover after 2 consecutive healthy readings.
	healthy := []doctor.Check{
		{Name: "storage", Status: doctor.StatusOK, Code: "ok", Details: map[string]string{"readonly": "false", "free_bytes": "50000000000", "total_bytes": "100000000000", "free_percent": "50.0"}},
		{Name: "btrfs", Status: doctor.StatusOK, Code: "ok"},
		{Name: "hostd", Status: doctor.StatusOK, Code: "ok"},
		{Name: "database", Status: doctor.StatusOK, Code: "ok"},
		{Name: "system", Status: doctor.StatusOK, Code: "ok", Details: map[string]string{"memory_available_bytes": "1073741824"}},
	}
	step(healthy...)
	step(healthy...)
	assertCodeSet(t, svc,
		"disk_readonly", "btrfs_readonly", "database_damaged",
		"hostd_unavailable", "clock_wrong",
		"hostd_audit_broken", "hostd_credentials_damaged",
		"disk_writable", "btrfs_ok", "hostd_recovered", "database_ok", "clock_ok",
	)
}

func TestMonitorShortCircuitedChecksDoNotFalselyClear(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	svc, _ := openTestServiceWithClock(t, &now)

	var current []doctor.Check
	mon := NewMonitor(svc, doctor.Config{}, MonitorOptions{
		Now:       func() time.Time { return now },
		RunDoctor: func(context.Context) doctor.Report { return doctor.Report{Checks: current} },
	})

	// Enter memory_low.
	lowMem := doctor.Check{
		Name:    "system",
		Status:  doctor.StatusWarn,
		Code:    "memory_low",
		Details: map[string]string{"memory_available_bytes": fmt.Sprintf("%d", uint64(80<<20))},
	}
	current = []doctor.Check{lowMem}
	mon.Step(t.Context())
	now = now.Add(5 * time.Minute)
	mon.Step(t.Context())
	assertCodeSet(t, svc, "memory_low")

	// clock_skew short-circuits checkSystem (no memory reading): must NOT clear memory_low.
	current = []doctor.Check{{
		Name:    "system",
		Status:  doctor.StatusWarn,
		Code:    "clock_skew",
		Details: map[string]string{"year": "1970"},
	}}
	now = now.Add(5 * time.Minute)
	mon.Step(t.Context())
	now = now.Add(5 * time.Minute)
	mon.Step(t.Context())
	assertCodeSet(t, svc, "memory_low", "clock_wrong")
}

func TestMonitorRunsRealDoctorChecksAndStopsOnCancel(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	svc, _ := openTestServiceWithClock(t, &now)

	root := t.TempDir()
	coreDir := filepath.Join(root, "core")
	if err := os.MkdirAll(coreDir, 0o700); err != nil {
		t.Fatalf("mkdir core: %v", err)
	}
	dbPath := filepath.Join(coreDir, "acasa.db")
	if err := os.WriteFile(dbPath, []byte("SQLite format 3\x00padding"), 0o600); err != nil {
		t.Fatalf("write db: %v", err)
	}
	procDir := filepath.Join(root, "proc")
	if err := os.MkdirAll(filepath.Join(procDir, "self"), 0o755); err != nil {
		t.Fatalf("mkdir proc: %v", err)
	}
	if err := os.WriteFile(filepath.Join(procDir, "meminfo"), []byte("MemTotal: 4000000 kB\nMemAvailable: 90000 kB\n"), 0o644); err != nil {
		t.Fatalf("write meminfo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(procDir, "self", "mountinfo"), []byte("1 0 8:1 / / rw - ext4 /dev/sda1 rw\n"), 0o644); err != nil {
		t.Fatalf("write mountinfo: %v", err)
	}

	cfg := doctor.Config{
		DataDir:      root,
		DatabasePath: dbPath,
		HostSocket:   filepath.Join(root, "missing.sock"),
		ProcDir:      procDir,
		SysDir:       filepath.Join(root, "sys"),
		RunDir:       filepath.Join(root, "run"),
		SelfHealthy:  true,
		Now:          func() time.Time { return now },
		Statfs: func(string) (doctor.DiskSpace, error) {
			return doctor.DiskSpace{FreeBytes: 50 << 30, TotalBytes: 100 << 30}, nil
		},
	}

	ctx, cancel := context.WithCancel(t.Context())
	mon := NewMonitor(svc, cfg, MonitorOptions{
		StartupDelay: time.Millisecond,
		Interval:     5 * time.Millisecond,
		Now:          func() time.Time { return now },
	})
	done := make(chan struct{})
	go func() {
		mon.Run(ctx)
		close(done)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		codes := listCodes(t, svc)
		if len(codes) >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done

	codes := listCodes(t, svc)
	seen := map[string]bool{}
	for _, c := range codes {
		seen[c] = true
	}
	if !seen["memory_low"] || !seen["hostd_unavailable"] {
		t.Fatalf("expected memory_low and hostd_unavailable from real doctor.RunChecks, got %v", codes)
	}
}

func TestMonitorRecoveryAlertReachesReportingChannels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, storeDB, _ := openTestService(t)

		warnCh := &stubChannel{done: make(chan struct{}, 10)}
		critCh := &stubChannel{done: make(chan struct{}, 10)}
		byURL := map[string]*stubChannel{
			"https://warn.example/hook": warnCh,
			"https://crit.example/hook": critCh,
		}
		svc.build = func(_ Kind, cfg ChannelConfig, _ string) (Channel, error) {
			return byURL[cfg.Webhook.URL], nil
		}
		if _, err := svc.CreateChannel(t.Context(), ChannelInput{
			Kind:        KindWebhook,
			Name:        "Warn+",
			Enabled:     true,
			MinSeverity: SeverityWarning,
			Config:      ChannelConfig{Webhook: &WebhookConfig{URL: "https://warn.example/hook"}},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.CreateChannel(t.Context(), ChannelInput{
			Kind:        KindWebhook,
			Name:        "Crit only",
			Enabled:     true,
			MinSeverity: SeverityCritical,
			Config:      ChannelConfig{Webhook: &WebhookConfig{URL: "https://crit.example/hook"}},
		}); err != nil {
			t.Fatal(err)
		}

		// Unrelated plain info alert must NOT reach warning or critical channels.
		if _, err := svc.Notify(t.Context(), "", SeverityInfo, "plain_info", nil); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(warnCh.sent) != 0 || len(critCh.sent) != 0 {
			t.Fatalf("plain info reached filtered channels: warn=%+v crit=%+v", warnCh.sent, critCh.sent)
		}

		// Warning problem (memory_low) followed by recovery: warnCh gets both; critCh gets neither.
		var checks []doctor.Check
		mon := NewMonitor(svc, doctor.Config{}, MonitorOptions{
			RunDoctor: func(context.Context) doctor.Report { return doctor.Report{Checks: checks} },
		})
		step := func(c ...doctor.Check) {
			checks = c
			time.Sleep(5 * time.Minute)
			mon.Step(t.Context())
		}
		lowMem := doctor.Check{Name: "system", Status: doctor.StatusWarn, Code: "memory_low", Details: map[string]string{"memory_available_bytes": fmt.Sprintf("%d", uint64(80<<20))}}
		okMem := doctor.Check{Name: "system", Status: doctor.StatusOK, Code: "ok", Details: map[string]string{"memory_available_bytes": fmt.Sprintf("%d", uint64(512<<20))}}
		step(lowMem)
		step(lowMem)
		step(okMem)
		step(okMem)
		synctest.Wait()

		var warnCodes, critCodes []string
		for _, a := range warnCh.sent {
			warnCodes = append(warnCodes, a.Code)
		}
		for _, a := range critCh.sent {
			critCodes = append(critCodes, a.Code)
		}
		if !slices.Equal(warnCodes, []string{"memory_low", "memory_ok"}) {
			t.Fatalf("warning channel got %v, want [memory_low memory_ok]", warnCodes)
		}
		if len(critCodes) != 0 {
			t.Fatalf("critical channel got warning/recovery alerts: %v", critCodes)
		}

		// Critical problem followed by restart then recovery: BOTH warnCh and critCh get the recovery alert.
		step(doctor.Check{Name: "btrfs", Status: doctor.StatusFail, Code: "missing_device", Details: map[string]string{"missing_devices": "1"}})
		synctest.Wait()

		// Restart service & monitor using the same DB before recovery.
		svc2 := New(storeDB, &live.Hub{})
		svc2.build = svc.build
		t.Cleanup(svc2.Close)
		mon2 := NewMonitor(svc2, doctor.Config{}, MonitorOptions{
			RunDoctor: func(context.Context) doctor.Report { return doctor.Report{Checks: checks} },
		})
		checks = []doctor.Check{{Name: "btrfs", Status: doctor.StatusOK, Code: "ok"}}
		time.Sleep(5 * time.Minute)
		mon2.Step(t.Context())
		time.Sleep(5 * time.Minute)
		mon2.Step(t.Context())
		synctest.Wait()

		warnCodes, critCodes = nil, nil
		for _, a := range warnCh.sent {
			warnCodes = append(warnCodes, a.Code)
		}
		for _, a := range critCh.sent {
			critCodes = append(critCodes, a.Code)
		}
		if !slices.Equal(warnCodes, []string{"memory_low", "memory_ok", "btrfs_missing_device", "btrfs_ok"}) {
			t.Fatalf("warning channel got %v", warnCodes)
		}
		if !slices.Equal(critCodes, []string{"btrfs_missing_device", "btrfs_ok"}) {
			t.Fatalf("critical channel got %v, want [btrfs_missing_device btrfs_ok]", critCodes)
		}
	})
}

func TestMonitorBackups(t *testing.T) {
	now := time.Date(2027, 1, 2, 8, 0, 0, 0, time.UTC)
	svc, _ := openTestServiceWithClock(t, &now)
	var code string
	mon := NewMonitor(svc, doctor.Config{}, MonitorOptions{
		Now: func() time.Time { return now },
		RunDoctor: func(context.Context) doctor.Report {
			return doctor.Report{Checks: []doctor.Check{{Name: "backups", Code: code}}}
		},
	})
	for _, c := range []struct {
		code string
		want []string
	}{
		{"not_set_up", nil},
		{"unreachable", nil},
		{"backup_failed", []string{"backup_failed"}},
		{"unreachable", []string{"backup_failed"}},
		{"backup_late", []string{"backup_failed", "backup_late"}},
		{"backup_failed", []string{"backup_failed", "backup_late"}},
		{"ok", []string{"backup_failed", "backup_late", "backup_ok"}},
	} {
		code = c.code
		for range 3 {
			now = now.Add(5 * time.Minute)
			mon.Step(t.Context())
		}
		assertCodeSet(t, svc, c.want...)
	}
}

func TestBackupWithoutApps(t *testing.T) {
	got := observeBackups(doctor.Check{Name: "backups", Code: "backup_without_apps"})
	if got.kind != obsProblem || got.severity != SeverityWarning {
		t.Errorf("got %+v", got)
	}
	if text := alertCatalog[got.code]; text.title == "" || text.body == "" {
		t.Error("it has no text")
	}
}
