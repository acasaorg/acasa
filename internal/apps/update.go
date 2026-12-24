package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// RollbackKind describes how an app's data disk takes immutable rollback points.
type RollbackKind string

const (
	// RollbackNone means no snapshot/backup rollback point is available (auto-updates stay off).
	RollbackNone RollbackKind = "none"
	// RollbackBtrfs uses instant read-only Btrfs subvolume snapshots (-r).
	RollbackBtrfs RollbackKind = "btrfs"
	// RollbackRestic uses two-pass local restic copies (warm online copy + quiesced final copy).
	RollbackRestic RollbackKind = "restic"
)

// UpdateStepName enumerates the strict Spike 2 update sequence.
type UpdateStepName string

const (
	// StepPreflight checks versions, rollback capability, and free space.
	StepPreflight UpdateStepName = "preflight"
	// StepPull pulls new image digests with zero downtime.
	StepPull UpdateStepName = "pull"
	// StepOnlineCopy takes a warm online restic copy on non-Btrfs while the old app runs.
	StepOnlineCopy UpdateStepName = "online_copy"
	// StepMaintenance closes the gateway door to all normal traffic.
	StepMaintenance UpdateStepName = "maintenance"
	// StepQuiesce stops the old containers cleanly so databases flush WALs.
	StepQuiesce UpdateStepName = "quiesce"
	// StepRollbackPoint creates the immutable snapshot after containers stop.
	StepRollbackPoint UpdateStepName = "rollback_point"
	// StepStartAndCheck starts the new version and verifies health through the internal token.
	StepStartAndCheck UpdateStepName = "start_and_check"
	// StepOpen re-opens the gateway door after verification passes.
	StepOpen UpdateStepName = "open"
	// StepRollback stops the broken version, restores code+data from the untouched rollback point, and restarts the old version.
	StepRollback UpdateStepName = "rollback"
)

const defaultRollbackTimeout = 5 * time.Minute

// UpdateJournal is fsynced before every step so a power cut leads to clear recovery.
type UpdateJournal struct {
	AppID           string           `json:"app_id"`
	FromVersion     string           `json:"from_version"`
	ToVersion       string           `json:"to_version"`
	RollbackKind    RollbackKind     `json:"rollback_kind"`
	RollbackRef     string           `json:"rollback_ref,omitempty"`
	CurrentStep     UpdateStepName   `json:"current_step"`
	CompletedSteps  []UpdateStepName `json:"completed_steps"`
	RolledBack      bool             `json:"rolled_back"`
	FailedCopyUntil *time.Time       `json:"failed_copy_until,omitempty"`
	StartedAt       time.Time        `json:"started_at"`
	UpdatedAt       time.Time        `json:"updated_at"`
}

// UpdateRequest describes one app update operation.
type UpdateRequest struct {
	AppID           string
	FromVersion     string
	ToVersion       string
	Automatic       bool
	RollbackKind    RollbackKind
	AppDataBytes    uint64
	FreeBytes       uint64
	BlockedVersions []string
}

// UpdateOps abstracts the runtime operations of an app update so tests can
// verify the exact Spike 2 step ordering, gateway maintenance gating, and
// rollback invariants without running Docker on the host PC.
type UpdateOps interface {
	PullImages(ctx context.Context, appID, version string) error
	WarmCopy(ctx context.Context, appID string) error
	QuiesceStop(ctx context.Context, appID string) error
	CreateRollbackPoint(ctx context.Context, appID string, kind RollbackKind) (ref string, err error)
	EnterMaintenance(appID string) (healthToken string, err error)
	ExitMaintenance(appID string)
	StartVersion(ctx context.Context, appID, version string) error
	CheckHealth(ctx context.Context, appID, healthToken string) error
	StopBrokenAndRestore(ctx context.Context, appID string, kind RollbackKind, rollbackRef, oldVersion string) error
}

// UpdateResult summarizes the final state of RunUpdate or Recover.
type UpdateResult struct {
	Succeeded       bool
	RolledBack      bool
	RollbackRef     string
	FailedCopyUntil *time.Time
	FailureErr      error
}

// UpdateManager enforces the strict quiesced update & rollback order from
// docs/architecture/app-updates.md with an fsynced crash-recovery journal.
type UpdateManager struct {
	ops         UpdateOps
	journalPath string
	now         func() time.Time
	opMu        sync.Mutex
}

// NewUpdateManager creates an UpdateManager persisting its journal at journalPath.
func NewUpdateManager(ops UpdateOps, journalPath string) *UpdateManager {
	return &UpdateManager{
		ops:         ops,
		journalPath: journalPath,
		now:         time.Now,
	}
}

// LoadJournal reads any interrupted UpdateJournal left on disk after a crash.
func (m *UpdateManager) LoadJournal() (UpdateJournal, error) {
	data, err := os.ReadFile(m.journalPath) //nolint:gosec // managed update journal path
	if err != nil {
		return UpdateJournal{}, err
	}
	var j UpdateJournal
	if err := json.Unmarshal(data, &j); err != nil {
		return UpdateJournal{}, fmt.Errorf("parse update journal: %w", err)
	}
	return j, nil
}

// Recover inspects an interrupted update journal after a crash or power cut and
// brings the app back to a known safe state (restarting FromVersion if data was
// untouched, or rolling back from RollbackRef if StartAndCheck was interrupted).
func (m *UpdateManager) Recover(ctx context.Context) (UpdateResult, error) {
	if !m.opMu.TryLock() {
		return UpdateResult{}, ErrUpdateJournalOpen
	}
	defer m.opMu.Unlock()

	j, err := m.LoadJournal()
	if err != nil {
		return UpdateResult{}, err
	}
	if !appIDRe.MatchString(j.AppID) || j.FromVersion == "" {
		return UpdateResult{}, errors.New("corrupt update journal")
	}

	rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultRollbackTimeout)
	defer cancel()

	// If we never reached StartAndCheck (or never modified data), simply restart FromVersion.
	if !slices.Contains(j.CompletedSteps, StepStartAndCheck) && j.CurrentStep != StepStartAndCheck && j.CurrentStep != StepRollback {
		if slices.Contains(j.CompletedSteps, StepQuiesce) || j.CurrentStep == StepQuiesce {
			if err := m.ops.StartVersion(rbCtx, j.AppID, j.FromVersion); err != nil {
				return UpdateResult{}, err
			}
		}
		m.ops.ExitMaintenance(j.AppID)
		if err := m.removeJournal(); err != nil {
			return UpdateResult{}, err
		}
		return UpdateResult{Succeeded: false, RolledBack: true, RollbackRef: j.RollbackRef}, nil
	}

	// StartAndCheck or Rollback was interrupted: restore from untouched RollbackRef.
	if j.RollbackKind == RollbackNone || j.RollbackRef == "" {
		return UpdateResult{}, errors.New("cannot recover interrupted update without a rollback point")
	}
	keepUntil := m.now().UTC().Add(7 * 24 * time.Hour)
	j.FailedCopyUntil = &keepUntil
	if err := m.advance(&j, StepRollback, func() error {
		return m.ops.StopBrokenAndRestore(rbCtx, j.AppID, j.RollbackKind, j.RollbackRef, j.FromVersion)
	}); err != nil {
		return UpdateResult{}, err
	}
	m.ops.ExitMaintenance(j.AppID)
	if err := m.removeJournal(); err != nil {
		return UpdateResult{}, err
	}
	return UpdateResult{
		Succeeded:       false,
		RolledBack:      true,
		RollbackRef:     j.RollbackRef,
		FailedCopyUntil: &keepUntil,
	}, nil
}

// RunUpdate executes an app update strictly in Spike 2 order:
//  1. Preflight (bad-version refusal, rollback capability, overflow-safe free space)
//  2. Pull new image digests (zero downtime) + warm online restic copy on non-Btrfs
//  3. Close gateway door (EnterMaintenance) BEFORE stopping containers
//  4. Quiesce & stop old containers cleanly (flush database WALs)
//  5. Take immutable rollback point (read-only Btrfs snapshot or final restic snapshot)
//  6. Start new version, verify health with healthToken only
//  7. If healthy: open gateway door BEFORE clearing journal. If unhealthy: roll back
//     code + data together with context.WithoutCancel, open door ONLY if rollback succeeds.
//     If rollback fails, keep gateway door CLOSED so users never hit broken state.
func (m *UpdateManager) RunUpdate(ctx context.Context, req UpdateRequest) (UpdateResult, error) {
	if !appIDRe.MatchString(req.AppID) {
		return UpdateResult{}, fmt.Errorf("%w: %q", ErrInvalidAppID, req.AppID)
	}
	if req.ToVersion == "" || (req.RollbackKind != RollbackNone && req.FromVersion == "") {
		return UpdateResult{}, errors.New("from_version and to_version are required")
	}
	switch req.RollbackKind {
	case RollbackNone, RollbackBtrfs, RollbackRestic:
	default:
		return UpdateResult{}, fmt.Errorf("invalid rollback kind %q", req.RollbackKind)
	}
	if slices.Contains(req.BlockedVersions, req.ToVersion) {
		return UpdateResult{}, fmt.Errorf("%w: %s", ErrVersionBlocked, req.ToVersion)
	}
	if req.Automatic && req.RollbackKind == RollbackNone {
		return UpdateResult{}, ErrNoRollbackMethod
	}
	if err := checkUpdateFreeSpace(req); err != nil {
		return UpdateResult{}, err
	}

	if !m.opMu.TryLock() {
		return UpdateResult{}, ErrUpdateJournalOpen
	}
	defer m.opMu.Unlock()

	now := m.now().UTC()
	j := UpdateJournal{
		AppID:        req.AppID,
		FromVersion:  req.FromVersion,
		ToVersion:    req.ToVersion,
		RollbackKind: req.RollbackKind,
		CurrentStep:  StepPreflight,
		StartedAt:    now,
		UpdatedAt:    now,
	}
	// Atomically claim the journal file with O_CREATE|O_EXCL so two processes
	// cannot clobber each other.
	if err := m.createInitialJournal(j); err != nil {
		return UpdateResult{}, err
	}
	j.CompletedSteps = append(j.CompletedSteps, StepPreflight)

	// Step 2: Pull images while the old app keeps running.
	if err := m.advance(&j, StepPull, func() error {
		return m.ops.PullImages(ctx, req.AppID, req.ToVersion)
	}); err != nil {
		_ = m.removeJournal()
		return UpdateResult{}, err
	}

	// On ext4/non-Btrfs, take the warm online copy while the old app is still running.
	if req.RollbackKind == RollbackRestic {
		if err := m.advance(&j, StepOnlineCopy, func() error {
			return m.ops.WarmCopy(ctx, req.AppID)
		}); err != nil {
			_ = m.removeJournal()
			return UpdateResult{}, err
		}
	}

	// Step 3: Close gateway door BEFORE quiescing so in-flight user writes drain cleanly.
	var healthToken string
	if err := m.advance(&j, StepMaintenance, func() error {
		var merr error
		healthToken, merr = m.ops.EnterMaintenance(req.AppID)
		return merr
	}); err != nil {
		_ = m.removeJournal()
		return UpdateResult{}, err
	}

	// Step 4: Quiesce and stop containers cleanly before snapshotting.
	if err := m.advance(&j, StepQuiesce, func() error {
		return m.ops.QuiesceStop(ctx, req.AppID)
	}); err != nil {
		return UpdateResult{}, err
	}

	// Step 5: Take immutable rollback point after containers stopped.
	if req.RollbackKind != RollbackNone {
		if err := m.advance(&j, StepRollbackPoint, func() error {
			ref, err := m.ops.CreateRollbackPoint(ctx, req.AppID, req.RollbackKind)
			if err != nil {
				return err
			}
			if ref == "" {
				return errors.New("empty rollback reference returned")
			}
			j.RollbackRef = ref
			return nil
		}); err != nil {
			// Data is untouched; best-effort restart of FromVersion before returning error.
			rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultRollbackTimeout)
			if startErr := m.ops.StartVersion(rbCtx, req.AppID, req.FromVersion); startErr == nil {
				m.ops.ExitMaintenance(req.AppID)
				_ = m.removeJournal()
			}
			cancel()
			return UpdateResult{}, err
		}
	}

	// Step 6: Start new version and verify health with healthToken only.
	checkErr := m.advance(&j, StepStartAndCheck, func() error {
		if err := m.ops.StartVersion(ctx, req.AppID, req.ToVersion); err != nil {
			return err
		}
		return m.ops.CheckHealth(ctx, req.AppID, healthToken)
	})
	if checkErr == nil {
		m.ops.ExitMaintenance(req.AppID)
		j.CurrentStep = StepOpen
		j.CompletedSteps = append(j.CompletedSteps, StepOpen)
		j.UpdatedAt = m.now().UTC()
		if err := m.writeJournal(j); err != nil {
			return UpdateResult{}, err
		}
		if err := m.removeJournal(); err != nil {
			return UpdateResult{}, err
		}
		return UpdateResult{Succeeded: true, RollbackRef: j.RollbackRef}, nil
	}

	// Health check or start failed: if no rollback point exists, keep gateway door
	// CLOSED so users never interact with the broken version.
	if req.RollbackKind == RollbackNone {
		return UpdateResult{Succeeded: false, FailureErr: checkErr}, checkErr
	}

	// Run automatic rollback with context.WithoutCancel so a check timeout never
	// aborts rollback mid-flight.
	keepUntil := m.now().UTC().Add(7 * 24 * time.Hour)
	j.FailedCopyUntil = &keepUntil
	rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultRollbackTimeout)
	defer cancel()
	if rbErr := m.advance(&j, StepRollback, func() error {
		return m.ops.StopBrokenAndRestore(rbCtx, req.AppID, req.RollbackKind, j.RollbackRef, req.FromVersion)
	}); rbErr != nil {
		// Keep gateway door CLOSED on failed rollback!
		return UpdateResult{Succeeded: false, FailureErr: errors.Join(checkErr, rbErr)}, errors.Join(checkErr, rbErr)
	}

	// Rollback succeeded and old version is restored: re-open door BEFORE clearing journal.
	m.ops.ExitMaintenance(req.AppID)
	j.RolledBack = true
	j.UpdatedAt = m.now().UTC()
	if err := m.writeJournal(j); err != nil {
		return UpdateResult{}, err
	}
	if err := m.removeJournal(); err != nil {
		return UpdateResult{}, err
	}
	return UpdateResult{
		Succeeded:       false,
		RolledBack:      true,
		RollbackRef:     j.RollbackRef,
		FailedCopyUntil: &keepUntil,
		FailureErr:      checkErr,
	}, nil
}

func checkUpdateFreeSpace(req UpdateRequest) error {
	const baseBuffer uint64 = 128 << 20 // 128 MiB minimum headroom
	var needed uint64
	switch req.RollbackKind {
	case RollbackRestic:
		// Spike 2 rule: ext4 needs 2x app data + buffer; guard against uint64 overflow.
		if req.AppDataBytes > (math.MaxUint64-baseBuffer)/2 {
			return fmt.Errorf("%w: app data size overflows free-space check", ErrInsufficientSpace)
		}
		needed = req.AppDataBytes*2 + baseBuffer
	default:
		needed = baseBuffer
	}
	if req.FreeBytes < needed {
		return fmt.Errorf("%w: need %d bytes, have %d", ErrInsufficientSpace, needed, req.FreeBytes)
	}
	return nil
}

func (m *UpdateManager) advance(j *UpdateJournal, step UpdateStepName, fn func() error) error {
	j.CurrentStep = step
	j.UpdatedAt = m.now().UTC()
	if err := m.writeJournal(*j); err != nil {
		return err
	}
	if err := fn(); err != nil {
		return err
	}
	j.CompletedSteps = append(j.CompletedSteps, step)
	j.UpdatedAt = m.now().UTC()
	return m.writeJournal(*j)
}

func (m *UpdateManager) createInitialJournal(j UpdateJournal) error {
	data, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(m.journalPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(m.journalPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // managed update journal path
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return ErrUpdateJournalOpen
		}
		return err
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		_ = f.Close()
		_ = os.Remove(m.journalPath)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(m.journalPath)
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return syncDirPath(dir)
}

func (m *UpdateManager) writeJournal(j UpdateJournal) (err error) {
	data, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(m.journalPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".app-update-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	if err = f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err = f.Write(append(data, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp, m.journalPath); err != nil { //nolint:forbidigo // atomically replacing acasa's own update journal
		return err
	}
	return syncDirPath(dir)
}

func (m *UpdateManager) removeJournal() error {
	if err := os.Remove(m.journalPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return syncDirPath(filepath.Dir(m.journalPath))
}

func syncDirPath(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // managed journal directory
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
