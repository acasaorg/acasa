package appupdate

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// RollbackRetention is how long immutable rollback points and failed-update
	// data copies are kept before pruning (docs/architecture/app-updates.md).
	RollbackRetention = 7 * 24 * time.Hour

	// ManualPlanConfirmTTL is how long a ManualRollbackPlan stays valid so a
	// stale browser tab cannot silently wipe days of data beyond what the user confirmed.
	ManualPlanConfirmTTL = 15 * time.Minute

	// DefaultBtrfsMinFreeBytes is the minimum free space required before
	// starting an update on Btrfs.
	DefaultBtrfsMinFreeBytes uint64 = 256 << 20 // 256 MiB

	// DefaultResticMarginBytes is the extra safety headroom required on top of
	// 2x AppDataBytes when updating on ext4/XFS/other with restic.
	DefaultResticMarginBytes uint64 = 256 << 20 // 256 MiB
)

// Snapshot describes an immutable rollback point created after the app stops.
type Snapshot struct {
	ID       string
	ReadOnly bool // MUST be true; writable snapshots are refused
	Kind     StorageKind
}

// AppRuntime abstracts container lifecycle actions for one app.
type AppRuntime interface {
	Pull(ctx context.Context, appID string, digests map[string]string) error
	PreStopHook(ctx context.Context, appID string) error
	Stop(ctx context.Context, appID string) error
	Start(ctx context.Context, appID string, digests map[string]string) error
	HealthCheck(ctx context.Context, appID string) error
}

// Snapshotter abstracts Btrfs read-only snapshots and local restic backups.
// Implementations MUST treat immutable snapshots as strictly read-only, always
// clone/restore into a fresh writable copy on rollback, and satisfy idempotent
// crash-recovery semantics:
//   - MoveFailedDataAside(appID, appDataPath, updateID) must use a deterministic
//     target path for updateID and succeed idempotently if appDataPath was already
//     moved to that target before a power cut.
//   - RestoreFromImmutable(appID, appDataPath, snapshotID) must safely replace
//     any partial/aborted restore left at appDataPath by an earlier power cut.
type Snapshotter interface {
	WarmCopy(ctx context.Context, appID, appDataPath, updateID string) error
	CreateImmutable(ctx context.Context, appID, appDataPath, updateID string) (Snapshot, error)
	MoveFailedDataAside(ctx context.Context, appID, appDataPath, updateID string) (failedPath string, err error)
	RestoreFromImmutable(ctx context.Context, appID, appDataPath, snapshotID string) error
	DeleteSnapshot(ctx context.Context, appID, snapshotID string) error
	DeleteFailedData(ctx context.Context, failedPath string) error
}

// Gateway controls whether normal traffic can reach an app. During Step 2..5
// the door stays closed ("Updating, back in a moment") so only the health check
// can reach the app and no user writes are lost on rollback.
type Gateway interface {
	Close(ctx context.Context, appID, reason string) error
	Open(ctx context.Context, appID string) error
}

// SpaceChecker inspects free bytes on the filesystem hosting an app data path.
type SpaceChecker interface {
	FreeBytes(ctx context.Context, path string) (uint64, error)
}

// Notifier informs the user when a rollback occurs.
type Notifier interface {
	NotifyRollback(ctx context.Context, event RollbackNotice)
}

// RollbackNotice summarizes an automatic, crash-recovery, or manual rollback.
type RollbackNotice struct {
	AppID          string
	UpdateID       string
	FromVersion    string
	ToVersion      string
	Reason         string
	RollbackPoint  string
	FailedDataPath string
	Manual         bool
}

// Request specifies an app update to execute.
type Request struct {
	AppID                      string
	AppDataPath                string
	ExternalMediaPaths         []string // never included in rollback snapshots
	FromVersion                string
	ToVersion                  string
	FromDigests                map[string]string
	ToDigests                  map[string]string
	StorageKind                StorageKind
	SupportsRollback           bool // false disables automatic updates
	AppDataBytes               uint64
	AllowEmptyData             bool // required when StorageRestic and AppDataBytes == 0
	Manual                     bool // true if explicitly triggered by an admin
	MarkedBad                  bool
	BadVersions                map[string]bool
	ExposedPortsOutsideGateway bool // marks data as at risk during verification
	MinFreeMarginBytes         uint64
}

// Outcome reports the final state of an Update, Recover, or ExecuteManualRollback call.
type Outcome struct {
	UpdateID              string
	AppID                 string
	Step                  Step
	FromVersion           string
	ToVersion             string
	RollbackPointID       string
	RetentionUntil        time.Time
	FailedDataPath        string
	DataAtRiskDuringCheck bool
	RolledBack            bool
	RollbackReason        string
}

// ManualRollbackPlan tells the user the exact period of data that will be lost
// before they confirm a manual rollback within the 7-day retention window.
type ManualRollbackPlan struct {
	AppID               string
	UpdateID            string
	RollbackPointID     string
	FromVersion         string // version to restore
	CurrentVersion      string // version currently running
	PlannedAt           time.Time
	DataLossWindowStart time.Time
	DataLossWindowEnd   time.Time
	DataLossDuration    time.Duration
	RetentionUntil      time.Time
}

// Config configures an Orchestrator.
type Config struct {
	JournalDir  string
	Runtime     AppRuntime
	Snapshotter Snapshotter
	Gateway     Gateway
	Space       SpaceChecker
	Notifier    Notifier
	Now         func() time.Time
}

// Orchestrator runs strict-order app updates, crash recovery, manual rollbacks,
// and 7-day retention pruning.
type Orchestrator struct {
	store    *JournalStore
	runtime  AppRuntime
	snaps    Snapshotter
	gateway  Gateway
	space    SpaceChecker
	notifier Notifier
	now      func() time.Time

	mu     sync.Mutex
	active map[string]struct{}
}

// New creates an app-update Orchestrator backed by an os.Root-confined JournalStore.
func New(cfg Config) (*Orchestrator, error) {
	if cfg.Runtime == nil || cfg.Snapshotter == nil || cfg.Gateway == nil || cfg.Space == nil {
		return nil, ErrBadInput
	}
	store, err := OpenJournalStore(cfg.JournalDir)
	if err != nil {
		return nil, err
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Orchestrator{
		store:    store,
		runtime:  cfg.Runtime,
		snaps:    cfg.Snapshotter,
		gateway:  cfg.Gateway,
		space:    cfg.Space,
		notifier: cfg.Notifier,
		now:      nowFn,
		active:   make(map[string]struct{}),
	}, nil
}

// Close releases the underlying JournalStore directory handle.
func (o *Orchestrator) Close() error {
	if o == nil || o.store == nil {
		return nil
	}
	return o.store.Close()
}

// Update executes the strict 6-step update protocol with automatic rollback on
// failure. Every step is journaled and fsynced before its side effect runs.
func (o *Orchestrator) Update(ctx context.Context, req Request) (Outcome, error) {
	if err := validateRequest(req); err != nil {
		return Outcome{}, err
	}
	if !req.SupportsRollback && !req.Manual {
		return Outcome{}, ErrNoRollbackPoint
	}
	release, err := o.lockApp(req.AppID)
	if err != nil {
		return Outcome{}, err
	}
	defer release()

	prev, hasPrev, err := o.store.Read(req.AppID)
	if err != nil {
		return Outcome{}, err
	}
	if hasPrev && !prev.Step.IsTerminal() {
		return Outcome{}, ErrUpdateInProgress
	}

	// Step 1a: Preflight free-space check BEFORE pulling or stopping anything!
	freeBytes, err := o.space.FreeBytes(ctx, req.AppDataPath)
	if err != nil {
		return Outcome{}, err
	}
	requiredBytes, err := requiredFreeBytes(req)
	if err != nil {
		return Outcome{}, err
	}
	if freeBytes < requiredBytes {
		return Outcome{}, fmt.Errorf("%w: need %d bytes, have %d", ErrInsufficientSpace, requiredBytes, freeBytes)
	}

	now := o.now().UTC()
	var carriedRetained []RetainedArtifact
	var carriedActiveRollback *RollbackTarget
	if hasPrev {
		carriedRetained = slicesClone(prev.Retained)
		carriedActiveRollback = prev.ActiveRollback.clone()
	}

	rec := JournalRecord{
		UpdateID:                   rand.Text(),
		AppID:                      req.AppID,
		AppDataPath:                filepath.Clean(req.AppDataPath),
		AppDataBytes:               req.AppDataBytes,
		FromVersion:                req.FromVersion,
		ToVersion:                  req.ToVersion,
		FromDigests:                maps.Clone(req.FromDigests),
		ToDigests:                  maps.Clone(req.ToDigests),
		StorageKind:                req.StorageKind,
		Step:                       StepPreflight,
		StartedAt:                  now,
		UpdatedAt:                  now,
		ExposedPortsOutsideGateway: req.ExposedPortsOutsideGateway,
		DataAtRiskDuringCheck:      req.ExposedPortsOutsideGateway || !req.SupportsRollback,
		ActiveRollback:             carriedActiveRollback,
		Retained:                   carriedRetained,
	}
	if err := o.store.Write(rec); err != nil {
		return Outcome{}, err
	}

	// Step 1b: Pull new digests while the old version keeps running.
	if err := o.runtime.Pull(ctx, rec.AppID, maps.Clone(rec.ToDigests)); err != nil {
		return o.failBeforeMutation(rec, "pull failed", err)
	}
	// Step 1c: On non-Btrfs (ext4/XFS) with rollback enabled, run online warm copy while old app still runs.
	if req.SupportsRollback && rec.StorageKind == StorageRestic {
		if err := o.snaps.WarmCopy(ctx, rec.AppID, rec.AppDataPath, rec.UpdateID); err != nil {
			return o.failBeforeMutation(rec, "warm copy failed", err)
		}
	}

	// Step 2: Quiesce — close gateway door, run pre-stop hook, stop containers cleanly.
	if err := o.advance(&rec, StepQuiesce); err != nil {
		return Outcome{}, err
	}
	if err := o.gateway.Close(ctx, rec.AppID, "updating"); err != nil {
		return o.failBeforeMutation(rec, "gateway close failed", err)
	}
	if err := o.runtime.PreStopHook(ctx, rec.AppID); err != nil {
		return o.abortBeforeMutation(ctx, rec, false, "pre-stop hook failed", err)
	}
	if err := o.runtime.Stop(ctx, rec.AppID); err != nil {
		return o.abortBeforeMutation(ctx, rec, true, "stop failed", err)
	}

	// Step 3: Immutable rollback point — strictly AFTER stop and BEFORE new start!
	if req.SupportsRollback {
		if err := o.advance(&rec, StepSnapshot); err != nil {
			return o.abortBeforeMutation(ctx, rec, true, "journal write before snapshot failed", err)
		}
		snap, err := o.snaps.CreateImmutable(ctx, rec.AppID, rec.AppDataPath, rec.UpdateID)
		if err != nil {
			return o.abortBeforeMutation(ctx, rec, true, "rollback snapshot failed", err)
		}
		if !validSnapshotID(snap.ID) || !snap.ReadOnly || (snap.Kind != "" && snap.Kind != rec.StorageKind) {
			return o.abortBeforeMutation(ctx, rec, true, "invalid rollback snapshot", ErrInvalidSnapshot)
		}
		snapTime := o.now().UTC()
		rec.RollbackPointID = snap.ID
		rec.RollbackPointAt = snapTime
		rec.RetentionUntil = snapTime.Add(RollbackRetention)
		rec.UpdatedAt = snapTime
		rec.Retained = appendRetained(rec.Retained, RetainedArtifact{
			Kind:           ArtifactSnapshot,
			UpdateID:       rec.UpdateID,
			ID:             snap.ID,
			RetentionUntil: rec.RetentionUntil,
		})
		if err := o.store.Write(rec); err != nil {
			return o.abortBeforeMutation(ctx, rec, true, "journal write after snapshot failed", err)
		}
	}

	// Step 4: Start new version and verify behind the closed gateway door.
	if err := o.advance(&rec, StepStartNew); err != nil {
		// New version never started; restore old app cleanly without touching live data.
		return o.abortBeforeMutation(ctx, rec, true, "journal write before start failed", err)
	}
	if err := o.runtime.Start(ctx, rec.AppID, maps.Clone(rec.ToDigests)); err != nil {
		if !req.SupportsRollback {
			return o.failBeforeMutation(rec, "new version failed to start (no rollback point)", err)
		}
		return o.rollback(ctx, rec, "new version failed to start", false, err)
	}
	if err := o.advance(&rec, StepVerify); err != nil {
		if !req.SupportsRollback {
			return outcomeFromRecord(rec), err
		}
		return o.rollback(ctx, rec, "journal write before verify failed", false, err)
	}
	if err := o.runtime.HealthCheck(ctx, rec.AppID); err != nil {
		if !req.SupportsRollback {
			return o.failBeforeMutation(rec, "health check failed (no rollback point)", err)
		}
		return o.rollback(ctx, rec, "health check failed", false, err)
	}

	// Step 5: Health check passed — open the gateway and mark completed!
	if err := o.advance(&rec, StepOpen); err != nil {
		return outcomeFromRecord(rec), err
	}
	if err := o.gateway.Open(ctx, rec.AppID); err != nil {
		if !req.SupportsRollback {
			return outcomeFromRecord(rec), err
		}
		return o.rollback(ctx, rec, "gateway reopen failed", false, err)
	}
	if rec.RollbackPointID != "" {
		rec.ActiveRollback = &RollbackTarget{
			UpdateID:        rec.UpdateID,
			FromVersion:     rec.FromVersion,
			ToVersion:       rec.ToVersion,
			FromDigests:     maps.Clone(rec.FromDigests),
			RollbackPointID: rec.RollbackPointID,
			RollbackPointAt: rec.RollbackPointAt,
			RetentionUntil:  rec.RetentionUntil,
			AppDataBytes:    rec.AppDataBytes,
		}
	} else {
		// Manual update without rollback replaced the running version; older rollback points no longer match.
		rec.ActiveRollback = nil
	}
	if err := o.advance(&rec, StepCompleted); err != nil {
		return outcomeFromRecord(rec), err
	}
	return outcomeFromRecord(rec), nil
}

// Recover inspects the fsynced journal for appID after a crash or power cut and
// either finishes opening a verified update or restores the previous version cleanly.
// Returns err == nil whenever recovery reaches a safe terminal state.
func (o *Orchestrator) Recover(ctx context.Context, appID string) (Outcome, bool, error) {
	if !validAppID(appID) {
		return Outcome{}, false, ErrBadInput
	}
	release, err := o.lockApp(appID)
	if err != nil {
		return Outcome{}, false, err
	}
	defer release()

	rec, ok, err := o.store.Read(appID)
	if err != nil || !ok {
		return Outcome{}, ok, err
	}
	if rec.Step.IsTerminal() {
		return outcomeFromRecord(rec), true, nil
	}

	switch rec.Step {
	case StepPreflight:
		// Old version was never stopped and data was never touched.
		if err := o.gateway.Open(ctx, rec.AppID); err != nil {
			return outcomeFromRecord(rec), true, err
		}
		out, writeErr := o.markRecoveredFailed(rec, "interrupted during preflight")
		return out, true, writeErr

	case StepQuiesce, StepSnapshot:
		// New version NEVER started and live data is untouched — restart FromDigests
		// without moving healthy data aside (any unused snapshot stays tracked in Retained).
		if err := o.runtime.Start(ctx, rec.AppID, maps.Clone(rec.FromDigests)); err != nil {
			return outcomeFromRecord(rec), true, err
		}
		if err := o.gateway.Open(ctx, rec.AppID); err != nil {
			return outcomeFromRecord(rec), true, err
		}
		out, writeErr := o.markRecoveredFailed(rec, "interrupted during "+string(rec.Step))
		return out, true, writeErr

	case StepAskedBack:
		err := o.stay(ctx, rec)
		if done, ok, readErr := o.store.Read(appID); readErr == nil && ok {
			rec = done
		}
		return outcomeFromRecord(rec), true, err

	case StepStartNew, StepVerify, StepRollingBack:
		if rec.RollbackPointID == "" {
			return outcomeFromRecord(rec), true, ErrNoRollbackTarget
		}
		reason := rec.RollbackReason
		if reason == "" {
			reason = "interrupted during " + string(rec.Step)
		}
		// Recover returns err == nil when rollback reaches terminal StepRolledBack!
		rec.LastError = "interrupted by power cut"
		out, rbErr := o.rollback(ctx, rec, reason, false, nil)
		return out, true, rbErr

	case StepOpen:
		// Verification passed before power cut; finish opening gateway.
		if err := o.gateway.Open(ctx, rec.AppID); err != nil {
			return outcomeFromRecord(rec), true, err
		}
		if rec.RollbackPointID != "" {
			rec.ActiveRollback = &RollbackTarget{
				UpdateID:        rec.UpdateID,
				FromVersion:     rec.FromVersion,
				ToVersion:       rec.ToVersion,
				FromDigests:     maps.Clone(rec.FromDigests),
				RollbackPointID: rec.RollbackPointID,
				RollbackPointAt: rec.RollbackPointAt,
				RetentionUntil:  rec.RetentionUntil,
				AppDataBytes:    rec.AppDataBytes,
			}
		}
		if err := o.advance(&rec, StepCompleted); err != nil {
			return outcomeFromRecord(rec), true, err
		}
		return outcomeFromRecord(rec), true, nil

	default:
		return Outcome{}, true, ErrUnsafeJournal
	}
}

// RecoverAll runs Recover across every journaled app on startup and cleans orphan temp files.
func (o *Orchestrator) RecoverAll(ctx context.Context) ([]Outcome, error) {
	_ = o.store.CleanOrphanTemps()
	ids, err := o.store.ListAppIDs()
	if err != nil {
		return nil, err
	}
	var outcomes []Outcome
	var joined error
	for _, id := range ids {
		out, found, recErr := o.Recover(ctx, id)
		if found {
			outcomes = append(outcomes, out)
		}
		if recErr != nil {
			joined = errors.Join(joined, fmt.Errorf("%s: %w", id, recErr))
		}
	}
	return outcomes, joined
}

// PlanManualRollback returns the exact period of data that will be lost if the
// user rolls back appID to its unexpired 7-day rollback point.
func (o *Orchestrator) PlanManualRollback(appID string) (ManualRollbackPlan, error) {
	if !validAppID(appID) {
		return ManualRollbackPlan{}, ErrBadInput
	}
	rec, ok, err := o.store.Read(appID)
	if err != nil {
		return ManualRollbackPlan{}, err
	}
	if !ok || !rec.Step.IsTerminal() || rec.ActiveRollback == nil {
		return ManualRollbackPlan{}, ErrNoRollbackTarget
	}
	target := rec.ActiveRollback
	now := o.now().UTC()
	if !now.Before(target.RetentionUntil) {
		return ManualRollbackPlan{}, ErrRollbackExpired
	}
	end := now
	if end.Before(target.RollbackPointAt) {
		end = target.RollbackPointAt
	}
	return ManualRollbackPlan{
		AppID:               rec.AppID,
		UpdateID:            target.UpdateID,
		RollbackPointID:     target.RollbackPointID,
		FromVersion:         target.FromVersion,
		CurrentVersion:      target.ToVersion,
		PlannedAt:           now,
		DataLossWindowStart: target.RollbackPointAt,
		DataLossWindowEnd:   end,
		DataLossDuration:    end.Sub(target.RollbackPointAt),
		RetentionUntil:      target.RetentionUntil,
	}, nil
}

// ExecuteManualRollback performs a user-confirmed manual rollback within the
// 7-day retention window, verifying the plan matches the active rollback point,
// has not gone stale (> ManualPlanConfirmTTL), and has enough space on restic.
func (o *Orchestrator) ExecuteManualRollback(ctx context.Context, plan ManualRollbackPlan) (Outcome, error) {
	if !validAppID(plan.AppID) || !validToken(plan.UpdateID, 128) || !validSnapshotID(plan.RollbackPointID) || plan.PlannedAt.IsZero() {
		return Outcome{}, ErrBadInput
	}
	release, err := o.lockApp(plan.AppID)
	if err != nil {
		return Outcome{}, err
	}
	defer release()

	rec, ok, err := o.store.Read(plan.AppID)
	if err != nil {
		return Outcome{}, err
	}
	if !ok || !rec.Step.IsTerminal() || rec.ActiveRollback == nil {
		return Outcome{}, ErrNoRollbackTarget
	}
	target := rec.ActiveRollback
	if target.UpdateID != plan.UpdateID || target.RollbackPointID != plan.RollbackPointID {
		return Outcome{}, ErrPlanMismatch
	}
	now := o.now().UTC()
	if !now.Before(target.RetentionUntil) {
		return Outcome{}, ErrRollbackExpired
	}
	if now.Sub(plan.PlannedAt) > ManualPlanConfirmTTL || plan.PlannedAt.After(now.Add(time.Minute)) {
		return Outcome{}, ErrPlanStale
	}

	// On restic/ext4, verify enough free space exists to restore before stopping the app.
	if rec.StorageKind == StorageRestic {
		freeBytes, err := o.space.FreeBytes(ctx, rec.AppDataPath)
		if err != nil {
			return Outcome{}, err
		}
		need := target.AppDataBytes + DefaultResticMarginBytes
		if freeBytes < need {
			return Outcome{}, fmt.Errorf("%w: need %d bytes for manual rollback, have %d", ErrInsufficientSpace, need, freeBytes)
		}
	}

	// People may use the app until its door is closed, and what they agreed to lose
	// counts only for now. So until the app has stopped, every failure and every power
	// cut leaves the running version in place, and somebody has to ask again.
	asked := rec.clone()
	asked.Step, asked.StepBefore = StepAskedBack, rec.Step
	asked.UpdatedAt = now
	if err := o.store.Write(asked); err != nil {
		return outcomeFromRecord(rec), errors.Join(err, o.stay(ctx, asked))
	}
	if err := o.gateway.Close(ctx, rec.AppID, "rolling_back"); err != nil {
		return outcomeFromRecord(rec), errors.Join(fmt.Errorf("close the door: %w", err), o.stay(ctx, asked))
	}
	if err := o.runtime.Stop(ctx, rec.AppID); err != nil {
		return outcomeFromRecord(rec), errors.Join(fmt.Errorf("stop the app: %w", err), o.stay(ctx, asked))
	}

	rbRec := rec.clone()
	rbRec.UpdateID = target.UpdateID
	rbRec.FromVersion = target.FromVersion
	rbRec.ToVersion = target.ToVersion
	rbRec.FromDigests = maps.Clone(target.FromDigests)
	rbRec.RollbackPointID = target.RollbackPointID
	rbRec.RollbackPointAt = target.RollbackPointAt
	rbRec.RetentionUntil = target.RetentionUntil
	rbRec.FailedDataPath = ""
	rbRec.MovedFailedDataAside = false
	rbRec.RestoredFromSnapshot = false
	rbRec.ActiveRollback = nil
	rbRec.Step = StepRollingBack
	rbRec.UpdatedAt = o.now().UTC()
	if err := o.store.Write(rbRec); err != nil {
		return outcomeFromRecord(rec), errors.Join(err, o.stay(ctx, asked))
	}

	return o.rollback(ctx, rbRec, "manual rollback requested by user", true, nil)
}

// stay keeps the version that ran when somebody asked to go back.
func (o *Orchestrator) stay(ctx context.Context, rec JournalRecord) error {
	ctx = context.WithoutCancel(ctx)
	if !o.mayOpen(rec.AppID) {
		return fmt.Errorf("%w: the door stays closed until the next recovery", ErrUnsafeJournal)
	}
	running := rec.FromDigests
	if rec.StepBefore == StepCompleted {
		running = rec.ToDigests
	}
	if err := o.runtime.Start(ctx, rec.AppID, maps.Clone(running)); err != nil {
		return fmt.Errorf("start the app again: %w", err)
	}
	if err := o.gateway.Open(ctx, rec.AppID); err != nil {
		return fmt.Errorf("open the door again: %w", err)
	}
	rec.Step, rec.StepBefore = rec.StepBefore, ""
	rec.UpdatedAt = o.now().UTC()
	return o.store.Write(rec)
}

// mayOpen looks at what a restart would find. When a write fails, the disk can
// still hold it. If the journal says there that the data goes back, nobody may
// write anything new until that has happened.
func (o *Orchestrator) mayOpen(appID string) bool {
	rec, ok, err := o.store.Read(appID)
	if err != nil || !ok {
		return false
	}
	switch rec.Step {
	case StepStartNew, StepVerify, StepRollingBack:
		return false
	default:
		return true
	}
}

// PruneExpired deletes every retained rollback snapshot and failed-update data
// copy whose independent 7-day retention deadline has elapsed, plus orphan temp files.
func (o *Orchestrator) PruneExpired(ctx context.Context) (int, error) {
	_ = o.store.CleanOrphanTemps()
	appIDs, err := o.store.ListAppIDs()
	if err != nil {
		return 0, err
	}
	pruned := 0
	var joined error
	for _, appID := range appIDs {
		release, lockErr := o.lockApp(appID)
		if lockErr != nil {
			continue // app currently updating; skip safely
		}
		rec, ok, readErr := o.store.Read(appID)
		if readErr != nil {
			joined = errors.Join(joined, fmt.Errorf("%s: %w", appID, readErr))
			release()
			continue
		}
		if !ok || !rec.Step.IsTerminal() {
			release()
			continue
		}
		now := o.now().UTC()
		var kept []RetainedArtifact
		changed := false
		deletedAny := false
		for _, art := range rec.Retained {
			if now.Before(art.RetentionUntil) {
				kept = append(kept, art)
				continue
			}
			var delErr error
			switch art.Kind {
			case ArtifactSnapshot:
				delErr = o.snaps.DeleteSnapshot(ctx, rec.AppID, art.ID)
			case ArtifactFailedData:
				delErr = o.snaps.DeleteFailedData(ctx, art.ID)
			}
			if delErr != nil {
				joined = errors.Join(joined, fmt.Errorf("%s (%s %s): %w", appID, art.Kind, art.ID, delErr))
				kept = append(kept, art)
				continue
			}
			changed = true
			deletedAny = true
			if rec.ActiveRollback != nil && art.Kind == ArtifactSnapshot && rec.ActiveRollback.RollbackPointID == art.ID {
				rec.ActiveRollback = nil
			}
		}
		if changed {
			rec.Retained = kept
			rec.UpdatedAt = now
			if writeErr := o.store.Write(rec); writeErr != nil {
				joined = errors.Join(joined, fmt.Errorf("%s: write journal: %w", appID, writeErr))
			} else if deletedAny {
				pruned++
			}
		}
		release()
	}
	return pruned, joined
}

// Journal returns the current durable journal record for appID, if any.
func (o *Orchestrator) Journal(appID string) (JournalRecord, bool, error) {
	rec, ok, err := o.store.Read(appID)
	if err != nil || !ok {
		return JournalRecord{}, ok, err
	}
	return rec.clone(), true, nil
}

func (o *Orchestrator) rollback(ctx context.Context, rec JournalRecord, reason string, manual bool, cause error) (Outcome, error) {
	if rec.RollbackPointID == "" {
		return Outcome{}, errors.Join(cause, ErrNoRollbackTarget)
	}
	// Detach from a canceled/expired update context so rollback always completes!
	rbCtx := context.WithoutCancel(ctx)

	now := o.now().UTC()
	rec.Step = StepRollingBack
	rec.RollbackReason = reason
	if cause != nil {
		rec.LastError = cause.Error()
	}
	rec.UpdatedAt = now
	if err := o.store.Write(rec); err != nil {
		return outcomeFromRecord(rec), errors.Join(cause, err)
	}

	// Ensure the gateway door is closed before stopping/replacing data.
	if err := o.gateway.Close(rbCtx, rec.AppID, "rolling_back"); err != nil {
		return outcomeFromRecord(rec), errors.Join(cause, fmt.Errorf("rollback close gateway: %w", err))
	}
	if err := o.runtime.Stop(rbCtx, rec.AppID); err != nil {
		return outcomeFromRecord(rec), errors.Join(cause, fmt.Errorf("rollback stop failed: %w", err))
	}

	// Idempotent across a second power cut during rollback: Snapshotter must
	// handle already-moved data for rec.UpdateID cleanly.
	if !rec.MovedFailedDataAside {
		failedPath, err := o.snaps.MoveFailedDataAside(rbCtx, rec.AppID, rec.AppDataPath, rec.UpdateID)
		if err != nil {
			return outcomeFromRecord(rec), errors.Join(cause, fmt.Errorf("rollback move failed data aside: %w", err))
		}
		if !validAbsDataPath(failedPath) {
			return outcomeFromRecord(rec), errors.Join(cause, ErrUnsafeJournal)
		}
		moveNow := o.now().UTC()
		rec.FailedDataPath = failedPath
		rec.MovedFailedDataAside = true
		rec.UpdatedAt = moveNow
		rec.Retained = appendRetained(rec.Retained, RetainedArtifact{
			Kind:           ArtifactFailedData,
			UpdateID:       rec.UpdateID,
			ID:             failedPath,
			RetentionUntil: moveNow.Add(RollbackRetention),
		})
		if err := o.store.Write(rec); err != nil {
			return outcomeFromRecord(rec), errors.Join(cause, err)
		}
	}
	if !rec.RestoredFromSnapshot {
		if err := o.snaps.RestoreFromImmutable(rbCtx, rec.AppID, rec.AppDataPath, rec.RollbackPointID); err != nil {
			return outcomeFromRecord(rec), errors.Join(cause, fmt.Errorf("rollback restore from immutable snapshot: %w", err))
		}
		rec.RestoredFromSnapshot = true
		rec.UpdatedAt = o.now().UTC()
		if err := o.store.Write(rec); err != nil {
			return outcomeFromRecord(rec), errors.Join(cause, err)
		}
	}
	if err := o.runtime.Start(rbCtx, rec.AppID, maps.Clone(rec.FromDigests)); err != nil {
		return outcomeFromRecord(rec), errors.Join(cause, fmt.Errorf("rollback start old version: %w", err))
	}
	if err := o.gateway.Open(rbCtx, rec.AppID); err != nil {
		return outcomeFromRecord(rec), errors.Join(cause, fmt.Errorf("rollback reopen gateway: %w", err))
	}
	if err := o.advance(&rec, StepRolledBack); err != nil {
		return outcomeFromRecord(rec), errors.Join(cause, err)
	}
	if o.notifier != nil {
		o.notifier.NotifyRollback(rbCtx, RollbackNotice{
			AppID:          rec.AppID,
			UpdateID:       rec.UpdateID,
			FromVersion:    rec.FromVersion,
			ToVersion:      rec.ToVersion,
			Reason:         reason,
			RollbackPoint:  rec.RollbackPointID,
			FailedDataPath: rec.FailedDataPath,
			Manual:         manual,
		})
	}
	return outcomeFromRecord(rec), cause
}

// abortBeforeMutation restores the old app and reopens the gateway after a
// failure before StepStartNew. Only marks StepFailed if restoration succeeded;
// otherwise leaves the non-terminal journal so Recover() finishes restoring.
func (o *Orchestrator) abortBeforeMutation(ctx context.Context, rec JournalRecord, restartOld bool, reason string, cause error) (Outcome, error) {
	rbCtx := context.WithoutCancel(ctx)
	if restartOld {
		if startErr := o.runtime.Start(rbCtx, rec.AppID, maps.Clone(rec.FromDigests)); startErr != nil {
			return outcomeFromRecord(rec), errors.Join(cause, fmt.Errorf("restart old version: %w", startErr))
		}
	}
	if openErr := o.gateway.Open(rbCtx, rec.AppID); openErr != nil {
		return outcomeFromRecord(rec), errors.Join(cause, fmt.Errorf("reopen gateway: %w", openErr))
	}
	return o.failBeforeMutation(rec, reason, cause)
}

func (o *Orchestrator) failBeforeMutation(rec JournalRecord, reason string, cause error) (Outcome, error) {
	rec.Step = StepFailed
	rec.RollbackReason = reason
	if cause != nil {
		rec.LastError = cause.Error()
	}
	rec.UpdatedAt = o.now().UTC()
	if writeErr := o.store.Write(rec); writeErr != nil {
		return outcomeFromRecord(rec), errors.Join(cause, writeErr)
	}
	return outcomeFromRecord(rec), cause
}

func (o *Orchestrator) markRecoveredFailed(rec JournalRecord, reason string) (Outcome, error) {
	rec.Step = StepFailed
	rec.RollbackReason = reason
	rec.LastError = "interrupted by power cut"
	rec.UpdatedAt = o.now().UTC()
	if err := o.store.Write(rec); err != nil {
		return outcomeFromRecord(rec), err
	}
	return outcomeFromRecord(rec), nil
}

func (o *Orchestrator) advance(rec *JournalRecord, next Step) error {
	rec.Step = next
	rec.UpdatedAt = o.now().UTC()
	return o.store.Write(*rec)
}

func (o *Orchestrator) lockApp(appID string) (func(), error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, busy := o.active[appID]; busy {
		return nil, ErrUpdateInProgress
	}
	o.active[appID] = struct{}{}
	return func() {
		o.mu.Lock()
		delete(o.active, appID)
		o.mu.Unlock()
	}, nil
}

func outcomeFromRecord(rec JournalRecord) Outcome {
	return Outcome{
		UpdateID:              rec.UpdateID,
		AppID:                 rec.AppID,
		Step:                  rec.Step,
		FromVersion:           rec.FromVersion,
		ToVersion:             rec.ToVersion,
		RollbackPointID:       rec.RollbackPointID,
		RetentionUntil:        rec.RetentionUntil,
		FailedDataPath:        rec.FailedDataPath,
		DataAtRiskDuringCheck: rec.DataAtRiskDuringCheck,
		RolledBack:            rec.Step == StepRolledBack,
		RollbackReason:        rec.RollbackReason,
	}
}

func appendRetained(list []RetainedArtifact, item RetainedArtifact) []RetainedArtifact {
	for _, existing := range list {
		if existing.Kind == item.Kind && existing.ID == item.ID {
			return list
		}
	}
	return append(list, item)
}

func slicesClone[T any](in []T) []T {
	if len(in) == 0 {
		return nil
	}
	out := make([]T, len(in))
	copy(out, in)
	return out
}

func validateRequest(req Request) error {
	if !validAppID(req.AppID) || !validVersion(req.FromVersion) || !validVersion(req.ToVersion) {
		return ErrBadInput
	}
	if req.MarkedBad || req.BadVersions[req.ToVersion] {
		return ErrBadVersion
	}
	if req.StorageKind != StorageBtrfs && req.StorageKind != StorageRestic {
		return ErrBadInput
	}
	if !validAbsDataPath(req.AppDataPath) {
		return ErrBadInput
	}
	cleanAppData := filepath.Clean(req.AppDataPath)
	for _, media := range req.ExternalMediaPaths {
		if !validAbsDataPath(media) {
			return ErrBadInput
		}
		if pathsOverlap(cleanAppData, filepath.Clean(media)) {
			return ErrBadInput
		}
	}
	if !validDigests(req.FromDigests) || !validDigests(req.ToDigests) {
		return ErrBadInput
	}
	if req.StorageKind == StorageRestic && req.SupportsRollback && req.AppDataBytes == 0 && !req.AllowEmptyData {
		return ErrBadInput
	}
	return nil
}

func pathsOverlap(a, b string) bool {
	if a == b {
		return true
	}
	if rel, err := filepath.Rel(a, b); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
		return true
	}
	if rel, err := filepath.Rel(b, a); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
		return true
	}
	return false
}

func requiredFreeBytes(req Request) (uint64, error) {
	switch req.StorageKind {
	case StorageBtrfs:
		return max(DefaultBtrfsMinFreeBytes, req.MinFreeMarginBytes), nil
	case StorageRestic:
		margin := max(DefaultResticMarginBytes, req.MinFreeMarginBytes)
		if !req.SupportsRollback {
			return margin, nil
		}
		// Need 2x AppDataBytes (1x for restic copy + 1x for rollback, keeping failed data 7 days) + margin.
		if req.AppDataBytes > (^uint64(0)-margin)/2 {
			return 0, ErrInsufficientSpace
		}
		return 2*req.AppDataBytes + margin, nil
	default:
		return 0, ErrBadInput
	}
}
