package notifications

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/acasaorg/acasa/internal/doctor"
)

const (
	defaultMonitorStartupDelay = 30 * time.Second
	defaultMonitorInterval     = 5 * time.Minute
	defaultMonitorCooldown     = 30 * time.Minute
	monitorHistoryLimit        = 500
	confirmProblemRuns         = 2
	confirmHealthyRuns         = 2

	// Hysteresis clear thresholds sit safely above doctor's warning thresholds
	// so values oscillating near a limit never generate a stream of alerts.
	diskClearFreeFloor  uint64  = 3 << 30  // 3 GiB (doctor warns at 2 GiB)
	diskClearFreeCap    uint64  = 25 << 30 // 25 GiB (doctor caps 10% at 20 GiB)
	diskClearFreePct    float64 = 12.0     // 12% (doctor warns at 10%)
	memoryClearAvailMin uint64  = 192 << 20
)

// backgroundDoctorChecks are the non-root, actionable checks acasad runs in the
// background. Root-only checks (installation, updates), self-check (acasad),
// systemd subprocess probes and LAN-optional network checks stay out.
var backgroundDoctorChecks = []string{"storage", "btrfs", "hostd", "database", "system"}

type familyID string

const (
	familyDiskSpace familyID = "disk_space"
	familyDiskMount familyID = "disk_mount"
	familyBtrfs     familyID = "btrfs"
	familyHostd     familyID = "hostd"
	familyDatabase  familyID = "database"
	familyMemory    familyID = "memory"
	familyClock     familyID = "clock"
)

type obsKind int

const (
	obsNone obsKind = iota
	obsProblem
	obsHealthy
	obsHysteresis
)

type observation struct {
	kind      obsKind
	code      string
	severity  Severity
	params    map[string]string
	immediate bool
}

type familyState struct {
	active        bool
	activeCode    string
	activeSev     Severity
	pendingCount  int
	healthyCount  int
	lastAlertedAt time.Time
}

// MonitorOptions configures the background doctor alert monitor. Zero values
// use production defaults (30 s startup delay, 5 min interval, 30 min cooldown).
type MonitorOptions struct {
	StartupDelay time.Duration
	Interval     time.Duration
	Cooldown     time.Duration
	Now          func() time.Time
	RunDoctor    func(context.Context) doctor.Report
}

// Monitor periodically runs the non-root acasa doctor checks and raises system
// alerts on state transitions (and info alerts on recovery). It keeps state in
// memory and reconstructs active problems on startup from the existing alerts
// table, so restarting during an ongoing problem does not re-alert.
type Monitor struct {
	svc          *Service
	startupDelay time.Duration
	interval     time.Duration
	cooldown     time.Duration
	now          func() time.Time
	runDoctor    func(context.Context) doctor.Report
	states       map[familyID]*familyState
	hydrated     bool
}

// NewMonitor builds a background doctor alert monitor backed by svc.
func NewMonitor(svc *Service, cfg doctor.Config, opts ...MonitorOptions) *Monitor {
	var o MonitorOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	startupDelay := o.StartupDelay
	if startupDelay == 0 {
		startupDelay = defaultMonitorStartupDelay
	}
	interval := o.Interval
	if interval == 0 {
		interval = defaultMonitorInterval
	}
	cooldown := o.Cooldown
	if cooldown == 0 {
		cooldown = defaultMonitorCooldown
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	runDoctor := o.RunDoctor
	if runDoctor == nil {
		runDoctor = func(ctx context.Context) doctor.Report {
			return doctor.RunChecks(ctx, cfg, backgroundDoctorChecks...)
		}
	}
	return &Monitor{
		svc:          svc,
		startupDelay: startupDelay,
		interval:     interval,
		cooldown:     cooldown,
		now:          now,
		runDoctor:    runDoctor,
		states:       make(map[familyID]*familyState, 7),
	}
}

// Run executes background checks until ctx is cancelled.
func (m *Monitor) Run(ctx context.Context) {
	m.hydrate(ctx)
	if m.startupDelay > 0 {
		timer := time.NewTimer(m.startupDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	m.Step(ctx)

	ticker := time.NewTicker(m.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.Step(ctx)
		}
	}
}

// Step runs one check cycle and applies state transitions. Exported for tests.
func (m *Monitor) Step(ctx context.Context) {
	if !m.hydrated {
		m.hydrate(ctx)
	}
	if ctx.Err() != nil {
		return
	}
	report := m.runDoctor(ctx)
	now := m.now()
	for _, check := range report.Checks {
		m.evaluateCheck(ctx, check, now)
	}
}

// hydrate restores active problem state per family from recent system alerts in
// the existing alerts table so a restart during an ongoing problem never sends
// a duplicate alert.
func (m *Monitor) hydrate(ctx context.Context) {
	m.hydrated = true
	rows, err := m.svc.read.ListSystemAlertHistory(ctx, monitorHistoryLimit)
	if err != nil {
		slog.Warn("could not load system alert history for doctor monitor", "error", err)
		return
	}
	seen := make(map[familyID]bool, 7)
	for _, row := range rows {
		fam, isRecovery, ok := classifyAlertCode(row.Code)
		if !ok || seen[fam] {
			continue
		}
		seen[fam] = true
		at := time.UnixMilli(row.CreatedAt)
		st := m.stateFor(fam)
		st.lastAlertedAt = at
		if !isRecovery {
			st.active = true
			st.activeCode = row.Code
			st.activeSev = Severity(row.Severity)
		}
	}
}

func (m *Monitor) stateFor(fam familyID) *familyState {
	st, ok := m.states[fam]
	if !ok {
		st = &familyState{}
		m.states[fam] = st
	}
	return st
}

func (m *Monitor) evaluateCheck(ctx context.Context, check doctor.Check, now time.Time) {
	switch check.Name {
	case "storage":
		mountObs, spaceObs := observeStorage(check)
		m.apply(ctx, familyDiskMount, mountObs, now)
		m.apply(ctx, familyDiskSpace, spaceObs, now)
	case "btrfs":
		m.apply(ctx, familyBtrfs, observeBtrfs(check), now)
	case "hostd":
		m.apply(ctx, familyHostd, observeHostd(check), now)
	case "database":
		m.apply(ctx, familyDatabase, observeDatabase(check), now)
	case "system":
		clockObs, memObs := observeSystem(check)
		m.apply(ctx, familyClock, clockObs, now)
		m.apply(ctx, familyMemory, memObs, now)
	}
}

func (m *Monitor) apply(ctx context.Context, fam familyID, obs observation, now time.Time) {
	st := m.stateFor(fam)
	switch obs.kind {
	case obsNone:
		return
	case obsHysteresis:
		st.pendingCount = 0
		st.healthyCount = 0
		return
	case obsHealthy:
		st.pendingCount = 0
		if !st.active {
			return
		}
		st.healthyCount++
		if st.healthyCount < confirmHealthyRuns {
			return
		}
		if _, err := m.svc.Notify(ctx, "", SeverityInfo, obs.code, obs.params); err != nil {
			slog.Warn("could not raise recovery alert", "code", obs.code, "error", err)
			return
		}
		st.active = false
		st.activeCode = ""
		st.activeSev = ""
		st.healthyCount = 0
		st.lastAlertedAt = now
		return
	case obsProblem:
		st.healthyCount = 0
		if !st.active {
			st.pendingCount++
			required := confirmProblemRuns
			if obs.immediate {
				required = 1
			}
			if st.pendingCount < required {
				return
			}
			// Re-entry cooldown avoids noise if a threshold recovers briefly and
			// dips again, while critical/hard faults bypass cooldown.
			if !obs.immediate && obs.severity != SeverityCritical &&
				!st.lastAlertedAt.IsZero() && now.Sub(st.lastAlertedAt) < m.cooldown {
				return
			}
			if _, err := m.svc.Notify(ctx, "", obs.severity, obs.code, obs.params); err != nil {
				slog.Warn("could not raise doctor alert", "code", obs.code, "error", err)
				return
			}
			st.active = true
			st.activeCode = obs.code
			st.activeSev = obs.severity
			st.pendingCount = 0
			st.lastAlertedAt = now
			return
		}

		// Already active: only alert again on severity escalation (e.g. disk low
		// -> disk critical) or a distinct immediate critical fault in the family.
		escalated := obs.severity.rank() > st.activeSev.rank()
		distinctCritical := obs.code != st.activeCode && obs.immediate && obs.severity == SeverityCritical
		if !escalated && !distinctCritical {
			return
		}
		if _, err := m.svc.Notify(ctx, "", obs.severity, obs.code, obs.params); err != nil {
			slog.Warn("could not raise escalated doctor alert", "code", obs.code, "error", err)
			return
		}
		st.activeCode = obs.code
		st.activeSev = obs.severity
		st.lastAlertedAt = now
	}
}

func observeStorage(c doctor.Check) (mountObs, spaceObs observation) {
	if c.Status == doctor.StatusUnknown || c.Code == "permission_denied" {
		return observation{kind: obsNone}, observation{kind: obsNone}
	}
	if c.Code == "mount_readonly" {
		return observation{
			kind:      obsProblem,
			code:      "disk_readonly",
			severity:  SeverityCritical,
			immediate: true,
		}, observation{kind: obsNone}
	}
	// Any non-readonly check that read mount options means the mount is writable.
	if c.Details["readonly"] == "false" || c.Status == doctor.StatusOK ||
		c.Code == "disk_low" || c.Code == "disk_critical" {
		mountObs = observation{kind: obsHealthy, code: "disk_writable"}
	}

	params := diskSpaceParams(c.Details)
	switch c.Code {
	case "disk_critical":
		spaceObs = observation{
			kind:     obsProblem,
			code:     "disk_space_critical",
			severity: SeverityCritical,
			params:   params,
		}
	case "disk_low":
		spaceObs = observation{
			kind:     obsProblem,
			code:     "disk_space_low",
			severity: SeverityWarning,
			params:   params,
		}
	case "ok":
		if diskSpaceClearsHysteresis(c.Details) {
			spaceObs = observation{kind: obsHealthy, code: "disk_space_ok", params: params}
		} else {
			spaceObs = observation{kind: obsHysteresis}
		}
	default:
		spaceObs = observation{kind: obsNone}
	}
	return mountObs, spaceObs
}

func diskSpaceParams(details map[string]string) map[string]string {
	params := map[string]string{}
	if raw := details["free_bytes"]; raw != "" {
		if b, err := strconv.ParseUint(raw, 10, 64); err == nil {
			params["free"] = formatBytes(b)
		}
	}
	if pct := details["free_percent"]; pct != "" {
		params["percent"] = pct
	}
	return params
}

func diskSpaceClearsHysteresis(details map[string]string) bool {
	freeBytes, err := strconv.ParseUint(details["free_bytes"], 10, 64)
	if err != nil {
		// If details are absent in a synthetic check, trust StatusOK.
		return true
	}
	if freeBytes < diskClearFreeFloor {
		return false
	}
	totalBytes, err := strconv.ParseUint(details["total_bytes"], 10, 64)
	if err != nil || totalBytes == 0 {
		return true
	}
	freePct := float64(freeBytes) * 100 / float64(totalBytes)
	return freePct >= diskClearFreePct || freeBytes >= diskClearFreeCap
}

func observeBtrfs(c doctor.Check) observation {
	if c.Status == doctor.StatusUnknown || c.Code == "permission_denied" {
		return observation{kind: obsNone}
	}
	switch c.Code {
	case "missing_device":
		return observation{
			kind:      obsProblem,
			code:      "btrfs_missing_device",
			severity:  SeverityCritical,
			params:    map[string]string{"count": positiveOrOne(c.Details["missing_devices"])},
			immediate: true,
		}
	case "readonly":
		return observation{
			kind:      obsProblem,
			code:      "btrfs_readonly",
			severity:  SeverityCritical,
			params:    map[string]string{"count": positiveOrOne(c.Details["readonly_mounts"])},
			immediate: true,
		}
	case "ok", "none":
		return observation{kind: obsHealthy, code: "btrfs_ok"}
	default:
		return observation{kind: obsNone}
	}
}

func observeHostd(c doctor.Check) observation {
	if c.Status == doctor.StatusUnknown || c.Code == "permission_denied" {
		return observation{kind: obsNone}
	}
	switch c.Code {
	case "unreachable":
		return observation{
			kind:     obsProblem,
			code:     "hostd_unavailable",
			severity: SeverityCritical,
		}
	case "audit_log_broken":
		return observation{
			kind:      obsProblem,
			code:      "hostd_audit_broken",
			severity:  SeverityCritical,
			immediate: true,
		}
	case "credentials_damaged":
		return observation{
			kind:      obsProblem,
			code:      "hostd_credentials_damaged",
			severity:  SeverityCritical,
			immediate: true,
		}
	case "ok", "setup_waiting":
		return observation{kind: obsHealthy, code: "hostd_recovered"}
	default:
		// Ignore version_mismatch during rolling updates and unexpected codes.
		return observation{kind: obsNone}
	}
}

func observeDatabase(c doctor.Check) observation {
	if c.Status == doctor.StatusUnknown || c.Code == "permission_denied" {
		return observation{kind: obsNone}
	}
	switch c.Code {
	case "database_corrupt", "database_not_regular":
		return observation{
			kind:      obsProblem,
			code:      "database_damaged",
			severity:  SeverityCritical,
			immediate: true,
		}
	case "ok", "metrics_corrupt", "metrics_not_regular":
		return observation{kind: obsHealthy, code: "database_ok"}
	default:
		return observation{kind: obsNone}
	}
}

func observeSystem(c doctor.Check) (clockObs, memObs observation) {
	if c.Status == doctor.StatusUnknown || c.Code == "permission_denied" {
		return observation{kind: obsNone}, observation{kind: obsNone}
	}
	if c.Code == "clock_skew" {
		// checkSystem returns early on clock_skew before inspecting memory, so
		// memory gets obsNone and keeps its current state.
		return observation{
			kind:     obsProblem,
			code:     "clock_wrong",
			severity: SeverityWarning,
			params:   map[string]string{"year": c.Details["year"]},
		}, observation{kind: obsNone}
	}

	clockObs = observation{kind: obsHealthy, code: "clock_ok"}
	availStr := ""
	availBytes, hasAvail := parseUint(c.Details["memory_available_bytes"])
	if hasAvail {
		availStr = formatBytes(availBytes)
	}
	switch c.Code {
	case "memory_low":
		memObs = observation{
			kind:     obsProblem,
			code:     "memory_low",
			severity: SeverityWarning,
			params:   map[string]string{"available": availStr},
		}
	case "ok":
		if !hasAvail {
			memObs = observation{kind: obsNone}
		} else if availBytes >= memoryClearAvailMin {
			memObs = observation{
				kind:   obsHealthy,
				code:   "memory_ok",
				params: map[string]string{"available": availStr},
			}
		} else {
			memObs = observation{kind: obsHysteresis}
		}
	default:
		memObs = observation{kind: obsNone}
	}
	return clockObs, memObs
}

func classifyAlertCode(code string) (fam familyID, isRecovery, ok bool) {
	switch code {
	case "disk_space_low", "disk_space_critical":
		return familyDiskSpace, false, true
	case "disk_space_ok":
		return familyDiskSpace, true, true
	case "disk_readonly":
		return familyDiskMount, false, true
	case "disk_writable":
		return familyDiskMount, true, true
	case "btrfs_missing_device", "btrfs_readonly":
		return familyBtrfs, false, true
	case "btrfs_ok":
		return familyBtrfs, true, true
	case "hostd_unavailable", "hostd_audit_broken", "hostd_credentials_damaged":
		return familyHostd, false, true
	case "hostd_recovered":
		return familyHostd, true, true
	case "database_damaged":
		return familyDatabase, false, true
	case "database_ok":
		return familyDatabase, true, true
	case "memory_low":
		return familyMemory, false, true
	case "memory_ok":
		return familyMemory, true, true
	case "clock_wrong":
		return familyClock, false, true
	case "clock_ok":
		return familyClock, true, true
	default:
		return "", false, false
	}
}

func positiveOrOne(s string) string {
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return strconv.Itoa(n)
	}
	return "1"
}

func parseUint(s string) (uint64, bool) {
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, 64)
	return v, err == nil
}

func formatBytes(b uint64) string {
	const (
		kib = 1 << 10
		mib = 1 << 20
		gib = 1 << 30
		tib = 1 << 40
	)
	switch {
	case b >= tib:
		return fmt.Sprintf("%.1f TiB", float64(b)/float64(tib))
	case b >= gib:
		return fmt.Sprintf("%.1f GiB", float64(b)/float64(gib))
	case b >= mib:
		return fmt.Sprintf("%d MiB", b/mib)
	case b >= kib:
		return fmt.Sprintf("%d KiB", b/kib)
	default:
		return fmt.Sprintf("%d B", b)
	}
}
