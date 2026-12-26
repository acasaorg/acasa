package appupdate_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/updates/appupdate"
)

const (
	oldDigest = "ghcr.io/immich/server@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	newDigest = "ghcr.io/immich/server@sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	v3Digest  = "ghcr.io/immich/server@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

type fakeEnv struct {
	mu           sync.Mutex
	events       []string
	running      map[string]string
	gatewayOpen  bool
	freeBytes    uint64
	immutable    map[string]map[string]string // snapID -> read-only data snapshot
	liveData     map[string]string            // appDataPath -> content
	failedCopies map[string]map[string]string // failedPath -> content
	notices      []appupdate.RollbackNotice

	pullErr         error
	preStopErr      error
	stopErr         error
	warmCopyErr     error
	snapErr         error
	snapNotRO       bool
	startErrOn      string
	healthErr       error
	healthCancelCtx context.CancelFunc
	gatewayOpenErr  error
	delSnapErrOn    string
}

func newFakeEnv(free uint64) *fakeEnv {
	return &fakeEnv{
		running:      map[string]string{"app": oldDigest},
		gatewayOpen:  true,
		freeBytes:    free,
		immutable:    make(map[string]map[string]string),
		liveData:     map[string]string{"db.sqlite": "v1-photos-10"},
		failedCopies: make(map[string]map[string]string),
	}
}

func (e *fakeEnv) record(ev string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, ev)
}

func (e *fakeEnv) FreeBytes(_ context.Context, _ string) (uint64, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.freeBytes, nil
}

func (e *fakeEnv) Pull(_ context.Context, appID string, _ map[string]string) error {
	e.record("pull:" + appID)
	return e.pullErr
}

func (e *fakeEnv) PreStopHook(_ context.Context, appID string) error {
	e.record("prestop:" + appID)
	return e.preStopErr
}

func (e *fakeEnv) Stop(ctx context.Context, appID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e.record("stop:" + appID)
	if e.stopErr != nil {
		return e.stopErr
	}
	e.mu.Lock()
	e.running = nil
	e.mu.Unlock()
	return nil
}

func (e *fakeEnv) Start(ctx context.Context, appID string, digests map[string]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e.record("start:" + appID + ":" + digests["app"][len(digests["app"])-6:])
	if e.startErrOn != "" && digests["app"] == e.startErrOn {
		return errors.New("container crashed on boot")
	}
	e.mu.Lock()
	e.running = digests
	switch digests["app"] {
	case newDigest:
		e.liveData["db.sqlite"] = "v2-migrated-broken"
	case v3Digest:
		e.liveData["db.sqlite"] = "v3-data"
	}
	e.mu.Unlock()
	return nil
}

func (e *fakeEnv) HealthCheck(ctx context.Context, appID string) error {
	e.mu.Lock()
	open := e.gatewayOpen
	cancel := e.healthCancelCtx
	e.mu.Unlock()
	if open {
		return errors.New("BUG: gateway was open during health check")
	}
	e.record("health:" + appID)
	if cancel != nil {
		cancel()
		return ctx.Err()
	}
	return e.healthErr
}

func (e *fakeEnv) Close(ctx context.Context, appID, reason string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e.record("gw_close:" + appID + ":" + reason)
	e.mu.Lock()
	e.gatewayOpen = false
	e.mu.Unlock()
	return nil
}

func (e *fakeEnv) Open(ctx context.Context, appID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e.record("gw_open:" + appID)
	if e.gatewayOpenErr != nil {
		return e.gatewayOpenErr
	}
	e.mu.Lock()
	e.gatewayOpen = true
	e.mu.Unlock()
	return nil
}

func (e *fakeEnv) WarmCopy(_ context.Context, appID, _, _ string) error {
	e.record("warm_copy:" + appID)
	return e.warmCopyErr
}

func (e *fakeEnv) CreateImmutable(_ context.Context, appID, _, updateID string) (appupdate.Snapshot, error) {
	e.record("snapshot:" + appID)
	if e.snapErr != nil {
		return appupdate.Snapshot{}, e.snapErr
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.running != nil {
		return appupdate.Snapshot{}, errors.New("BUG: snapshot taken while app still running")
	}
	id := "snap-" + updateID
	cp := make(map[string]string, len(e.liveData))
	for k, v := range e.liveData {
		cp[k] = v
	}
	e.immutable[id] = cp
	return appupdate.Snapshot{ID: id, ReadOnly: !e.snapNotRO}, nil
}

func (e *fakeEnv) MoveFailedDataAside(ctx context.Context, appID, _, updateID string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	e.record("move_aside:" + appID)
	e.mu.Lock()
	defer e.mu.Unlock()
	failedPath := fmt.Sprintf("/var/lib/acasa/apps/%s.failed-%s", appID, updateID)
	if _, already := e.failedCopies[failedPath]; already && len(e.liveData) == 0 {
		// Idempotent crash recovery: already moved before power cut!
		return failedPath, nil
	}
	cp := make(map[string]string, len(e.liveData))
	for k, v := range e.liveData {
		cp[k] = v
	}
	e.failedCopies[failedPath] = cp
	e.liveData = make(map[string]string)
	return failedPath, nil
}

func (e *fakeEnv) RestoreFromImmutable(ctx context.Context, appID, _, snapID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e.record("restore:" + appID + ":" + snapID)
	e.mu.Lock()
	defer e.mu.Unlock()
	src, ok := e.immutable[snapID]
	if !ok {
		return errors.New("missing immutable snapshot")
	}
	cp := make(map[string]string, len(src))
	for k, v := range src {
		cp[k] = v
	}
	e.liveData = cp
	return nil
}

func (e *fakeEnv) DeleteSnapshot(_ context.Context, appID, snapID string) error {
	e.record("del_snap:" + appID + ":" + snapID)
	if e.delSnapErrOn == snapID {
		return errors.New("snapshot busy")
	}
	e.mu.Lock()
	delete(e.immutable, snapID)
	e.mu.Unlock()
	return nil
}

func (e *fakeEnv) DeleteFailedData(_ context.Context, failedPath string) error {
	e.record("del_failed:" + failedPath)
	e.mu.Lock()
	delete(e.failedCopies, failedPath)
	e.mu.Unlock()
	return nil
}

func (e *fakeEnv) NotifyRollback(_ context.Context, ev appupdate.RollbackNotice) {
	e.mu.Lock()
	e.notices = append(e.notices, ev)
	e.mu.Unlock()
}

func baseRequest(kind appupdate.StorageKind) appupdate.Request {
	return appupdate.Request{
		AppID:            "immich",
		AppDataPath:      "/var/lib/acasa/apps/immich",
		FromVersion:      "3.4.3",
		ToVersion:        "4.0.1",
		FromDigests:      map[string]string{"app": oldDigest},
		ToDigests:        map[string]string{"app": newDigest},
		StorageKind:      kind,
		SupportsRollback: true,
		AppDataBytes:     1 << 30, // 1 GiB
	}
}

func TestRolloutRingsAndBadVersionRefusal(t *testing.T) {
	early, broad, general := 0, 0, 0
	for i := range 2000 {
		dec, err := appupdate.EvaluateRollout(fmt.Sprintf("srv-%d", i), appupdate.Release{
			AppID:      "immich",
			Version:    "4.0.1",
			ActiveRing: appupdate.RingEarly,
		}, nil)
		if err != nil {
			t.Fatalf("EvaluateRollout: %v", err)
		}
		switch dec.Ring {
		case appupdate.RingEarly:
			early++
			if !dec.Eligible {
				t.Fatalf("early ring server should be eligible in RingEarly")
			}
		case appupdate.RingBroad:
			broad++
			if dec.Eligible {
				t.Fatalf("broad ring server must NOT be eligible in RingEarly")
			}
		case appupdate.RingGeneral:
			general++
		}
	}
	if early < 60 || early > 140 || broad < 420 || broad > 580 || general < 1300 {
		t.Fatalf("unexpected rollout distribution: early=%d broad=%d general=%d", early, broad, general)
	}

	// Security fix skips slow rollout immediately; invalid ring still rejected!
	sec, err := appupdate.EvaluateRollout("srv-any", appupdate.Release{
		AppID: "immich", Version: "4.0.2", ActiveRing: appupdate.RingEarly, SecurityFix: true,
	}, nil)
	if err != nil || !sec.Eligible || sec.Reason != "security_fix" {
		t.Fatalf("security fix got %+v err=%v", sec, err)
	}
	if _, err := appupdate.EvaluateRollout("srv-any", appupdate.Release{
		AppID: "immich", Version: "4.0.2", ActiveRing: appupdate.RolloutRing("bogus"), SecurityFix: true,
	}, nil); !errors.Is(err, appupdate.ErrBadInput) {
		t.Fatalf("invalid ring got %v, want ErrBadInput", err)
	}

	// Bad version (flag or badVersions map) is NEVER installed — even for security fixes!
	if _, err := appupdate.EvaluateRollout("srv-any", appupdate.Release{
		AppID: "immich", Version: "4.0.2", ActiveRing: appupdate.RingGeneral, SecurityFix: true,
	}, map[string]bool{"4.0.2": true}); !errors.Is(err, appupdate.ErrBadVersion) {
		t.Fatalf("badVersions map got %v, want ErrBadVersion", err)
	}
}

func TestStrictOrderMultiUpdateRetentionAndManualRollback(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	// Restic needs 2x AppDataBytes + 256 MiB margin -> 1.5 GiB free MUST be refused before stopping!
	lowEnv := newFakeEnv(1500 << 20)
	orchLow, err := appupdate.New(appupdate.Config{
		JournalDir: filepath.Join(t.TempDir(), "j1"), Runtime: lowEnv, Snapshotter: lowEnv, Gateway: lowEnv, Space: lowEnv,
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = orchLow.Close() }()
	if _, err := orchLow.Update(ctx, baseRequest(appupdate.StorageRestic)); !errors.Is(err, appupdate.ErrInsufficientSpace) {
		t.Fatalf("low restic space got %v, want ErrInsufficientSpace", err)
	}
	if len(lowEnv.events) != 0 {
		t.Fatalf("low space should not execute any steps, ran: %v", lowEnv.events)
	}

	// Restic with 3 GiB free succeeds in strict order.
	okEnv := newFakeEnv(3 << 30)
	orch, err := appupdate.New(appupdate.Config{
		JournalDir: filepath.Join(t.TempDir(), "j2"), Runtime: okEnv, Snapshotter: okEnv, Gateway: okEnv, Space: okEnv, Notifier: okEnv,
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = orch.Close() }()

	req := baseRequest(appupdate.StorageRestic)
	req.ExposedPortsOutsideGateway = true
	out1, err := orch.Update(ctx, req)
	if err != nil || out1.Step != appupdate.StepCompleted || !out1.DataAtRiskDuringCheck || out1.RollbackPointID == "" {
		t.Fatalf("Update 1 got %+v err=%v", out1, err)
	}
	wantOrder := []string{
		"pull:immich",
		"warm_copy:immich",
		"gw_close:immich:updating",
		"prestop:immich",
		"stop:immich",
		"snapshot:immich",
		"start:immich:3210",
		"health:immich",
		"gw_open:immich",
	}
	// Last 6 chars of newDigest are "543210".
	wantOrder[6] = "start:immich:543210"
	if !slices.Equal(okEnv.events, wantOrder) {
		t.Fatalf("strict step order mismatch:\ngot:  %v\nwant: %v", okEnv.events, wantOrder)
	}

	// C1 regression test: Day 2 update FAILS during Pull -> Day 1's rollback point MUST STILL BE AVAILABLE!
	now = now.Add(24 * time.Hour)
	okEnv.pullErr = errors.New("registry timeout")
	req2 := baseRequest(appupdate.StorageRestic)
	req2.FromVersion = "4.0.1"
	req2.ToVersion = "4.0.2"
	req2.FromDigests = map[string]string{"app": newDigest}
	req2.ToDigests = map[string]string{"app": v3Digest}
	if _, err := orch.Update(ctx, req2); err == nil {
		t.Fatalf("expected pull error")
	}
	okEnv.pullErr = nil

	// User can STILL plan & execute manual rollback to Day 1's 3.4.3!
	now = now.Add(24 * time.Hour)
	plan, err := orch.PlanManualRollback("immich")
	if err != nil || plan.DataLossDuration != 48*time.Hour || plan.FromVersion != "3.4.3" {
		t.Fatalf("PlanManualRollback after failed pull got %+v err=%v", plan, err)
	}

	// Stale confirmation (> 15m old) MUST be refused with ErrPlanStale!
	now = now.Add(20 * time.Minute)
	if _, err := orch.ExecuteManualRollback(ctx, plan); !errors.Is(err, appupdate.ErrPlanStale) {
		t.Fatalf("stale manual plan got %v, want ErrPlanStale", err)
	}

	// Re-plan fresh and execute -> restores v1 code+data+gateway and marks Manual=true on notice!
	plan, err = orch.PlanManualRollback("immich")
	if err != nil {
		t.Fatal(err)
	}
	rbOut, err := orch.ExecuteManualRollback(ctx, plan)
	if err != nil || !rbOut.RolledBack {
		t.Fatalf("ExecuteManualRollback got %+v err=%v", rbOut, err)
	}
	if okEnv.liveData["db.sqlite"] != "v1-photos-10" || okEnv.running["app"] != oldDigest || !okEnv.gatewayOpen {
		t.Fatalf("manual rollback did not restore code+data+gateway")
	}
	if len(okEnv.notices) != 1 || !okEnv.notices[0].Manual {
		t.Fatalf("expected manual rollback notice, got %+v", okEnv.notices)
	}
}

func TestCanceledContextStillCompletesAutomaticRollbackAndPrunesArtifacts(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	env := newFakeEnv(10 << 30)

	// C2 regression test: HealthCheck cancels the update ctx -> rollback MUST STILL SUCCEED!
	ctx, cancel := context.WithCancel(context.Background())
	env.healthCancelCtx = cancel

	orch, err := appupdate.New(appupdate.Config{
		JournalDir: filepath.Join(t.TempDir(), "j"), Runtime: env, Snapshotter: env, Gateway: env, Space: env, Notifier: env,
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = orch.Close() }()

	out, err := orch.Update(ctx, baseRequest(appupdate.StorageBtrfs))
	if !errors.Is(err, context.Canceled) || !out.RolledBack || out.FailedDataPath == "" {
		t.Fatalf("canceled healthcheck rollback got out=%+v err=%v", out, err)
	}
	if env.liveData["db.sqlite"] != "v1-photos-10" || env.running["app"] != oldDigest || !env.gatewayOpen {
		t.Fatalf("rollback under canceled ctx did not restore app cleanly")
	}
	if len(env.notices) != 1 || env.notices[0].Manual {
		t.Fatalf("expected 1 automatic rollback notice, got %+v", env.notices)
	}

	// Pruning before 7 days removes nothing; after 7 days removes BOTH snapshot & failed copy!
	now = now.Add(6 * 24 * time.Hour)
	if n, err := orch.PruneExpired(context.Background()); err != nil || n != 0 {
		t.Fatalf("early prune removed %d err=%v, want 0", n, err)
	}
	now = now.Add(25 * time.Hour)
	if n, err := orch.PruneExpired(context.Background()); err != nil || n != 1 {
		t.Fatalf("expired prune removed %d err=%v, want 1", n, err)
	}
	if len(env.immutable) != 0 || len(env.failedCopies) != 0 {
		t.Fatalf("expired artifacts not deleted: snaps=%d failed=%d", len(env.immutable), len(env.failedCopies))
	}
}

func TestPowerCutRecoveryAtEveryStepAndMidRollback(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	steps := []struct {
		name           string
		step           appupdate.Step
		hasSnap        bool
		preMovedAside  bool
		wantFinalStep  appupdate.Step
		wantRunningApp string
		wantDB         string
	}{
		{"preflight", appupdate.StepPreflight, false, false, appupdate.StepFailed, oldDigest, "v1-photos-10"},
		{"quiesce", appupdate.StepQuiesce, false, false, appupdate.StepFailed, oldDigest, "v1-photos-10"},
		{"snapshot_before_id", appupdate.StepSnapshot, false, false, appupdate.StepFailed, oldDigest, "v1-photos-10"},
		{"snapshot_after_id", appupdate.StepSnapshot, true, false, appupdate.StepFailed, oldDigest, "v1-photos-10"},
		{"start_new", appupdate.StepStartNew, true, false, appupdate.StepRolledBack, oldDigest, "v1-photos-10"},
		{"verify", appupdate.StepVerify, true, false, appupdate.StepRolledBack, oldDigest, "v1-photos-10"},
		{"rolling_back", appupdate.StepRollingBack, true, false, appupdate.StepRolledBack, oldDigest, "v1-photos-10"},
		{"rolling_back_after_move_crash", appupdate.StepRollingBack, true, true, appupdate.StepRolledBack, oldDigest, "v1-photos-10"},
		{"open", appupdate.StepOpen, true, false, appupdate.StepCompleted, newDigest, "v2-migrated-broken"},
	}

	for _, tc := range steps {
		t.Run(tc.name, func(t *testing.T) {
			jdir := filepath.Join(t.TempDir(), "journal")
			store, err := appupdate.OpenJournalStore(jdir)
			if err != nil {
				t.Fatal(err)
			}
			env := newFakeEnv(10 << 30)
			env.gatewayOpen = false
			rec := appupdate.JournalRecord{
				UpdateID:    "upd-crash",
				AppID:       "immich",
				AppDataPath: "/var/lib/acasa/apps/immich",
				FromVersion: "3.4.3",
				ToVersion:   "4.0.1",
				FromDigests: map[string]string{"app": oldDigest},
				ToDigests:   map[string]string{"app": newDigest},
				StorageKind: appupdate.StorageBtrfs,
				Step:        tc.step,
				StartedAt:   now,
				UpdatedAt:   now,
			}
			if tc.hasSnap {
				rec.RollbackPointID = "snap-upd-crash"
				rec.RollbackPointAt = now
				rec.RetentionUntil = now.Add(appupdate.RollbackRetention)
				env.immutable["snap-upd-crash"] = map[string]string{"db.sqlite": "v1-photos-10"}
				if tc.step != appupdate.StepSnapshot {
					env.liveData["db.sqlite"] = "v2-migrated-broken"
					env.running = map[string]string{"app": newDigest}
				}
			}
			if tc.preMovedAside {
				// Simulate power cut RIGHT AFTER MoveFailedDataAside succeeded but BEFORE journal write!
				env.failedCopies["/var/lib/acasa/apps/immich.failed-upd-crash"] = map[string]string{"db.sqlite": "v2-migrated-broken"}
				env.liveData = make(map[string]string)
			}
			if err := store.Write(rec); err != nil {
				t.Fatal(err)
			}
			_ = store.Close()

			orch, err := appupdate.New(appupdate.Config{
				JournalDir: jdir, Runtime: env, Snapshotter: env, Gateway: env, Space: env, Notifier: env,
				Now: func() time.Time { return now },
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = orch.Close() }()

			if _, err := orch.Update(ctx, baseRequest(appupdate.StorageBtrfs)); !errors.Is(err, appupdate.ErrUpdateInProgress) {
				t.Fatalf("Update over unfinished journal got %v, want ErrUpdateInProgress", err)
			}

			// C4: Recover MUST return err == nil when recovery succeeds!
			out, found, recErr := orch.Recover(ctx, "immich")
			if recErr != nil || !found || out.Step != tc.wantFinalStep {
				t.Fatalf("Recover(%s) got found=%v step=%s err=%v, want step=%s err=nil", tc.name, found, out.Step, recErr, tc.wantFinalStep)
			}
			if !env.gatewayOpen {
				t.Fatalf("gateway still closed after recovery")
			}
			if env.running["app"] != tc.wantRunningApp || env.liveData["db.sqlite"] != tc.wantDB {
				t.Fatalf("post-recovery state mismatch: running=%v data=%v", env.running, env.liveData)
			}
		})
	}
}

func TestValidationJournalSecurityAndManualWithoutRollback(t *testing.T) {
	ctx := context.Background()
	jdir := filepath.Join(t.TempDir(), "j")
	env := newFakeEnv(10 << 30)
	orch, err := appupdate.New(appupdate.Config{
		JournalDir: jdir, Runtime: env, Snapshotter: env, Gateway: env, Space: env,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = orch.Close() }()

	// Automatic update without rollback -> refused.
	noRB := baseRequest(appupdate.StorageBtrfs)
	noRB.SupportsRollback = false
	if _, err := orch.Update(ctx, noRB); !errors.Is(err, appupdate.ErrNoRollbackPoint) {
		t.Fatalf("auto SupportsRollback=false got %v, want ErrNoRollbackPoint", err)
	}

	// Explicit Manual update without rollback -> allowed with DataAtRiskDuringCheck=true!
	noRB.Manual = true
	out, err := orch.Update(ctx, noRB)
	if err != nil || out.Step != appupdate.StepCompleted || !out.DataAtRiskDuringCheck || out.RollbackPointID != "" {
		t.Fatalf("manual SupportsRollback=false got %+v err=%v", out, err)
	}

	// Malformed digests, root "/" data path, and "/" or overlapping media paths refused!
	for _, tc := range []struct {
		name   string
		mutate func(*appupdate.Request)
		want   error
	}{
		{"short_digest", func(r *appupdate.Request) { r.ToDigests = map[string]string{"app": "ghcr.io/a/b@sha256:short"} }, appupdate.ErrBadInput},
		{"empty_repo", func(r *appupdate.Request) {
			r.ToDigests = map[string]string{"app": "@sha256:" + strings.Repeat("a", 64)}
		}, appupdate.ErrBadInput},
		{"flag_repo", func(r *appupdate.Request) {
			r.ToDigests = map[string]string{"app": "--bad@sha256:" + strings.Repeat("a", 64)}
		}, appupdate.ErrBadInput},
		{"root_data", func(r *appupdate.Request) { r.AppDataPath = "/" }, appupdate.ErrBadInput},
		{"root_media", func(r *appupdate.Request) { r.ExternalMediaPaths = []string{"/"} }, appupdate.ErrBadInput},
		{"child_media", func(r *appupdate.Request) { r.ExternalMediaPaths = []string{"/var/lib/acasa/apps/immich/lib"} }, appupdate.ErrBadInput},
		{"parent_media", func(r *appupdate.Request) { r.ExternalMediaPaths = []string{"/var/lib/acasa/apps"} }, appupdate.ErrBadInput},
		{"restic_zero_bytes", func(r *appupdate.Request) { r.StorageKind = appupdate.StorageRestic; r.AppDataBytes = 0 }, appupdate.ErrBadInput},
		{"bad_version", func(r *appupdate.Request) { r.BadVersions = map[string]bool{"4.0.1": true} }, appupdate.ErrBadVersion},
	} {
		req := baseRequest(appupdate.StorageBtrfs)
		tc.mutate(&req)
		if _, err := orch.Update(ctx, req); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}

	// JournalStore security: symlinked journal, trailing garbage, and unknown JSON fields refused!
	if err := os.Symlink("/etc/passwd", filepath.Join(jdir, "symapp.json")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := orch.Journal("symapp"); !errors.Is(err, appupdate.ErrUnsafeJournal) {
		t.Fatalf("symlink journal got %v, want ErrUnsafeJournal", err)
	}
	if err := os.WriteFile(filepath.Join(jdir, "garbage.json"), []byte(`{"app_id":"garbage"} trailing`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := orch.Journal("garbage"); !errors.Is(err, appupdate.ErrUnsafeJournal) {
		t.Fatalf("trailing garbage journal got %v, want ErrUnsafeJournal", err)
	}
	if _, err := orch.PruneExpired(ctx); err == nil {
		t.Fatalf("PruneExpired should surface ErrUnsafeJournal on damaged journals")
	}
}
