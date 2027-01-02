// Package doctor checks whether an acasa server is healthy and builds a
// redacted diagnostic bundle. docs/architecture/diagnostics.md explains the rules.
package doctor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/network"
)

// Check outcomes. Plain strings so the API can grow without breaking clients.
const (
	StatusOK      = "ok"
	StatusWarn    = "warn"
	StatusFail    = "fail"
	StatusUnknown = "unknown"
)

const (
	defaultDataDir    = "/var/lib/acasa"
	defaultConfigDir  = "/etc/acasa"
	defaultHostSocket = "/run/acasa/hostd.sock"
	defaultPort       = "80"
	probeTimeout      = 2 * time.Second

	// Disk thresholds: cap percentage alerts on large drives so 800 GB free on a
	// 20 TB pool is not a false alarm.
	criticalFreeFloor = 1 << 30  // 1 GiB always critical
	criticalFreeCap   = 5 << 30  // 5 GiB cap for 5% check
	warnFreeFloor     = 2 << 30  // 2 GiB always warn
	warnFreeCap       = 20 << 30 // 20 GiB cap for 10% check
	criticalFreePct   = 5.0
	warnFreePct       = 10.0

	lowMemoryBytes = 128 << 20 // 128 MiB
	minValidYear   = 2026

	sqliteHeader = "SQLite format 3\x00"
	maxReadBytes = 1 << 20
)

var errNotRegularFile = errors.New("not a regular file")

// DiskSpace describes free and total bytes on a filesystem.
type DiskSpace struct {
	FreeBytes  uint64
	TotalBytes uint64
}

// Config points doctor and diag at the server's paths and endpoints. Zero
// values use the standard installation paths from docs/design/2026-12-24-installation.md.
type Config struct {
	DataDir      string
	ConfigDir    string
	DatabasePath string // defaults to <DataDir>/core/acasa.db
	HostSocket   string
	APIURL       string
	SelfHealthy  bool // set when running inside acasad itself

	// Overridable seams for tests.
	ProcDir     string
	SysDir      string
	EtcDir      string
	RunDir      string
	ListsDir    string
	Network     func(context.Context) (network.Status, error)
	UnitState   func(ctx context.Context, unit string) (string, error)
	Now         func() time.Time
	HTTPClient  *http.Client
	Statfs      func(string) (DiskSpace, error)
	OwnerLookup func(name string) (uid, gid int, ok bool)
}

func (c Config) withDefaults() Config {
	if c.DataDir == "" {
		c.DataDir = defaultDataDir
	}
	if c.ConfigDir == "" {
		c.ConfigDir = defaultConfigDir
	}
	if c.DatabasePath == "" {
		c.DatabasePath = filepath.Join(c.DataDir, "core", "acasa.db")
	}
	if c.HostSocket == "" {
		c.HostSocket = defaultHostSocket
	}
	if c.ProcDir == "" {
		c.ProcDir = "/proc"
	}
	if c.SysDir == "" {
		c.SysDir = "/sys"
	}
	if c.EtcDir == "" {
		c.EtcDir = "/etc"
	}
	if c.RunDir == "" {
		c.RunDir = "/run"
	}
	if c.APIURL == "" {
		c.APIURL = detectAPIURL(c.EtcDir)
	}
	if c.Network == nil {
		c.Network = network.Inspect
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.HTTPClient == nil {
		c.HTTPClient = &http.Client{Timeout: probeTimeout, CheckRedirect: refuseRedirect}
	}
	if c.Statfs == nil {
		c.Statfs = statfsDiskSpace
	}
	if c.OwnerLookup == nil {
		c.OwnerLookup = lookupSystemUser
	}
	return c
}

// Report is the result of running all built-in health checks.
type Report struct {
	CheckedAt time.Time `json:"checked_at"`
	Status    string    `json:"status"`
	Version   string    `json:"version"`
	Checks    []Check   `json:"checks"`
}

// Check is the outcome of one health check.
type Check struct {
	Name    string            `json:"name"`
	Status  string            `json:"status"`
	Code    string            `json:"code"`
	Summary string            `json:"summary"`
	Details map[string]string `json:"details,omitempty"`
}

func result(name, status, code, summary string, details map[string]string) Check {
	return Check{Name: name, Status: status, Code: code, Summary: summary, Details: details}
}

// Run executes every Step 1 health check. A failing or unreachable component
// never stops the remaining checks from running.
func Run(ctx context.Context, cfg Config) Report {
	return RunChecks(ctx, cfg,
		"acasad", "hostd", "installation", "storage", "database",
		"network", "system", "btrfs", "systemd", "updates", "backups",
	)
}

// RunChecks executes only the named health checks in the order given. Unknown
// names are ignored. Used by background monitors in acasad to reuse the exact
// same checks without probing root-only paths or spawning systemctl.
func RunChecks(ctx context.Context, cfg Config, names ...string) Report {
	cfg = cfg.withDefaults()
	now := cfg.Now().UTC()

	var (
		apiVersion string
		haveAPI    bool
	)
	if cfg.SelfHealthy {
		apiVersion = brand.Version()
		haveAPI = true
	}

	checks := make([]Check, 0, len(names))
	for _, name := range names {
		switch name {
		case "acasad":
			c, v := checkAPI(ctx, cfg)
			apiVersion = v
			haveAPI = true
			checks = append(checks, c)
		case "hostd":
			if !haveAPI && cfg.SelfHealthy {
				apiVersion = brand.Version()
			}
			checks = append(checks, checkHostd(ctx, cfg, apiVersion))
		case "installation":
			checks = append(checks, checkInstallation(cfg))
		case "storage":
			checks = append(checks, checkStorage(cfg))
		case "database":
			checks = append(checks, checkDatabase(cfg))
		case "network":
			checks = append(checks, checkNetwork(ctx, cfg))
		case "system":
			checks = append(checks, checkSystem(cfg, now))
		case "btrfs":
			checks = append(checks, checkBtrfs(cfg))
		case "systemd":
			checks = append(checks, checkSystemd(ctx, cfg))
		case "updates":
			checks = append(checks, checkUpdates(cfg))
		case "backups":
			checks = append(checks, checkBackups(ctx, cfg))
		}
	}

	return Report{
		CheckedAt: now,
		Status:    overallStatus(checks),
		Version:   brand.Version(),
		Checks:    checks,
	}
}

func overallStatus(checks []Check) string {
	rank := map[string]int{StatusOK: 0, StatusWarn: 1, StatusUnknown: 2, StatusFail: 3}
	worst := StatusOK
	for _, c := range checks {
		if rank[c.Status] > rank[worst] {
			worst = c.Status
		}
	}
	return worst
}

// detectAPIURL resolves the installed acasad port from systemd's port drop-in
// or acasad.socket, falling back to port 80 (see docs/design/2026-12-24-installation.md).
func detectAPIURL(etcDir string) string {
	port := defaultPort
	for _, rel := range []string{
		filepath.Join("systemd", "system", "acasad.socket"),
		filepath.Join("systemd", "system", "acasad.socket.d", "port.conf"),
	} {
		if p := parseListenStreamPort(filepath.Join(etcDir, rel)); p != "" {
			port = p
		}
	}
	return "http://127.0.0.1:" + port
}

func parseListenStreamPort(path string) string {
	data, err := readBounded(path)
	if err != nil {
		return ""
	}
	var last string
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) != "ListenStream" {
			continue
		}
		v = strings.TrimSpace(v)
		if v == "" {
			last = ""
			continue
		}
		if p := extractPort(v); p != "" {
			last = p
		}
	}
	return last
}

func extractPort(listenStream string) string {
	if p, err := strconv.Atoi(listenStream); err == nil && p > 0 && p <= 65535 {
		return strconv.Itoa(p)
	}
	if _, port, err := net.SplitHostPort(listenStream); err == nil {
		if p, err := strconv.Atoi(port); err == nil && p > 0 && p <= 65535 {
			return strconv.Itoa(p)
		}
	}
	return ""
}

func refuseRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

func checkAPI(ctx context.Context, cfg Config) (Check, string) {
	if cfg.SelfHealthy {
		v := brand.Version()
		return result("acasad", StatusOK, "ok", "acasad is running", map[string]string{"version": v}), v
	}

	reqCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	endpoint := strings.TrimRight(cfg.APIURL, "/") + "/api/v1/health"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return result("acasad", StatusFail, "unreachable", "invalid acasad address", map[string]string{"reason": "invalid_url"}), ""
	}
	client := *cfg.HTTPClient
	if client.CheckRedirect == nil {
		client.CheckRedirect = refuseRedirect
	}
	resp, err := client.Do(req)
	if err != nil {
		return result("acasad", StatusFail, "unreachable", "acasad is not answering", map[string]string{"reason": errReason(err)}), ""
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return result("acasad", StatusFail, "unhealthy",
			fmt.Sprintf("acasad health returned HTTP %d", resp.StatusCode),
			map[string]string{"http_status": strconv.Itoa(resp.StatusCode)}), ""
	}
	var body struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&body); err != nil || body.Status != "ok" || !isValidVersion(body.Version) {
		return result("acasad", StatusFail, "unhealthy", "acasad returned an unexpected health response", nil), ""
	}
	return result("acasad", StatusOK, "ok", "acasad is running", map[string]string{"version": body.Version}), body.Version
}

// isValidVersion accepts short ASCII version strings such as "1.2.3",
// "v0.0.0-20261224-abcdef", or "devel", rejecting control characters, spaces,
// emails, or arbitrary text from an untrusted response.
func isValidVersion(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		isAlphaNum := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && c != '.' && c != '+' && c != '-' {
			return false
		}
	}
	return true
}

func checkHostd(ctx context.Context, cfg Config, apiVersion string) Check {
	if _, err := os.Stat(cfg.HostSocket); err != nil {
		if isPermErr(err) {
			return result("hostd", StatusUnknown, "permission_denied", "not enough rights to inspect acasa-hostd socket", map[string]string{"socket": cfg.HostSocket})
		}
		return result("hostd", StatusFail, "unreachable", "acasa-hostd socket is missing", map[string]string{"socket": cfg.HostSocket})
	}

	// Probe the Unix socket directly so EACCES/EPERM is reported as unknown rather than unreachable.
	dialCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	var d net.Dialer
	probe, err := d.DialContext(dialCtx, "unix", cfg.HostSocket)
	if err != nil {
		if isPermErr(err) {
			return result("hostd", StatusUnknown, "permission_denied", "not enough rights to connect to acasa-hostd", map[string]string{"socket": cfg.HostSocket})
		}
		return result("hostd", StatusFail, "unreachable", "acasa-hostd is not answering", map[string]string{"reason": errReason(err)})
	}
	_ = probe.Close()

	absSocket, err := filepath.Abs(cfg.HostSocket)
	if err != nil {
		absSocket = cfg.HostSocket
	}
	conn, err := grpc.NewClient("unix:"+absSocket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return result("hostd", StatusFail, "unreachable", "could not create client for acasa-hostd", map[string]string{"reason": errReason(err)})
	}
	defer func() { _ = conn.Close() }()

	callCtx, callCancel := context.WithTimeout(ctx, probeTimeout)
	defer callCancel()
	resp, err := hostdv1.NewHostServiceClient(conn).GetStatus(callCtx, &hostdv1.GetStatusRequest{})
	if err != nil {
		return result("hostd", StatusFail, "unreachable", "acasa-hostd did not answer GetStatus", map[string]string{"reason": errReason(err)})
	}

	hostVersion := resp.GetVersion()
	if hostVersion != "" && !isValidVersion(hostVersion) {
		return result("hostd", StatusFail, "unhealthy", "acasa-hostd returned an unexpected version", nil)
	}
	details := map[string]string{
		"version":     hostVersion,
		"setup_state": setupStateName(resp.GetSetupState()),
	}
	switch {
	case resp.GetAuditLogBroken():
		return result("hostd", StatusFail, "audit_log_broken", "acasa-hostd cannot write its audit log; admin changes are refused, except for sudo acasa admin reset and the setup after it", details)
	case resp.GetSetupState() == hostdv1.SetupState_SETUP_STATE_DAMAGED:
		return result("hostd", StatusFail, "credentials_damaged", "admin credentials are missing or damaged; run sudo acasa admin reset", details)
	case apiVersion != "" && hostVersion != "" && apiVersion != hostVersion:
		details["acasad_version"] = apiVersion
		return result("hostd", StatusWarn, "version_mismatch",
			fmt.Sprintf("acasad (%s) and acasa-hostd (%s) are on different versions", apiVersion, hostVersion), details)
	case resp.GetSetupState() == hostdv1.SetupState_SETUP_STATE_WAITING:
		return result("hostd", StatusOK, "setup_waiting", "acasa-hostd is running and waiting for first-time setup", details)
	default:
		return result("hostd", StatusOK, "ok", "acasa-hostd is running", details)
	}
}

func setupStateName(s hostdv1.SetupState) string {
	switch s {
	case hostdv1.SetupState_SETUP_STATE_WAITING:
		return "waiting"
	case hostdv1.SetupState_SETUP_STATE_DONE:
		return "done"
	case hostdv1.SetupState_SETUP_STATE_DAMAGED:
		return "damaged"
	default:
		return "unknown"
	}
}

type pathKind int

const (
	kindDir pathKind = iota
	kindRegular
	kindSymlinkDir
	kindSocket
)

type installPathSpec struct {
	label string
	path  string
	kind  pathKind
	owner string      // "root" or "acasa"
	group string      // optional group name (e.g. "acasa" for hostd.sock)
	mode  fs.FileMode // exact expected permission bits (ignored for symlinks)
}

func checkInstallation(cfg Config) Check {
	details := map[string]string{"data_dir": cfg.DataDir, "config_dir": cfg.ConfigDir}
	if _, err := os.Lstat(cfg.DataDir); err != nil {
		details["items"] = "data_dir"
		if isPermErr(err) {
			return result("installation", StatusUnknown, "permission_denied", "not enough rights to inspect "+cfg.DataDir, details)
		}
		return result("installation", StatusWarn, "not_installed", cfg.DataDir+" does not exist yet", details)
	}

	// Paths, owners and modes from docs/design/2026-12-24-installation.md.
	specs := []installPathSpec{
		{label: "data_dir", path: cfg.DataDir, kind: kindDir, owner: "root", mode: 0o755},
		{label: "core", path: filepath.Join(cfg.DataDir, "core"), kind: kindDir, owner: "acasa", mode: 0o700},
		{label: "hostd", path: filepath.Join(cfg.DataDir, "hostd"), kind: kindDir, owner: "root", mode: 0o700},
		{label: "releases/current", path: filepath.Join(cfg.DataDir, "releases", "current"), kind: kindSymlinkDir, owner: "root"},
		{label: "installation.json", path: filepath.Join(cfg.DataDir, "installation.json"), kind: kindRegular, owner: "root", mode: 0o644},
		{label: "config_dir", path: cfg.ConfigDir, kind: kindDir, owner: "root", mode: 0o755},
		{label: "hostd.sock", path: cfg.HostSocket, kind: kindSocket, owner: "root", group: "acasa", mode: 0o660},
	}

	var (
		missing, missingLabels       []string
		wrongType, wrongTypeLabels   []string
		badMode, badModeLabels       []string
		badOwner, badOwnerLabels     []string
		permDenied, permDeniedLabels []string
	)
	for _, spec := range specs {
		st, err := os.Lstat(spec.path)
		if err != nil {
			if isPermErr(err) {
				permDenied = append(permDenied, spec.path)
				permDeniedLabels = append(permDeniedLabels, spec.label)
			} else if errors.Is(err, fs.ErrNotExist) {
				missing = append(missing, spec.path)
				missingLabels = append(missingLabels, spec.label)
			} else {
				wrongType = append(wrongType, spec.path)
				wrongTypeLabels = append(wrongTypeLabels, spec.label)
			}
			continue
		}
		if !matchesKind(spec.path, st, spec.kind) {
			wrongType = append(wrongType, spec.path)
			wrongTypeLabels = append(wrongTypeLabels, spec.label)
			continue
		}
		if spec.kind != kindSymlinkDir && st.Mode().Perm() != spec.mode {
			badMode = append(badMode, fmt.Sprintf("%s (%#o!=%#o)", spec.path, st.Mode().Perm(), spec.mode))
			badModeLabels = append(badModeLabels, spec.label)
		}
		if reason := checkOwnership(st, spec.owner, spec.group, cfg.OwnerLookup); reason != "" {
			badOwner = append(badOwner, fmt.Sprintf("%s (%s)", spec.path, reason))
			badOwnerLabels = append(badOwnerLabels, spec.label)
		}
	}

	if len(wrongType) > 0 {
		details["wrong_type"] = strings.Join(wrongType, ", ")
		details["items"] = strings.Join(wrongTypeLabels, ", ")
		return result("installation", StatusFail, "installation_damaged", "acasa installation paths have unexpected file types", details)
	}
	if len(badMode) > 0 {
		details["bad_mode"] = strings.Join(badMode, ", ")
		details["items"] = strings.Join(badModeLabels, ", ")
		return result("installation", StatusFail, "permissions_wrong", "acasa installation paths have unexpected permissions", details)
	}
	if len(badOwner) > 0 {
		details["bad_owner"] = strings.Join(badOwner, ", ")
		details["items"] = strings.Join(badOwnerLabels, ", ")
		return result("installation", StatusFail, "ownership_wrong", "acasa installation paths have unexpected owners", details)
	}

	instPath := filepath.Join(cfg.DataDir, "installation.json")
	finished := false
	unfinished := false
	if raw, err := readRegularBounded(instPath); err == nil {
		var meta struct {
			Version  string `json:"version"`
			Finished *bool  `json:"finished"`
		}
		if err := json.Unmarshal(raw, &meta); err != nil {
			details["items"] = "installation.json"
			return result("installation", StatusFail, "installation_damaged", "installation.json is damaged", details)
		}
		if meta.Version != "" {
			if !isValidVersion(meta.Version) {
				details["items"] = "installation.json"
				return result("installation", StatusFail, "installation_damaged", "installation.json has an invalid version", details)
			}
			details["installed_version"] = meta.Version
		}
		if meta.Finished != nil {
			if *meta.Finished {
				finished = true
			} else {
				unfinished = true
			}
		}
	} else if isPermErr(err) {
		permDenied = append(permDenied, instPath)
		permDeniedLabels = append(permDeniedLabels, "installation.json")
	} else if !errors.Is(err, fs.ErrNotExist) {
		details["items"] = "installation.json"
		return result("installation", StatusFail, "installation_damaged", "installation.json is unreadable", details)
	}

	if len(missing) > 0 {
		details["missing"] = strings.Join(missing, ", ")
		details["items"] = strings.Join(missingLabels, ", ")
		if finished {
			return result("installation", StatusFail, "installation_incomplete", "installed server is missing required paths", details)
		}
		return result("installation", StatusWarn, "installation_incomplete", "some installation paths are missing", details)
	}
	if unfinished {
		details["items"] = "installation.json"
		return result("installation", StatusWarn, "installation_unfinished", "installation did not finish; run the installer again", details)
	}
	if len(permDenied) > 0 {
		details["unreadable"] = strings.Join(permDenied, ", ")
		details["items"] = strings.Join(permDeniedLabels, ", ")
		return result("installation", StatusUnknown, "permission_denied", "not enough rights to inspect all installation paths", details)
	}
	return result("installation", StatusOK, "ok", "installation paths, owners and permissions look right", details)
}

func matchesKind(path string, st fs.FileInfo, kind pathKind) bool {
	switch kind {
	case kindDir:
		return st.IsDir()
	case kindRegular:
		return st.Mode().IsRegular()
	case kindSocket:
		return st.Mode()&fs.ModeSocket != 0
	case kindSymlinkDir:
		if st.Mode()&fs.ModeSymlink == 0 {
			return false
		}
		target, err := os.Stat(path)
		return err == nil && target.IsDir()
	default:
		return false
	}
}

func checkOwnership(st fs.FileInfo, wantOwner, wantGroup string, lookup func(string) (int, int, bool)) string {
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || lookup == nil {
		return ""
	}
	if wantOwner != "" {
		uid, _, found := lookup(wantOwner)
		if !found {
			return "missing_user_" + wantOwner
		}
		if int(sys.Uid) != uid {
			return fmt.Sprintf("uid=%d!=%s(%d)", sys.Uid, wantOwner, uid)
		}
	}
	if wantGroup != "" {
		_, gid, found := lookup(wantGroup)
		if !found {
			return "missing_group_" + wantGroup
		}
		if int(sys.Gid) != gid {
			return fmt.Sprintf("gid=%d!=%s(%d)", sys.Gid, wantGroup, gid)
		}
	}
	return ""
}

func lookupSystemUser(name string) (uid, gid int, ok bool) {
	if name == "root" {
		return 0, 0, true
	}
	u, err := user.Lookup(name)
	if err != nil {
		return 0, 0, false
	}
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return uid, gid, true
}

func checkStorage(cfg Config) Check {
	// Inside acasad (ProtectSystem=strict), only core is mounted read-write,
	// while releases execute from DataDir. Check ro/free-space on core (falling
	// back to DataDir's ancestor before core exists) and noexec on DataDir.
	coreTarget, err := existingAncestor(filepath.Join(cfg.DataDir, "core"))
	if err != nil {
		if isPermErr(err) {
			return result("storage", StatusUnknown, "permission_denied", "not enough rights to inspect "+cfg.DataDir, map[string]string{"path": cfg.DataDir})
		}
		return result("storage", StatusFail, "statfs_failed", "could not locate mount point for "+cfg.DataDir, map[string]string{"path": cfg.DataDir})
	}
	execTarget, _ := existingAncestor(cfg.DataDir)
	if execTarget == "" {
		execTarget = coreTarget
	}

	details := map[string]string{"path": coreTarget, "target": "core"}
	mountinfo := filepath.Join(cfg.ProcDir, "self", "mountinfo")

	mp, opts, mpErr := findMountInfo(mountinfo, coreTarget)
	if mpErr != nil {
		if isPermErr(mpErr) {
			return result("storage", StatusUnknown, "permission_denied", "not enough rights to read mount options", details)
		}
		details["mount_info_reason"] = errReason(mpErr)
	} else if mp != "" {
		details["mount_point"] = mp
		readonly := slices.Contains(opts, "ro")
		details["readonly"] = strconv.FormatBool(readonly)
		if readonly {
			return result("storage", StatusFail, "mount_readonly", fmt.Sprintf("filesystem at %s is mounted read-only", mp), details)
		}
	}
	if execMP, execOpts, err := findMountInfo(mountinfo, execTarget); err == nil && execMP != "" {
		noexec := slices.Contains(execOpts, "noexec")
		details["noexec"] = strconv.FormatBool(noexec)
		if noexec {
			details["exec_mount_point"] = execMP
			details["target"] = "data_dir"
			return result("storage", StatusFail, "mount_noexec", fmt.Sprintf("filesystem at %s is mounted noexec; acasa cannot run releases from it", execMP), details)
		}
	}

	space, err := cfg.Statfs(coreTarget)
	if err != nil {
		if isPermErr(err) {
			return result("storage", StatusUnknown, "permission_denied", "not enough rights to check free disk space", details)
		}
		return result("storage", StatusFail, "statfs_failed", "could not check free disk space", details)
	}
	details["free_bytes"] = strconv.FormatUint(space.FreeBytes, 10)
	details["total_bytes"] = strconv.FormatUint(space.TotalBytes, 10)
	var freePct float64
	if space.TotalBytes > 0 {
		freePct = float64(space.FreeBytes) * 100 / float64(space.TotalBytes)
		details["free_percent"] = fmt.Sprintf("%.1f", freePct)
	}

	if space.FreeBytes < criticalFreeFloor || (space.TotalBytes > 0 && freePct < criticalFreePct && space.FreeBytes < criticalFreeCap) {
		return result("storage", StatusFail, "disk_critical", fmt.Sprintf("critically low free disk space on %s (%.1f%% free)", coreTarget, freePct), details)
	}
	if space.FreeBytes < warnFreeFloor || (space.TotalBytes > 0 && freePct < warnFreePct && space.FreeBytes < warnFreeCap) {
		return result("storage", StatusWarn, "disk_low", fmt.Sprintf("low free disk space on %s (%.1f%% free)", coreTarget, freePct), details)
	}
	return result("storage", StatusOK, "ok", fmt.Sprintf("data filesystem has %.1f%% free space", freePct), details)
}

func checkDatabase(cfg Config) Check {
	dbPath := cfg.DatabasePath
	st, ok, err := inspectSQLiteFile(dbPath)
	if err != nil {
		switch {
		case isPermErr(err):
			return result("database", StatusUnknown, "permission_denied", "not enough rights to inspect acasa.db", map[string]string{"path": dbPath})
		case errors.Is(err, fs.ErrNotExist):
			return result("database", StatusWarn, "not_created", "acasa.db does not exist yet", map[string]string{"path": dbPath})
		case errors.Is(err, errNotRegularFile):
			return result("database", StatusFail, "database_not_regular", "acasa.db is not a regular file", map[string]string{"path": dbPath})
		default:
			return result("database", StatusFail, "database_corrupt", "acasa.db could not be read", map[string]string{"path": dbPath, "reason": errReason(err)})
		}
	}
	if st.Mode().Perm()&0o077 != 0 {
		mode := fmt.Sprintf("%#o", st.Mode().Perm())
		return result("database", StatusFail, "permissions_too_open", fmt.Sprintf("acasa.db is readable by others (%s); expected 0600", mode), map[string]string{"path": dbPath, "mode": mode})
	}
	if !ok {
		return result("database", StatusFail, "database_corrupt", "acasa.db does not start with a valid SQLite header", map[string]string{"path": dbPath})
	}

	// metrics.db lives beside acasa.db and is replaceable, so damage warns,
	// while permission errors must report unknown rather than ok.
	metricsPath := filepath.Join(filepath.Dir(dbPath), "metrics.db")
	_, mOK, mErr := inspectSQLiteFile(metricsPath)
	switch {
	case mErr == nil && !mOK:
		return result("database", StatusWarn, "metrics_corrupt", "acasa.db is intact, but metrics.db looks damaged (acasad will recreate it)", map[string]string{"path": metricsPath})
	case isPermErr(mErr):
		return result("database", StatusUnknown, "permission_denied", "not enough rights to inspect metrics.db", map[string]string{"path": metricsPath})
	case errors.Is(mErr, errNotRegularFile):
		return result("database", StatusWarn, "metrics_not_regular", "metrics.db is not a regular file", map[string]string{"path": metricsPath})
	}

	return result("database", StatusOK, "ok", "acasa.db is present, private and readable", map[string]string{"size_bytes": strconv.FormatInt(st.Size(), 10)})
}

// openRegularNoFollow refuses symlinks, FIFOs, devices and directories so root
// checks never block on a FIFO or follow an attacker-placed link inside core/.
func openRegularNoFollow(path string) (*os.File, fs.FileInfo, error) {
	lst, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !lst.Mode().IsRegular() {
		return nil, nil, errNotRegularFile
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, nil, errNotRegularFile
		}
		return nil, nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	fst, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !fst.Mode().IsRegular() || !os.SameFile(lst, fst) {
		_ = f.Close()
		return nil, nil, errNotRegularFile
	}
	return f, fst, nil
}

func inspectSQLiteFile(path string) (fs.FileInfo, bool, error) {
	f, st, err := openRegularNoFollow(path)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, len(sqliteHeader))
	if _, err := io.ReadFull(f, buf); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return st, false, nil
		}
		return st, false, err
	}
	return st, string(buf) == sqliteHeader, nil
}

func checkNetwork(ctx context.Context, cfg Config) Check {
	status, err := cfg.Network(ctx)
	if err != nil {
		return result("network", StatusUnknown, "network_unreadable", "could not inspect host networking", nil)
	}

	upWithAddr := 0
	for _, iface := range status.Interfaces {
		if iface.LinkUp && (len(iface.IPv4) > 0 || len(iface.IPv6) > 0) {
			upWithAddr++
		}
	}
	details := map[string]string{
		"interfaces_up": strconv.Itoa(upWithAddr),
		"gateways":      strconv.Itoa(len(status.Gateways)),
		"dns_servers":   strconv.Itoa(len(status.DNS)),
		"mdns_active":   strconv.FormatBool(status.MDNSHostname != ""),
	}

	switch {
	case upWithAddr == 0:
		return result("network", StatusFail, "no_link", "no active network interface with an IP address", details)
	case len(status.Gateways) == 0:
		return result("network", StatusWarn, "no_gateway", "network interface is up, but no default gateway is configured", details)
	case len(status.DNS) == 0:
		return result("network", StatusWarn, "no_dns", "network interface is up, but no DNS server is configured", details)
	default:
		return result("network", StatusOK, "ok", "network, default gateway and DNS are configured", details)
	}
}

func checkSystem(cfg Config, now time.Time) Check {
	if now.Year() < minValidYear {
		return result("system", StatusWarn, "clock_skew",
			fmt.Sprintf("system clock is set to %d; TLS and metrics history may fail", now.Year()),
			map[string]string{"year": strconv.Itoa(now.Year())})
	}
	avail, total, err := readMemAvailable(filepath.Join(cfg.ProcDir, "meminfo"))
	if err != nil && isPermErr(err) {
		return result("system", StatusUnknown, "permission_denied", "not enough rights to read memory usage", nil)
	}
	_, syncErr := os.Stat(filepath.Join(cfg.RunDir, "systemd", "timesync", "synchronized"))
	details := map[string]string{
		"clock_synchronized": strconv.FormatBool(syncErr == nil),
	}
	if err == nil {
		details["memory_available_bytes"] = strconv.FormatUint(avail, 10)
		details["memory_total_bytes"] = strconv.FormatUint(total, 10)
		if avail < lowMemoryBytes {
			return result("system", StatusWarn, "memory_low", "available memory is below 128 MiB", details)
		}
	}
	var summary string
	switch {
	case err == nil && syncErr == nil:
		summary = "system clock is synchronized and memory looks healthy"
	case err == nil:
		summary = "system clock is plausible (2026 or later) and memory looks healthy"
	case syncErr == nil:
		summary = "system clock is synchronized; memory usage unavailable"
	default:
		summary = "system clock is plausible (2026 or later); memory usage unavailable"
	}
	return result("system", StatusOK, "ok", summary, details)
}

func readMemAvailable(path string) (avail, total uint64, err error) {
	data, err := readBounded(path)
	if err != nil {
		return 0, 0, err
	}
	var gotAvail, gotTotal bool
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		v, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			total, gotTotal = v*1024, true
		case "MemAvailable:":
			avail, gotAvail = v*1024, true
		}
	}
	if !gotAvail || !gotTotal {
		return 0, 0, fs.ErrNotExist
	}
	return avail, total, nil
}

func findMountInfo(mountinfoPath, target string) (mountPoint string, options []string, err error) {
	data, err := readBounded(mountinfoPath)
	if err != nil {
		return "", nil, err
	}
	resolved, err := filepath.Abs(target)
	if err != nil {
		resolved = filepath.Clean(target)
	}
	if realPath, err := filepath.EvalSymlinks(resolved); err == nil {
		resolved = realPath
	}

	bestLen := -1
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 10 {
			continue
		}
		mp := unescapeMountPath(fields[4])
		if !pathWithin(resolved, mp) || len(mp) < bestLen {
			continue
		}
		bestLen = len(mp)
		mountPoint = mp
		opts := strings.Split(fields[5], ",")
		if sep := slices.Index(fields[6:], "-"); sep >= 0 {
			if superIdx := 6 + sep + 3; superIdx < len(fields) {
				opts = append(opts, strings.Split(fields[superIdx], ",")...)
			}
		}
		options = opts
	}
	return mountPoint, options, nil
}

func unescapeMountPath(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(s)
}

func pathWithin(target, mountPoint string) bool {
	if mountPoint == "/" {
		return strings.HasPrefix(target, "/")
	}
	return target == mountPoint || strings.HasPrefix(target, mountPoint+"/")
}

func existingAncestor(path string) (string, error) {
	p, err := filepath.Abs(path)
	if err != nil {
		p = filepath.Clean(path)
	}
	for {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", fs.ErrNotExist
		}
		p = parent
	}
}

func statfsDiskSpace(path string) (DiskSpace, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return DiskSpace{}, err
	}
	if st.Bsize <= 0 {
		return DiskSpace{}, errors.New("invalid filesystem block size")
	}
	bsize := uint64(st.Bsize)
	return DiskSpace{FreeBytes: st.Bavail * bsize, TotalBytes: st.Blocks * bsize}, nil
}

func isPermErr(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM)
}

func errReason(err error) string {
	switch {
	case err == nil:
		return ""
	case isPermErr(err):
		return "permission_denied"
	case errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err):
		return "timeout"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused"
	case errors.Is(err, fs.ErrNotExist):
		return "not_found"
	default:
		return "unavailable"
	}
}

func readBounded(path string) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // reads fixed host diagnostic paths
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, maxReadBytes))
}

func readRegularBounded(path string) ([]byte, error) {
	f, _, err := openRegularNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, maxReadBytes))
}
