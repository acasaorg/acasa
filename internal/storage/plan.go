package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// PlanLifetime is how long a disk-change plan stays valid before expiring.
	PlanLifetime = 2 * time.Minute
	maxOpenPlans = 16
)

// Supported v1 Btrfs pool profiles. RAID 5 and RAID 6 are explicitly refused.
const (
	ProfileSingle  = "single"
	ProfileRAID1   = "raid1"
	ProfileRAID1c3 = "raid1c3"
	ProfileRAID10  = "raid10"
)

// Sentinel errors returned by Plan and Apply.
var (
	ErrUnsupportedProfile = errors.New("unsupported Btrfs RAID profile (RAID 5/6 are refused)")
	ErrTooFewDisks        = errors.New("not enough disks for the requested pool profile")
	ErrDiskProtected      = errors.New("disk is in use by the operating system, mounted, or part of an active pool")
	ErrDiskNotFound       = errors.New("requested disk was not found")
	ErrDiskZeroSize       = errors.New("disk reports zero size")
	ErrDiskUnidentifiable = errors.New("disk has neither serial number nor WWN for safe re-identification")
	ErrDiskChanged        = errors.New("disk identity or state changed between Plan and Apply")
	ErrPlanNotFound       = errors.New("storage plan not found or already consumed")
	ErrPlanExpired        = errors.New("storage plan expired; create a new plan")
	ErrJournalOpen        = errors.New("another storage change is incomplete or in progress; resume or undo it first")
	ErrJournalInvalid     = errors.New("storage journal is invalid or corrupted")
	ErrInvalidLabel       = errors.New("invalid pool label")
)

var (
	labelRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	devPathRe = regexp.MustCompile(`^/dev/[A-Za-z0-9/_-]+$`)
	uuidRe    = regexp.MustCompile(`^[0-9A-Fa-f-]{1,128}$`)
	fsTypeRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)
)

// Command describes one external disk-tool invocation with an explicit argument
// list (never through a shell). Positional device/path arguments follow "--".
type Command struct {
	Program string   `json:"program"`
	Args    []string `json:"args"`
}

// StepStatus tracks the crash-recovery state of a single journaled step.
type StepStatus string

const (
	// StepPending marks a journal step that has not started yet.
	StepPending StepStatus = "pending"
	// StepRunning marks a journal step written to disk immediately before execution.
	StepRunning StepStatus = "running"
	// StepDone marks a journal step that completed successfully.
	StepDone StepStatus = "done"
	// StepFailed marks a journal step whose command returned an error.
	StepFailed StepStatus = "failed"
)

// Step is one atomic command step inside a storage Plan and Journal.
type Step struct {
	ID          string     `json:"id"`
	Description string     `json:"description"`
	Command     Command    `json:"command"`
	Status      StepStatus `json:"status"`
}

// CreatePoolRequest asks PlanCreatePool to prepare a Btrfs pool creation plan.
type CreatePoolRequest struct {
	Label   string
	Profile string
	Devices []string
}

// Plan is the confirmed, single-use blueprint returned by Plan* and consumed by Apply.
type Plan struct {
	ID                       string            `json:"plan_id"`
	Challenge                string            `json:"challenge"`
	Action                   string            `json:"action"`
	Label                    string            `json:"label"`
	Profile                  string            `json:"profile"`
	Preview                  bool              `json:"preview"`
	MirrorIsNotBackupWarning bool              `json:"mirror_is_not_backup_warning"`
	DataLossWarning          string            `json:"data_loss_warning"`
	CreatedAt                time.Time         `json:"created_at"`
	ExpiresAt                time.Time         `json:"expires_at"`
	Disks                    []DiskFingerprint `json:"disks"`
	Steps                    []Step            `json:"steps"`
}

// Journal records an in-progress storage change on disk so a power cut leads
// to a clear resume or undo flow instead of an unknown state.
type Journal struct {
	PlanID    string            `json:"plan_id"`
	Action    string            `json:"action"`
	Label     string            `json:"label"`
	Profile   string            `json:"profile"`
	StartedAt time.Time         `json:"started_at"`
	UpdatedAt time.Time         `json:"updated_at"`
	Disks     []DiskFingerprint `json:"disks"`
	Steps     []Step            `json:"steps"`
}

// Runner executes disk commands using explicit argument lists. Tests provide a
// fake Runner so no host disk tool is ever run on a developer PC.
type Runner interface {
	Run(ctx context.Context, cmd Command) ([]byte, error)
}

// Inspector reads live host disks for Plan and Apply identity re-verification.
type Inspector interface {
	ListDisks(ctx context.Context) ([]Disk, error)
}

// Manager coordinates storage Plans, identity re-verification, and journaled Apply.
type Manager struct {
	inspector        Inspector
	runner           Runner
	journalPath      string
	allowDestructive func() error
	now              func() time.Time

	opMu  sync.Mutex // serializes Plan journal checks, Apply, Resume, and DiscardJournal
	mu    sync.Mutex // guards plans map
	plans map[string]Plan
}

// NewManager creates a storage Manager writing its crash-recovery journal to
// journalPath. allowDestructive (typically hostd.Server.AllowDestructive) is
// invoked before any mutating command runs.
func NewManager(inspector Inspector, runner Runner, journalPath string, allowDestructive func() error) *Manager {
	return &Manager{
		inspector:        inspector,
		runner:           runner,
		journalPath:      journalPath,
		allowDestructive: allowDestructive,
		now:              time.Now,
		plans:            map[string]Plan{},
	}
}

// GetPlan returns an active, unexpired plan without consuming it (for step-up
// challenge verification and `acasa plan show`).
func (m *Manager) GetPlan(planID string) (Plan, error) {
	now := m.now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeExpiredLocked(now)
	plan, ok := m.plans[planID]
	if !ok {
		return Plan{}, ErrPlanNotFound
	}
	return plan, nil
}

// PlanCreatePool inspects live disks, validates profile and safety rules,
// snapshots every target disk's DiskFingerprint, and stores a 2-minute plan.
func (m *Manager) PlanCreatePool(ctx context.Context, req CreatePoolRequest) (Plan, error) {
	if err := validateLabel(req.Label); err != nil {
		return Plan{}, err
	}
	minDisks, metaProfile, err := profileSpec(req.Profile)
	if err != nil {
		return Plan{}, err
	}
	if len(req.Devices) < minDisks {
		return Plan{}, fmt.Errorf("%w: %s requires at least %d disks, got %d", ErrTooFewDisks, req.Profile, minDisks, len(req.Devices))
	}

	if !m.opMu.TryLock() {
		return Plan{}, ErrJournalOpen
	}
	defer m.opMu.Unlock()

	if _, err := m.ReadJournal(); err == nil {
		return Plan{}, ErrJournalOpen
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Plan{}, err
	}

	liveDisks, err := m.inspector.ListDisks(ctx)
	if err != nil {
		return Plan{}, err
	}
	mountedUUIDs := collectMountedUUIDs(liveDisks)
	byPath := make(map[string]Disk, len(liveDisks))
	for _, d := range liveDisks {
		byPath[d.Path] = d
	}

	seen := map[string]bool{}
	fingerprints := make([]DiskFingerprint, 0, len(req.Devices))
	var steps []Step
	devList := make([]string, 0, len(req.Devices))

	for i, rawDev := range req.Devices {
		if !devPathRe.MatchString(rawDev) || strings.Contains(rawDev, "..") {
			return Plan{}, fmt.Errorf("%w: %q", ErrDiskNotFound, rawDev)
		}
		if seen[rawDev] {
			return Plan{}, fmt.Errorf("duplicate target disk %s", rawDev)
		}
		seen[rawDev] = true

		d, ok := byPath[rawDev]
		if !ok {
			return Plan{}, fmt.Errorf("%w: %s", ErrDiskNotFound, rawDev)
		}
		if d.SizeBytes == 0 {
			return Plan{}, fmt.Errorf("%w: %s", ErrDiskZeroSize, rawDev)
		}
		fp := Fingerprint(d)
		if !hasStableHardwareID(fp) {
			return Plan{}, fmt.Errorf("%w: %s", ErrDiskUnidentifiable, rawDev)
		}
		if isProtectedDisk(fp, d, mountedUUIDs) {
			return Plan{}, fmt.Errorf("%w: %s", ErrDiskProtected, rawDev)
		}
		fingerprints = append(fingerprints, fp)
		devList = append(devList, d.Path)
		steps = append(steps, Step{
			ID:          fmt.Sprintf("wipe-%d", i+1),
			Description: "wipe existing partition and filesystem signatures on " + d.Path,
			Command: Command{
				Program: "wipefs",
				Args:    []string{"--all", "--force", "--", d.Path},
			},
			Status: StepPending,
		})
	}

	// Include -f so a crash midway through mkfs.btrfs (after writing a partial
	// superblock but before StepDone) can be resumed safely after hardware
	// identity and non-protected checks pass.
	mkfsArgs := []string{"-f", "-d", req.Profile, "-m", metaProfile, "-L", req.Label, "--"}
	mkfsArgs = append(mkfsArgs, devList...)
	steps = append(steps, Step{
		ID:          "mkfs-btrfs",
		Description: fmt.Sprintf("create Btrfs %s pool %q", req.Profile, req.Label),
		Command: Command{
			Program: "mkfs.btrfs",
			Args:    mkfsArgs,
		},
		Status: StepPending,
	})

	now := m.now().UTC()
	plan := Plan{
		ID:                       randomToken(16),
		Challenge:                randomToken(16),
		Action:                   "create-pool",
		Label:                    req.Label,
		Profile:                  req.Profile,
		Preview:                  true,
		MirrorIsNotBackupWarning: req.Profile != ProfileSingle,
		DataLossWarning:          "all existing data on the selected disks will be permanently erased",
		CreatedAt:                now,
		ExpiresAt:                now.Add(PlanLifetime),
		Disks:                    fingerprints,
		Steps:                    steps,
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeExpiredLocked(now)
	if len(m.plans) >= maxOpenPlans {
		return Plan{}, errors.New("too many pending storage plans; wait for them to expire")
	}
	m.plans[plan.ID] = plan
	return plan, nil
}

// Apply consumes planID, checks AllowDestructive, re-reads every target disk's
// live fingerprint (refusing if anything differs or became protected), and
// executes each step after writing and fsyncing it to the journal.
func (m *Manager) Apply(ctx context.Context, planID string) error {
	m.mu.Lock()
	plan, ok := m.plans[planID]
	delete(m.plans, planID) // single-use: consumed on first attempt, right or wrong
	m.mu.Unlock()

	if !ok {
		return ErrPlanNotFound
	}
	now := m.now().UTC()
	if now.After(plan.ExpiresAt) {
		return ErrPlanExpired
	}
	if m.allowDestructive != nil {
		if err := m.allowDestructive(); err != nil {
			return err
		}
	}

	if !m.opMu.TryLock() {
		return ErrJournalOpen
	}
	defer m.opMu.Unlock()

	if _, err := m.ReadJournal(); err == nil {
		return ErrJournalOpen
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	if err := m.verifyDisksUnchanged(ctx, plan.Disks); err != nil {
		return err
	}

	j := Journal{
		PlanID:    plan.ID,
		Action:    plan.Action,
		Label:     plan.Label,
		Profile:   plan.Profile,
		StartedAt: now,
		UpdatedAt: now,
		Disks:     plan.Disks,
		Steps:     slices.Clone(plan.Steps),
	}
	if err := validateJournal(j); err != nil {
		return err
	}
	return m.executeJournalLocked(ctx, &j)
}

// ReadJournal loads any unfinished storage journal from disk.
func (m *Manager) ReadJournal() (Journal, error) {
	data, err := os.ReadFile(m.journalPath)
	if err != nil {
		return Journal{}, err
	}
	var j Journal
	if err := json.Unmarshal(data, &j); err != nil {
		return Journal{}, fmt.Errorf("%w: %w", ErrJournalInvalid, err)
	}
	return j, nil
}

// Resume explicitly continues an interrupted journal from its first non-done
// step after re-checking AllowDestructive, validating the journal commands,
// verifying every planned disk still has the same model/serial/WWN/size, and
// confirming none of them became mounted or held in the meantime.
func (m *Manager) Resume(ctx context.Context) error {
	if m.allowDestructive != nil {
		if err := m.allowDestructive(); err != nil {
			return err
		}
	}

	if !m.opMu.TryLock() {
		return ErrJournalOpen
	}
	defer m.opMu.Unlock()

	j, err := m.ReadJournal()
	if err != nil {
		return err
	}
	if err := validateJournal(j); err != nil {
		return err
	}
	if err := m.verifyDiskHardwareIdentity(ctx, j.Disks); err != nil {
		return err
	}
	return m.executeJournalLocked(ctx, &j)
}

// DiscardJournal removes an unfinished journal when the operator explicitly
// chooses Undo/abandon after inspecting the failure.
func (m *Manager) DiscardJournal() error {
	if !m.opMu.TryLock() {
		return ErrJournalOpen
	}
	defer m.opMu.Unlock()
	return m.discardJournalLocked()
}

func (m *Manager) discardJournalLocked() error {
	if err := os.Remove(m.journalPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return syncDir(filepath.Dir(m.journalPath))
}

// RenderMountUnit renders a systemd .mount unit bound by filesystem UUID
// (never /dev/sdX, which can shift across reboots). Includes nofail and a
// short device timeout so the core still starts when a data disk is missing.
func RenderMountUnit(uuid, where, fsType string) (string, error) {
	if !uuidRe.MatchString(uuid) {
		return "", errors.New("invalid filesystem UUID")
	}
	if !isSafeMountPath(where) {
		return "", errors.New("invalid mount path")
	}
	if !fsTypeRe.MatchString(fsType) {
		return "", errors.New("invalid filesystem type")
	}
	return fmt.Sprintf("[Unit]\nDescription=acasa storage pool at %s\n\n[Mount]\nWhat=UUID=%s\nWhere=%s\nType=%s\nOptions=defaults,noatime,nofail,x-systemd.device-timeout=10s\n\n[Install]\nWantedBy=multi-user.target\n",
		where, uuid, where, fsType), nil
}

func isSafeMountPath(where string) bool {
	if where == "" || where == "/" || !filepath.IsAbs(where) {
		return false
	}
	if strings.TrimSpace(where) != where {
		return false
	}
	if filepath.Clean(where) != where {
		return false
	}
	for _, r := range where {
		if r < 0x20 || r == 0x7f || r == '\\' || r == '%' {
			return false
		}
	}
	return true
}

func (m *Manager) executeJournalLocked(ctx context.Context, j *Journal) error {
	for i := range j.Steps {
		if j.Steps[i].Status == StepDone {
			continue
		}
		j.Steps[i].Status = StepRunning
		j.UpdatedAt = m.now().UTC()
		if err := m.writeJournal(*j); err != nil {
			return err
		}
		if _, err := m.runner.Run(ctx, j.Steps[i].Command); err != nil {
			j.Steps[i].Status = StepFailed
			j.UpdatedAt = m.now().UTC()
			_ = m.writeJournal(*j)
			return fmt.Errorf("step %s (%s): %w", j.Steps[i].ID, j.Steps[i].Command.Program, err)
		}
		j.Steps[i].Status = StepDone
		j.UpdatedAt = m.now().UTC()
		if err := m.writeJournal(*j); err != nil {
			return err
		}
	}
	return m.discardJournalLocked()
}

func (m *Manager) verifyDisksUnchanged(ctx context.Context, planned []DiskFingerprint) error {
	if len(planned) == 0 {
		return ErrJournalInvalid
	}
	live, err := m.inspector.ListDisks(ctx)
	if err != nil {
		return err
	}
	mountedUUIDs := collectMountedUUIDs(live)
	byPath := make(map[string]Disk, len(live))
	for _, d := range live {
		byPath[d.Path] = d
	}
	for _, want := range planned {
		d, ok := byPath[want.Path]
		if !ok {
			return fmt.Errorf("%w: %s disappeared", ErrDiskChanged, want.Path)
		}
		got := Fingerprint(d)
		if isProtectedDisk(got, d, mountedUUIDs) {
			return fmt.Errorf("%w: %s", ErrDiskProtected, want.Path)
		}
		if diff := want.Diff(got); len(diff) > 0 {
			return fmt.Errorf("%w: %s changed (%s)", ErrDiskChanged, want.Path, strings.Join(diff, ", "))
		}
	}
	return nil
}

// verifyDiskHardwareIdentity verifies model/serial/WWN/size and non-protected
// state on Resume (since pttype and fstype legitimately change after wipefs).
func (m *Manager) verifyDiskHardwareIdentity(ctx context.Context, planned []DiskFingerprint) error {
	if len(planned) == 0 {
		return ErrJournalInvalid
	}
	live, err := m.inspector.ListDisks(ctx)
	if err != nil {
		return err
	}
	mountedUUIDs := collectMountedUUIDs(live)
	byPath := make(map[string]Disk, len(live))
	for _, d := range live {
		byPath[d.Path] = d
	}
	for _, want := range planned {
		if !hasStableHardwareID(want) {
			return fmt.Errorf("%w: %s", ErrDiskUnidentifiable, want.Path)
		}
		d, ok := byPath[want.Path]
		if !ok {
			return fmt.Errorf("%w: %s disappeared", ErrDiskChanged, want.Path)
		}
		got := Fingerprint(d)
		if isProtectedDisk(got, d, mountedUUIDs) {
			return fmt.Errorf("%w: %s", ErrDiskProtected, want.Path)
		}
		if want.Model != got.Model || want.Serial != got.Serial || want.WWN != got.WWN || want.SizeBytes != got.SizeBytes {
			return fmt.Errorf("%w: %s hardware identity no longer matches journal", ErrDiskChanged, want.Path)
		}
	}
	return nil
}

func validateJournal(j Journal) error {
	if len(j.Disks) == 0 || len(j.Steps) == 0 {
		return fmt.Errorf("%w: missing disks or steps", ErrJournalInvalid)
	}
	allowedDevs := make(map[string]bool, len(j.Disks))
	for _, d := range j.Disks {
		if !devPathRe.MatchString(d.Path) || strings.Contains(d.Path, "..") {
			return fmt.Errorf("%w: invalid disk path %q", ErrJournalInvalid, d.Path)
		}
		if !hasStableHardwareID(d) {
			return fmt.Errorf("%w: disk %s lacks serial/WWN", ErrJournalInvalid, d.Path)
		}
		allowedDevs[d.Path] = true
	}
	for _, st := range j.Steps {
		if err := validateJournalCommand(st.Command, allowedDevs); err != nil {
			return fmt.Errorf("%w: step %s: %w", ErrJournalInvalid, st.ID, err)
		}
	}
	return nil
}

func validateJournalCommand(cmd Command, allowedDevs map[string]bool) error {
	sep := slices.Index(cmd.Args, "--")
	if sep < 0 || sep == len(cmd.Args)-1 {
		return errors.New("command missing '--' separator or target devices")
	}
	flags := cmd.Args[:sep]
	devs := cmd.Args[sep+1:]
	for _, dev := range devs {
		if !allowedDevs[dev] {
			return fmt.Errorf("device %q is not in journal disk list", dev)
		}
	}
	switch cmd.Program {
	case "wipefs":
		for _, f := range flags {
			if f != "--all" && f != "--force" {
				return fmt.Errorf("unexpected wipefs flag %q", f)
			}
		}
		return nil
	case "mkfs.btrfs":
		for i := 0; i < len(flags); i++ {
			switch flags[i] {
			case "-f":
			case "-d":
				if i+1 >= len(flags) {
					return errors.New("missing -d argument")
				}
				if _, _, err := profileSpec(flags[i+1]); err != nil {
					return err
				}
				i++
			case "-m":
				if i+1 >= len(flags) {
					return errors.New("missing -m argument")
				}
				switch flags[i+1] {
				case "dup", "raid1", "raid1c3":
				default:
					return fmt.Errorf("unexpected metadata profile %q", flags[i+1])
				}
				i++
			case "-L":
				if i+1 >= len(flags) {
					return errors.New("missing -L argument")
				}
				if err := validateLabel(flags[i+1]); err != nil {
					return err
				}
				i++
			default:
				return fmt.Errorf("unexpected mkfs.btrfs flag %q", flags[i])
			}
		}
		return nil
	default:
		return fmt.Errorf("program %q is not allowlisted", cmd.Program)
	}
}

func (m *Manager) writeJournal(j Journal) (err error) {
	data, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(m.journalPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".storage-journal-*")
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
	if err = os.Rename(tmp, m.journalPath); err != nil { //nolint:forbidigo // atomically replacing acasa's own storage journal
		return err
	}
	return syncDir(dir)
}

func (m *Manager) purgeExpiredLocked(now time.Time) {
	for id, p := range m.plans {
		if now.After(p.ExpiresAt) {
			delete(m.plans, id)
		}
	}
}

func profileSpec(profile string) (minDisks int, metaProfile string, err error) {
	switch profile {
	case ProfileSingle:
		return 1, "dup", nil
	case ProfileRAID1:
		return 2, "raid1", nil
	case ProfileRAID1c3:
		return 3, "raid1c3", nil
	case ProfileRAID10:
		return 4, "raid1", nil
	default:
		return 0, "", fmt.Errorf("%w: %q", ErrUnsupportedProfile, profile)
	}
}

func validateLabel(label string) error {
	if !labelRe.MatchString(label) {
		return fmt.Errorf("%w: %q", ErrInvalidLabel, label)
	}
	return nil
}

func hasStableHardwareID(fp DiskFingerprint) bool {
	return fp.Serial != "" || fp.WWN != ""
}

func collectMountedUUIDs(disks []Disk) map[string]bool {
	out := map[string]bool{}
	for _, d := range disks {
		if d.UUID != "" && len(d.MountPoints) > 0 {
			out[d.UUID] = true
		}
		for _, ch := range d.Children {
			if ch.UUID != "" && len(ch.MountPoints) > 0 {
				out[ch.UUID] = true
			}
		}
	}
	return out
}

func isProtectedDisk(fp DiskFingerprint, d Disk, mountedUUIDs map[string]bool) bool {
	if len(fp.MountPoints) > 0 || len(fp.Holders) > 0 {
		return true
	}
	if d.UUID != "" && mountedUUIDs[d.UUID] {
		return true
	}
	for _, ch := range d.Children {
		if ch.UUID != "" && mountedUUIDs[ch.UUID] {
			return true
		}
	}
	return false
}

func randomToken(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand.Read failed: " + err.Error())
	}
	return hex.EncodeToString(b)
}

func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // managed journal directory
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
