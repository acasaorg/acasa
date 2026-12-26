package appupdate

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	journalFilePerm = 0o600
	journalDirPerm  = 0o700
	maxJournalBytes = 256 * 1024
)

// Step records the exact stage reached by an app update or rollback.
// Each step is persisted and fsynced to disk BEFORE its side effect executes.
type Step string

// Ordered lifecycle steps for an app update journal.
const (
	StepPreflight   Step = "preflight"
	StepQuiesce     Step = "quiesce"
	StepSnapshot    Step = "snapshot"
	StepStartNew    Step = "start_new"
	StepVerify      Step = "verify"
	StepOpen        Step = "open"
	StepAskedBack   Step = "asked_back" // an admin wants to go back, nothing has changed yet
	StepRollingBack Step = "rolling_back"
	StepCompleted   Step = "completed"
	StepRolledBack  Step = "rolled_back"
	StepFailed      Step = "failed"
)

// IsTerminal reports whether the journal represents a finished update cycle
// (no active crash-recovery work remains).
func (s Step) IsTerminal() bool {
	return s == StepCompleted || s == StepRolledBack || s == StepFailed
}

// StorageKind identifies how the app's data disk takes rollback points.
type StorageKind string

// Supported rollback backends.
const (
	StorageBtrfs  StorageKind = "btrfs"
	StorageRestic StorageKind = "restic"
)

// ArtifactKind identifies a retained rollback artifact tracked for 7-day pruning.
type ArtifactKind string

// Supported retained artifact kinds.
const (
	ArtifactSnapshot   ArtifactKind = "snapshot"
	ArtifactFailedData ArtifactKind = "failed_data"
)

// RetainedArtifact tracks one immutable snapshot or failed-update data copy
// with its own independent retention deadline so subsequent updates never
// orphan older snapshots or leak disk space.
type RetainedArtifact struct {
	Kind           ArtifactKind `json:"kind"`
	UpdateID       string       `json:"update_id"`
	ID             string       `json:"id"` // snapshot ID or failed data path
	RetentionUntil time.Time    `json:"retention_until"`
}

// RollbackTarget stores the active manual-rollback target for a completed
// update so a later pre-mutation update failure never erases a still-valid
// 7-day rollback point.
type RollbackTarget struct {
	UpdateID        string            `json:"update_id"`
	FromVersion     string            `json:"from_version"`
	ToVersion       string            `json:"to_version"`
	FromDigests     map[string]string `json:"from_digests"`
	RollbackPointID string            `json:"rollback_point_id"`
	RollbackPointAt time.Time         `json:"rollback_point_at"`
	RetentionUntil  time.Time         `json:"retention_until"`
	AppDataBytes    uint64            `json:"app_data_bytes,omitempty"`
}

func (rt *RollbackTarget) clone() *RollbackTarget {
	if rt == nil {
		return nil
	}
	cp := *rt
	if rt.FromDigests != nil {
		cp.FromDigests = maps.Clone(rt.FromDigests)
	}
	return &cp
}

// JournalRecord is the durable crash-recovery state for one app's updates and
// retained 7-day rollback artifacts.
type JournalRecord struct {
	UpdateID                   string             `json:"update_id"`
	AppID                      string             `json:"app_id"`
	AppDataPath                string             `json:"app_data_path"`
	AppDataBytes               uint64             `json:"app_data_bytes,omitempty"`
	FromVersion                string             `json:"from_version"`
	ToVersion                  string             `json:"to_version"`
	FromDigests                map[string]string  `json:"from_digests"`
	ToDigests                  map[string]string  `json:"to_digests"`
	StorageKind                StorageKind        `json:"storage_kind"`
	Step                       Step               `json:"step"`
	StepBefore                 Step               `json:"step_before,omitempty"` // only with StepAskedBack
	StartedAt                  time.Time          `json:"started_at"`
	UpdatedAt                  time.Time          `json:"updated_at"`
	RollbackPointID            string             `json:"rollback_point_id,omitempty"`
	RollbackPointAt            time.Time          `json:"rollback_point_at,omitempty"`
	RetentionUntil             time.Time          `json:"retention_until,omitempty"`
	FailedDataPath             string             `json:"failed_data_path,omitempty"`
	MovedFailedDataAside       bool               `json:"moved_failed_data_aside,omitempty"`
	RestoredFromSnapshot       bool               `json:"restored_from_snapshot,omitempty"`
	ExposedPortsOutsideGateway bool               `json:"exposed_ports_outside_gateway,omitempty"`
	DataAtRiskDuringCheck      bool               `json:"data_at_risk_during_check,omitempty"`
	RollbackReason             string             `json:"rollback_reason,omitempty"`
	LastError                  string             `json:"last_error,omitempty"`
	ActiveRollback             *RollbackTarget    `json:"active_rollback,omitempty"`
	Retained                   []RetainedArtifact `json:"retained,omitempty"`
}

func (r JournalRecord) clone() JournalRecord {
	cp := r
	if r.FromDigests != nil {
		cp.FromDigests = maps.Clone(r.FromDigests)
	}
	if r.ToDigests != nil {
		cp.ToDigests = maps.Clone(r.ToDigests)
	}
	cp.ActiveRollback = r.ActiveRollback.clone()
	if r.Retained != nil {
		cp.Retained = slices.Clone(r.Retained)
	}
	return cp
}

// JournalStore atomically persists and reads per-app update journals inside a
// dedicated directory strictly confined with os.Root, fsyncing both file data
// and directory metadata on every transition so power cuts leave a valid record.
type JournalStore struct {
	root *os.Root
}

// OpenJournalStore prepares a JournalStore rooted at dir (creating it 0700 if absent).
func OpenJournalStore(dir string) (*JournalStore, error) {
	if !validToken(dir, 4096) {
		return nil, ErrBadInput
	}
	cleanDir := filepath.Clean(dir)
	if err := os.MkdirAll(cleanDir, journalDirPerm); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(cleanDir)
	if err != nil {
		return nil, err
	}
	st, err := root.Stat(".")
	if err != nil || !st.IsDir() {
		_ = root.Close()
		return nil, ErrUnsafeJournal
	}
	return &JournalStore{root: root}, nil
}

// Close releases the underlying directory handle.
func (s *JournalStore) Close() error {
	if s == nil || s.root == nil {
		return nil
	}
	return s.root.Close()
}

func journalFileName(appID string) (string, error) {
	if !validAppID(appID) {
		return "", ErrBadInput
	}
	return appID + ".json", nil
}

// Write atomically writes rec to <dir>/<appID>.json strictly inside os.Root,
// fsyncs the temp file, atomically replaces the journal entry via unix.Renameat
// on the confined directory FD, and fsyncs the journal directory.
func (s *JournalStore) Write(rec JournalRecord) error {
	if s == nil || s.root == nil {
		return ErrUnsafeJournal
	}
	targetName, err := journalFileName(rec.AppID)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(data) > maxJournalBytes {
		return ErrUnsafeJournal
	}

	tmpName := rec.AppID + ".tmp-" + rand.Text()
	tmp, err := s.root.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, journalFilePerm)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = s.root.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(journalFilePerm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	dirFile, err := s.root.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = dirFile.Close() }()

	dirFD := int(dirFile.Fd())
	if err := unix.Renameat(dirFD, tmpBase(tmpName), dirFD, targetName); err != nil {
		return err
	}
	cleanup = false
	if err := dirFile.Sync(); err != nil && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOTSUP) {
		return err
	}
	return nil
}

func tmpBase(name string) string {
	return filepath.Base(name)
}

// Read loads the journal for appID through os.Root, refusing symlinks,
// non-regular files, trailing garbage, and semantically invalid fields.
// Returns (JournalRecord{}, false, nil) if absent.
func (s *JournalStore) Read(appID string) (JournalRecord, bool, error) {
	if s == nil || s.root == nil {
		return JournalRecord{}, false, ErrUnsafeJournal
	}
	targetName, err := journalFileName(appID)
	if err != nil {
		return JournalRecord{}, false, err
	}
	lst, err := s.root.Lstat(targetName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return JournalRecord{}, false, nil
		}
		return JournalRecord{}, false, err
	}
	if !lst.Mode().IsRegular() || lst.Size() > maxJournalBytes {
		return JournalRecord{}, false, ErrUnsafeJournal
	}
	f, err := s.root.OpenFile(targetName, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return JournalRecord{}, false, nil
		}
		if errors.Is(err, unix.ELOOP) || strings.Contains(err.Error(), "escapes from parent") {
			return JournalRecord{}, false, ErrUnsafeJournal
		}
		return JournalRecord{}, false, err
	}
	defer func() { _ = f.Close() }()

	st, err := f.Stat()
	if err != nil {
		return JournalRecord{}, false, err
	}
	if !st.Mode().IsRegular() || st.Size() > maxJournalBytes {
		return JournalRecord{}, false, ErrUnsafeJournal
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxJournalBytes+1))
	if err != nil {
		return JournalRecord{}, false, err
	}
	if len(raw) > maxJournalBytes {
		return JournalRecord{}, false, ErrUnsafeJournal
	}
	var rec JournalRecord
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rec); err != nil {
		return JournalRecord{}, false, fmt.Errorf("%w: %w", ErrUnsafeJournal, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return JournalRecord{}, false, ErrUnsafeJournal
	}
	if err := validateJournalRecord(appID, rec); err != nil {
		return JournalRecord{}, false, err
	}
	return rec, true, nil
}

// ListAppIDs returns all app IDs that have a journal file in sorted order.
func (s *JournalStore) ListAppIDs() ([]string, error) {
	if s == nil || s.root == nil {
		return nil, ErrUnsafeJournal
	}
	dirFile, err := s.root.Open(".")
	if err != nil {
		return nil, err
	}
	defer func() { _ = dirFile.Close() }()

	entries, err := dirFile.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		name := e.Name()
		appID, ok := strings.CutSuffix(name, ".json")
		if !ok || !validAppID(appID) {
			continue
		}
		ids = append(ids, appID)
	}
	slices.Sort(ids)
	return ids, nil
}

// CleanOrphanTemps removes leftover .tmp-* files from an interrupted Write.
func (s *JournalStore) CleanOrphanTemps() error {
	if s == nil || s.root == nil {
		return ErrUnsafeJournal
	}
	dirFile, err := s.root.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = dirFile.Close() }()

	entries, err := dirFile.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if strings.Contains(name, ".tmp-") {
			_ = s.root.Remove(name)
		}
	}
	return nil
}

func validateJournalRecord(appID string, rec JournalRecord) error {
	if rec.AppID != appID || !validToken(rec.UpdateID, 128) || !validStep(rec.Step) {
		return ErrUnsafeJournal
	}
	if !validAbsDataPath(rec.AppDataPath) {
		return ErrUnsafeJournal
	}
	if !validVersion(rec.FromVersion) || !validVersion(rec.ToVersion) {
		return ErrUnsafeJournal
	}
	if rec.StorageKind != StorageBtrfs && rec.StorageKind != StorageRestic {
		return ErrUnsafeJournal
	}
	if !validDigests(rec.FromDigests) || !validDigests(rec.ToDigests) {
		return ErrUnsafeJournal
	}
	if rec.RollbackPointID != "" && !validSnapshotID(rec.RollbackPointID) {
		return ErrUnsafeJournal
	}
	if rec.FailedDataPath != "" && !validAbsDataPath(rec.FailedDataPath) {
		return ErrUnsafeJournal
	}
	if rec.Step == StepRollingBack && rec.RollbackPointID == "" {
		return ErrUnsafeJournal
	}
	if (rec.Step == StepAskedBack) != (rec.StepBefore != "") || rec.StepBefore != "" && !rec.StepBefore.IsTerminal() {
		return ErrUnsafeJournal
	}
	if rec.ActiveRollback != nil {
		ar := rec.ActiveRollback
		if !validToken(ar.UpdateID, 128) || !validVersion(ar.FromVersion) || !validVersion(ar.ToVersion) ||
			!validDigests(ar.FromDigests) || !validSnapshotID(ar.RollbackPointID) {
			return ErrUnsafeJournal
		}
	}
	for _, art := range rec.Retained {
		if !validToken(art.UpdateID, 128) {
			return ErrUnsafeJournal
		}
		switch art.Kind {
		case ArtifactSnapshot:
			if !validSnapshotID(art.ID) {
				return ErrUnsafeJournal
			}
		case ArtifactFailedData:
			if !validAbsDataPath(art.ID) {
				return ErrUnsafeJournal
			}
		default:
			return ErrUnsafeJournal
		}
	}
	return nil
}

func validStep(s Step) bool {
	switch s {
	case StepPreflight, StepQuiesce, StepSnapshot, StepStartNew, StepVerify,
		StepOpen, StepAskedBack, StepRollingBack, StepCompleted, StepRolledBack, StepFailed:
		return true
	default:
		return false
	}
}
