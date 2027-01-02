package notifications

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/acasaorg/acasa/internal/doctor"
	"github.com/acasaorg/acasa/internal/notifications/store"
)

const (
	defaultMonitorStartupDelay = 30 * time.Second
	defaultMonitorInterval     = 5 * time.Minute
	defaultMonitorCooldown     = 30 * time.Minute
	confirmProblemRuns         = 2

	// soon is how long a problem has to stay away to count as a new one.
	soon = 24 * time.Hour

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
var backgroundDoctorChecks = []string{"storage", "btrfs", "hostd", "database", "system", "backups"}

type familyID string

const (
	familyDiskSpace familyID = "disk_space"
	familyDiskMount familyID = "disk_mount"
	familyBtrfs     familyID = "btrfs"
	familyHostd     familyID = "hostd"
	familyDatabase  familyID = "database"
	familyMemory    familyID = "memory"
	familyClock     familyID = "clock"
	familyBackups   familyID = "backups"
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
	count     int          // more of it is worth another alert
	also      *observation // a second problem of the same family at the same time
}

// healthyRuns is how many good checks end a problem. A fault that comes and goes
// has to stay away longer each time, up to six hours. Until then it counts as
// going on, so nobody is told that all is well when it isn't.
var healthyRuns = []int{2, 2, 12, 72}

// told is one problem that was reported since the family was last well.
type told struct {
	count int // such as the number of missing disks
	seen  time.Time
}

type familyState struct {
	active        bool
	activeSev     Severity
	told          map[string]told // by alert code
	returns       int             // how often it came back soon after its end
	pendingCount  int
	healthyCount  int
	lastAlertedAt time.Time
	unsaved       bool
}

// within reports whether then was less than d ago. When the clock went back,
// nobody knows, and the answer is no: a repeated alert is better than none.
func within(now, then time.Time, d time.Duration) bool {
	ago := now.Sub(then)
	return !then.IsZero() && ago >= 0 && ago < d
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
// alerts on state transitions (and info alerts on recovery). What it last said is
// in the table monitor_states, so restarting during an ongoing problem does not
// re-alert, whatever people deleted in the inbox.
type Monitor struct {
	svc          *Service
	startupDelay time.Duration
	interval     time.Duration
	cooldown     time.Duration
	now          func() time.Time
	runDoctor    func(context.Context) doctor.Report
	states       map[familyID]*familyState
	hydrated     bool
	failedReads  int
	patience     time.Duration
	running      <-chan doctor.Report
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
		patience:     time.Minute,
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
	// Without what was said before, every problem would be reported again. So one
	// check is left out when it can't be read, but not more: the problem may be
	// this very database.
	if !m.hydrated && !m.hydrate(ctx) && m.failedReads < 2 {
		return
	}
	if ctx.Err() != nil {
		return
	}
	report, ok := m.check(ctx)
	if !ok {
		return
	}
	now := m.now()
	for _, check := range report.Checks {
		m.evaluateCheck(ctx, check, now)
	}
	m.save(ctx)
}

// check doesn't wait for ever: a broken disk can hold a question about its free
// space, and with it the end of acasad. No second check starts beside the first.
func (m *Monitor) check(ctx context.Context) (doctor.Report, bool) {
	if m.running == nil {
		running := make(chan doctor.Report, 1)
		go func() { running <- m.runDoctor(ctx) }()
		m.running = running
	}
	timer := time.NewTimer(m.patience)
	defer timer.Stop()
	select {
	case report := <-m.running:
		m.running = nil
		return report, ctx.Err() == nil
	case <-ctx.Done():
	case <-timer.C:
		slog.Warn("the background checks don't end; a disk may hang")
	}
	return doctor.Report{}, false
}

// hydrate reads what was said before the restart. A family about which something
// was said since then keeps that.
func (m *Monitor) hydrate(ctx context.Context) bool {
	rows, err := m.svc.read.ListMonitorStates(ctx)
	if err != nil {
		m.failedReads++
		slog.Warn("could not read what the doctor monitor reported before", "error", err)
		return false
	}
	m.hydrated = true
	for _, row := range rows {
		st := m.stateFor(familyID(row.Family))
		if st.unsaved {
			continue
		}
		var counts map[string]int
		if err := json.Unmarshal([]byte(row.Told), &counts); err != nil {
			slog.Warn("could not read what the doctor monitor reported before", "family", row.Family, "error", err)
			continue
		}
		st.active = row.Active != 0
		st.activeSev = Severity(row.Severity)
		st.returns = int(row.Returns)
		st.lastAlertedAt = time.UnixMilli(row.LastAlertAt)
		for code, count := range counts {
			st.told[code] = told{count, m.now()}
		}
	}
	return true
}

// save tries again at the next check when the database can't be written.
func (m *Monitor) save(ctx context.Context) {
	for fam, st := range m.states {
		if !st.unsaved {
			continue
		}
		counts := make(map[string]int, len(st.told))
		for code, t := range st.told {
			counts[code] = t.count
		}
		raw, err := json.Marshal(counts)
		if err != nil {
			slog.Error("could not save what the doctor monitor reported", "error", err)
			return
		}
		var active int64
		if st.active {
			active = 1
		}
		if err := m.svc.write(ctx, func(ctx context.Context, q *store.Queries) error {
			return q.SaveMonitorState(ctx, store.SaveMonitorStateParams{
				Family: string(fam), Active: active, Severity: string(st.activeSev), Told: string(raw),
				Returns: int64(st.returns), LastAlertAt: st.lastAlertedAt.UnixMilli(),
			})
		}); err != nil {
			slog.Warn("could not save what the doctor monitor reported", "error", err)
			return
		}
		st.unsaved = false
	}
}

func (m *Monitor) stateFor(fam familyID) *familyState {
	st, ok := m.states[fam]
	if !ok {
		st = &familyState{told: map[string]told{}}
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
	case "backups":
		m.apply(ctx, familyBackups, observeBackups(check), now)
	}
}

func (m *Monitor) apply(ctx context.Context, fam familyID, obs observation, now time.Time) {
	st := m.stateFor(fam)
	switch obs.kind {
	case obsNone:
	case obsHysteresis:
		st.pendingCount = 0
		st.healthyCount = 0
	case obsHealthy:
		st.pendingCount = 0
		if !st.active {
			return
		}
		st.healthyCount++
		if st.healthyCount < healthyRuns[min(st.returns, len(healthyRuns)-1)] {
			return
		}
		if !m.raiseRecovery(ctx, st, obs, now) {
			return
		}
		st.active = false
		st.activeSev = ""
		st.healthyCount = 0
		clear(st.told)
	case obsProblem:
		m.applyProblem(ctx, st, obs, now)
		if obs.also != nil && st.active {
			m.applyProblem(ctx, st, *obs.also, now)
		}
	}
}

func (m *Monitor) applyProblem(ctx context.Context, st *familyState, obs observation, now time.Time) {
	st.healthyCount = 0
	if !st.active {
		st.pendingCount++
		if !obs.immediate && st.pendingCount < confirmProblemRuns {
			return
		}
		// Re-entry cooldown avoids noise if a threshold recovers briefly and
		// dips again, while critical/hard faults bypass cooldown.
		if !obs.immediate && obs.severity != SeverityCritical && within(now, st.lastAlertedAt, m.cooldown) {
			return
		}
		returns := 0
		if within(now, st.lastAlertedAt, soon) {
			returns = st.returns + 1
		}
		if !m.raise(ctx, st, obs.severity, obs, now) {
			return
		}
		st.active = true
		st.returns = returns
		st.pendingCount = 0
		return
	}

	// Already active: say more only when it gets worse, when another hard fault
	// joins, or when one comes back that had been away for a day.
	before, known := st.told[obs.code]
	news := obs.immediate || obs.severity.rank() > st.activeSev.rank()
	if known {
		news = obs.count > before.count || !within(now, before.seen, soon)
		before.seen = now
		st.told[obs.code] = before
	}
	if news && obs.severity.rank() >= st.activeSev.rank() {
		m.raise(ctx, st, obs.severity, obs, now)
	}
}

func (m *Monitor) raise(ctx context.Context, st *familyState, severity Severity, obs observation, now time.Time) bool {
	if _, err := m.svc.Notify(ctx, "", severity, obs.code, obs.params); err != nil {
		slog.Warn("could not raise doctor alert", "code", obs.code, "error", err)
		return false
	}
	st.activeSev = severity
	st.told[obs.code] = told{obs.count, now}
	st.lastAlertedAt = now
	st.unsaved = true
	return true
}

func (m *Monitor) raiseRecovery(ctx context.Context, st *familyState, obs observation, now time.Time) bool {
	var err error
	if st.activeSev.Valid() {
		_, err = m.svc.NotifyRecovery(ctx, "", st.activeSev, obs.code, obs.params)
	} else {
		_, err = m.svc.Notify(ctx, "", SeverityInfo, obs.code, obs.params)
	}
	if err != nil {
		slog.Warn("could not raise doctor recovery alert", "code", obs.code, "error", err)
		return false
	}
	st.activeSev = SeverityInfo
	st.told[obs.code] = told{obs.count, now}
	st.lastAlertedAt = now
	st.unsaved = true
	return true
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

	if c.Code == "statfs_failed" {
		return observation{kind: obsProblem, code: "disk_unreadable", severity: SeverityCritical}, observation{kind: obsNone}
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
	problem := func(code, detail string) *observation {
		n, err := strconv.Atoi(c.Details[detail])
		if err != nil || n < 1 {
			return nil
		}
		return &observation{
			kind: obsProblem, code: code, severity: SeverityCritical, immediate: true,
			params: map[string]string{"count": strconv.Itoa(n)}, count: n,
		}
	}
	missing, readonly := problem("btrfs_missing_device", "missing_devices"), problem("btrfs_readonly", "readonly_mounts")
	switch {
	case missing != nil:
		missing.also = readonly
		return *missing
	case readonly != nil:
		return *readonly
	case c.Code == "ok", c.Code == "none":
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

func observeBackups(c doctor.Check) observation {
	switch c.Code {
	case "backup_late":
		return observation{kind: obsProblem, code: "backup_late", severity: SeverityCritical}
	case "backup_without_apps":
		return observation{kind: obsProblem, code: "backup_without_apps", severity: SeverityWarning}
	case "backup_failed":
		return observation{kind: obsProblem, code: "backup_failed", severity: SeverityWarning}
	case "ok":
		return observation{kind: obsHealthy, code: "backup_ok"}
	}
	return observation{kind: obsNone}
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
