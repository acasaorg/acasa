// Package doctor checks whether an acasa server is healthy and builds a
// redacted diagnostic bundle safe to share. docs/architecture/diagnostics.md
// explains the rules.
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
	defaultAPIURL     = "http://127.0.0.1:8080"
	probeTimeout      = 2 * time.Second

	criticalFreeBytes = 512 << 20 // 512 MiB
	warnFreeBytes     = 2 << 30   // 2 GiB
	criticalFreePct   = 5.0
	warnFreePct       = 15.0
	lowMemoryBytes    = 128 << 20 // 128 MiB
	minValidYear      = 2026

	sqliteHeader = "SQLite format 3\x00"
	maxReadBytes = 1 << 20
)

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
	LogFiles     []string

	// Overridable seams for tests.
	ProcDir    string
	EtcDir     string
	Network    func(context.Context) (network.Status, error)
	Now        func() time.Time
	HTTPClient *http.Client
	Statfs     func(string) (DiskSpace, error)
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
	if c.APIURL == "" {
		c.APIURL = defaultAPIURL
	}
	if c.ProcDir == "" {
		c.ProcDir = "/proc"
	}
	if c.EtcDir == "" {
		c.EtcDir = "/etc"
	}
	if c.Network == nil {
		c.Network = network.Inspect
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.HTTPClient == nil {
		c.HTTPClient = &http.Client{Timeout: probeTimeout}
	}
	if c.Statfs == nil {
		c.Statfs = statfsDiskSpace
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

// Run executes every Step 1 health check. A failing or unreachable component
// never stops the remaining checks from running.
func Run(ctx context.Context, cfg Config) Report {
	cfg = cfg.withDefaults()
	now := cfg.Now().UTC()

	apiCheck, apiVersion := checkAPI(ctx, cfg)
	hostdCheck := checkHostd(ctx, cfg, apiVersion)
	checks := []Check{
		apiCheck,
		hostdCheck,
		checkInstallation(cfg),
		checkStorage(cfg),
		checkDatabase(cfg),
		checkNetwork(ctx, cfg),
		checkSystem(cfg, now),
	}

	return Report{
		CheckedAt: now,
		Status:    overallStatus(checks),
		Version:   brand.Version(),
		Checks:    checks,
	}
}

func overallStatus(checks []Check) string {
	rank := map[string]int{
		StatusOK:      0,
		StatusWarn:    1,
		StatusUnknown: 2,
		StatusFail:    3,
	}
	worst := StatusOK
	for _, c := range checks {
		if rank[c.Status] > rank[worst] {
			worst = c.Status
		}
	}
	return worst
}

func checkAPI(ctx context.Context, cfg Config) (Check, string) {
	if cfg.SelfHealthy {
		v := brand.Version()
		return Check{
			Name:    "acasad",
			Status:  StatusOK,
			Code:    "ok",
			Summary: "acasad is running",
			Details: map[string]string{"version": v},
		}, v
	}

	reqCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	endpoint := strings.TrimRight(cfg.APIURL, "/") + "/api/v1/health"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Check{
			Name:    "acasad",
			Status:  StatusFail,
			Code:    "unreachable",
			Summary: "invalid acasad address",
		}, ""
	}
	resp, err := cfg.HTTPClient.Do(req)
	if err != nil {
		return Check{
			Name:    "acasad",
			Status:  StatusFail,
			Code:    "unreachable",
			Summary: "acasad is not answering",
			Details: map[string]string{"error": Redact(err.Error())},
		}, ""
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return Check{
			Name:    "acasad",
			Status:  StatusFail,
			Code:    "unhealthy",
			Summary: fmt.Sprintf("acasad health returned HTTP %d", resp.StatusCode),
			Details: map[string]string{"http_status": strconv.Itoa(resp.StatusCode)},
		}, ""
	}
	var body struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&body); err != nil || body.Status != "ok" {
		return Check{
			Name:    "acasad",
			Status:  StatusFail,
			Code:    "unhealthy",
			Summary: "acasad returned an unexpected health response",
		}, ""
	}
	return Check{
		Name:    "acasad",
		Status:  StatusOK,
		Code:    "ok",
		Summary: "acasad is running",
		Details: map[string]string{"version": body.Version},
	}, body.Version
}

func checkHostd(ctx context.Context, cfg Config, apiVersion string) Check {
	if _, err := os.Stat(cfg.HostSocket); err != nil {
		if isPermErr(err) {
			return Check{
				Name:    "hostd",
				Status:  StatusUnknown,
				Code:    "permission_denied",
				Summary: "not enough rights to inspect acasa-hostd socket",
				Details: map[string]string{"socket": cfg.HostSocket},
			}
		}
		return Check{
			Name:    "hostd",
			Status:  StatusFail,
			Code:    "unreachable",
			Summary: "acasa-hostd socket is missing",
			Details: map[string]string{"socket": cfg.HostSocket},
		}
	}

	// Probe the Unix socket directly first so EACCES/EPERM is reported as
	// unknown ("couldn't look") rather than failing as unreachable.
	dialCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	var d net.Dialer
	probe, err := d.DialContext(dialCtx, "unix", cfg.HostSocket)
	if err != nil {
		if isPermErr(err) {
			return Check{
				Name:    "hostd",
				Status:  StatusUnknown,
				Code:    "permission_denied",
				Summary: "not enough rights to connect to acasa-hostd",
				Details: map[string]string{"socket": cfg.HostSocket},
			}
		}
		return Check{
			Name:    "hostd",
			Status:  StatusFail,
			Code:    "unreachable",
			Summary: "acasa-hostd is not answering",
			Details: map[string]string{"error": Redact(err.Error())},
		}
	}
	_ = probe.Close()

	absSocket, err := filepath.Abs(cfg.HostSocket)
	if err != nil {
		absSocket = cfg.HostSocket
	}
	conn, err := grpc.NewClient("unix:"+absSocket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return Check{
			Name:    "hostd",
			Status:  StatusFail,
			Code:    "unreachable",
			Summary: "could not create client for acasa-hostd",
		}
	}
	defer func() { _ = conn.Close() }()

	callCtx, callCancel := context.WithTimeout(ctx, probeTimeout)
	defer callCancel()
	resp, err := hostdv1.NewHostServiceClient(conn).GetStatus(callCtx, &hostdv1.GetStatusRequest{})
	if err != nil {
		return Check{
			Name:    "hostd",
			Status:  StatusFail,
			Code:    "unreachable",
			Summary: "acasa-hostd did not answer GetStatus",
			Details: map[string]string{"error": Redact(err.Error())},
		}
	}

	details := map[string]string{
		"version":     resp.GetVersion(),
		"setup_state": setupStateName(resp.GetSetupState()),
	}
	if resp.GetAuditLogBroken() {
		return Check{
			Name:    "hostd",
			Status:  StatusFail,
			Code:    "audit_log_broken",
			Summary: "acasa-hostd cannot write its audit log; admin changes are refused",
			Details: details,
		}
	}
	if resp.GetSetupState() == hostdv1.SetupState_SETUP_STATE_DAMAGED {
		return Check{
			Name:    "hostd",
			Status:  StatusFail,
			Code:    "credentials_damaged",
			Summary: "admin credentials are missing or damaged; run sudo acasa admin reset",
			Details: details,
		}
	}
	if apiVersion != "" && resp.GetVersion() != "" && apiVersion != resp.GetVersion() {
		details["acasad_version"] = apiVersion
		return Check{
			Name:    "hostd",
			Status:  StatusWarn,
			Code:    "version_mismatch",
			Summary: fmt.Sprintf("acasad (%s) and acasa-hostd (%s) are on different versions", apiVersion, resp.GetVersion()),
			Details: details,
		}
	}
	if resp.GetSetupState() == hostdv1.SetupState_SETUP_STATE_WAITING {
		return Check{
			Name:    "hostd",
			Status:  StatusOK,
			Code:    "setup_waiting",
			Summary: "acasa-hostd is running and waiting for first-time setup",
			Details: details,
		}
	}
	return Check{
		Name:    "hostd",
		Status:  StatusOK,
		Code:    "ok",
		Summary: "acasa-hostd is running",
		Details: details,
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

func checkInstallation(cfg Config) Check {
	info, err := os.Stat(cfg.DataDir)
	if err != nil {
		if isPermErr(err) {
			return Check{
				Name:    "installation",
				Status:  StatusUnknown,
				Code:    "permission_denied",
				Summary: "not enough rights to inspect " + cfg.DataDir,
				Details: map[string]string{"data_dir": cfg.DataDir},
			}
		}
		return Check{
			Name:    "installation",
			Status:  StatusWarn,
			Code:    "not_installed",
			Summary: cfg.DataDir + " does not exist yet",
			Details: map[string]string{"data_dir": cfg.DataDir},
		}
	}
	if !info.IsDir() {
		return Check{
			Name:    "installation",
			Status:  StatusFail,
			Code:    "installation_damaged",
			Summary: cfg.DataDir + " is not a directory",
			Details: map[string]string{"data_dir": cfg.DataDir},
		}
	}

	details := map[string]string{"data_dir": cfg.DataDir, "config_dir": cfg.ConfigDir}
	var permDenied []string
	var openPaths []string

	if st, err := os.Stat(cfg.ConfigDir); err == nil {
		if !st.IsDir() {
			return Check{
				Name:    "installation",
				Status:  StatusFail,
				Code:    "installation_damaged",
				Summary: cfg.ConfigDir + " is not a directory",
				Details: details,
			}
		}
	} else if isPermErr(err) {
		permDenied = append(permDenied, cfg.ConfigDir)
	}

	// core and hostd must be private (0700); hostd.sock must not be world-accessible (0660).
	for _, spec := range []struct {
		path string
		mask fs.FileMode
	}{
		{filepath.Join(cfg.DataDir, "core"), 0o077},
		{filepath.Join(cfg.DataDir, "hostd"), 0o077},
		{cfg.HostSocket, 0o007},
	} {
		st, err := os.Stat(spec.path)
		if err != nil {
			if isPermErr(err) {
				permDenied = append(permDenied, spec.path)
			}
			continue
		}
		if st.Mode().Perm()&spec.mask != 0 {
			openPaths = append(openPaths, fmt.Sprintf("%s (%#o)", spec.path, st.Mode().Perm()))
		}
	}

	if len(openPaths) > 0 {
		details["too_open"] = strings.Join(openPaths, ", ")
		return Check{
			Name:    "installation",
			Status:  StatusFail,
			Code:    "permissions_too_open",
			Summary: "private acasa paths have overly permissive modes",
			Details: details,
		}
	}

	instPath := filepath.Join(cfg.DataDir, "installation.json")
	if raw, err := readBounded(instPath); err == nil {
		var meta struct {
			Version  string `json:"version"`
			Finished *bool  `json:"finished"`
		}
		if err := json.Unmarshal(raw, &meta); err != nil {
			return Check{
				Name:    "installation",
				Status:  StatusFail,
				Code:    "installation_damaged",
				Summary: "installation.json is damaged",
				Details: details,
			}
		}
		if meta.Version != "" {
			details["installed_version"] = meta.Version
		}
		if meta.Finished != nil && !*meta.Finished {
			return Check{
				Name:    "installation",
				Status:  StatusWarn,
				Code:    "installation_unfinished",
				Summary: "installation did not finish; run the installer again",
				Details: details,
			}
		}
	} else if isPermErr(err) {
		permDenied = append(permDenied, instPath)
	}

	if len(permDenied) > 0 {
		details["unreadable"] = strings.Join(permDenied, ", ")
		return Check{
			Name:    "installation",
			Status:  StatusUnknown,
			Code:    "permission_denied",
			Summary: "not enough rights to inspect all installation paths",
			Details: details,
		}
	}

	return Check{
		Name:    "installation",
		Status:  StatusOK,
		Code:    "ok",
		Summary: "installation paths and permissions look right",
		Details: details,
	}
}

func checkStorage(cfg Config) Check {
	target, err := existingAncestor(cfg.DataDir)
	if err != nil {
		if isPermErr(err) {
			return Check{
				Name:    "storage",
				Status:  StatusUnknown,
				Code:    "permission_denied",
				Summary: "not enough rights to inspect " + cfg.DataDir,
				Details: map[string]string{"path": cfg.DataDir},
			}
		}
		return Check{
			Name:    "storage",
			Status:  StatusFail,
			Code:    "statfs_failed",
			Summary: "could not locate mount point for " + cfg.DataDir,
			Details: map[string]string{"path": cfg.DataDir},
		}
	}

	details := map[string]string{"path": target}
	mp, opts, mpErr := findMountInfo(filepath.Join(cfg.ProcDir, "self", "mountinfo"), target)
	if mpErr != nil && isPermErr(mpErr) {
		return Check{
			Name:    "storage",
			Status:  StatusUnknown,
			Code:    "permission_denied",
			Summary: "not enough rights to read mount options",
			Details: details,
		}
	}
	if mpErr == nil && mp != "" {
		details["mount_point"] = mp
		if slices.Contains(opts, "ro") {
			return Check{
				Name:    "storage",
				Status:  StatusFail,
				Code:    "mount_readonly",
				Summary: fmt.Sprintf("filesystem at %s is mounted read-only", mp),
				Details: details,
			}
		}
		if slices.Contains(opts, "noexec") {
			return Check{
				Name:    "storage",
				Status:  StatusFail,
				Code:    "mount_noexec",
				Summary: fmt.Sprintf("filesystem at %s is mounted noexec; acasa cannot run releases from it", mp),
				Details: details,
			}
		}
	}

	space, err := cfg.Statfs(target)
	if err != nil {
		if isPermErr(err) {
			return Check{
				Name:    "storage",
				Status:  StatusUnknown,
				Code:    "permission_denied",
				Summary: "not enough rights to check free disk space",
				Details: details,
			}
		}
		return Check{
			Name:    "storage",
			Status:  StatusFail,
			Code:    "statfs_failed",
			Summary: "could not check free disk space",
			Details: details,
		}
	}
	details["free_bytes"] = strconv.FormatUint(space.FreeBytes, 10)
	details["total_bytes"] = strconv.FormatUint(space.TotalBytes, 10)
	var freePct float64
	if space.TotalBytes > 0 {
		freePct = float64(space.FreeBytes) * 100 / float64(space.TotalBytes)
		details["free_percent"] = fmt.Sprintf("%.1f", freePct)
	}

	if space.FreeBytes < criticalFreeBytes || (space.TotalBytes > 0 && freePct < criticalFreePct) {
		return Check{
			Name:    "storage",
			Status:  StatusFail,
			Code:    "disk_critical",
			Summary: fmt.Sprintf("critically low free disk space on %s (%.1f%% free)", target, freePct),
			Details: details,
		}
	}
	if space.FreeBytes < warnFreeBytes || (space.TotalBytes > 0 && freePct < warnFreePct) {
		return Check{
			Name:    "storage",
			Status:  StatusWarn,
			Code:    "disk_low",
			Summary: fmt.Sprintf("low free disk space on %s (%.1f%% free)", target, freePct),
			Details: details,
		}
	}
	return Check{
		Name:    "storage",
		Status:  StatusOK,
		Code:    "ok",
		Summary: fmt.Sprintf("data filesystem has %.1f%% free space", freePct),
		Details: details,
	}
}

func checkDatabase(cfg Config) Check {
	dbPath := cfg.DatabasePath
	st, err := os.Stat(dbPath)
	if err != nil {
		if isPermErr(err) {
			return Check{
				Name:    "database",
				Status:  StatusUnknown,
				Code:    "permission_denied",
				Summary: "not enough rights to inspect acasa.db",
				Details: map[string]string{"path": dbPath},
			}
		}
		if errors.Is(err, fs.ErrNotExist) {
			return Check{
				Name:    "database",
				Status:  StatusWarn,
				Code:    "not_created",
				Summary: "acasa.db does not exist yet",
				Details: map[string]string{"path": dbPath},
			}
		}
		return Check{
			Name:    "database",
			Status:  StatusFail,
			Code:    "unreadable",
			Summary: "could not inspect acasa.db",
			Details: map[string]string{"path": dbPath},
		}
	}
	if st.Mode().Perm()&0o077 != 0 {
		mode := fmt.Sprintf("%#o", st.Mode().Perm())
		return Check{
			Name:    "database",
			Status:  StatusFail,
			Code:    "permissions_too_open",
			Summary: fmt.Sprintf("acasa.db is readable by others (%s); expected 0600", mode),
			Details: map[string]string{"path": dbPath, "mode": mode},
		}
	}
	ok, err := hasSQLiteHeader(dbPath)
	if err != nil {
		if isPermErr(err) {
			return Check{
				Name:    "database",
				Status:  StatusUnknown,
				Code:    "permission_denied",
				Summary: "not enough rights to read acasa.db",
				Details: map[string]string{"path": dbPath},
			}
		}
		return Check{
			Name:    "database",
			Status:  StatusFail,
			Code:    "database_corrupt",
			Summary: "acasa.db could not be read",
			Details: map[string]string{"path": dbPath},
		}
	}
	if !ok {
		return Check{
			Name:    "database",
			Status:  StatusFail,
			Code:    "database_corrupt",
			Summary: "acasa.db does not start with a valid SQLite header",
			Details: map[string]string{"path": dbPath},
		}
	}

	// metrics.db lives beside acasa.db and is replaceable, so damage warns,
	// while permission errors must report unknown rather than ok.
	metricsPath := filepath.Join(filepath.Dir(dbPath), "metrics.db")
	if _, err := os.Stat(metricsPath); err == nil {
		mOK, mErr := hasSQLiteHeader(metricsPath)
		if mErr != nil && isPermErr(mErr) {
			return Check{
				Name:    "database",
				Status:  StatusUnknown,
				Code:    "permission_denied",
				Summary: "not enough rights to read metrics.db",
				Details: map[string]string{"path": metricsPath},
			}
		}
		if mErr == nil && !mOK {
			return Check{
				Name:    "database",
				Status:  StatusWarn,
				Code:    "metrics_corrupt",
				Summary: "acasa.db is intact, but metrics.db looks damaged (acasad will recreate it)",
				Details: map[string]string{"path": metricsPath},
			}
		}
	} else if isPermErr(err) {
		return Check{
			Name:    "database",
			Status:  StatusUnknown,
			Code:    "permission_denied",
			Summary: "not enough rights to inspect metrics.db",
			Details: map[string]string{"path": metricsPath},
		}
	}

	return Check{
		Name:    "database",
		Status:  StatusOK,
		Code:    "ok",
		Summary: "acasa.db is present, private and readable",
		Details: map[string]string{"size_bytes": strconv.FormatInt(st.Size(), 10)},
	}
}

func hasSQLiteHeader(path string) (bool, error) {
	f, err := os.Open(path) //nolint:gosec // checks fixed acasa database path
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, len(sqliteHeader))
	if _, err := io.ReadFull(f, buf); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return false, nil
		}
		return false, err
	}
	return string(buf) == sqliteHeader, nil
}

func checkNetwork(ctx context.Context, cfg Config) Check {
	status, err := cfg.Network(ctx)
	if err != nil {
		return Check{
			Name:    "network",
			Status:  StatusUnknown,
			Code:    "network_unreadable",
			Summary: "could not inspect host networking",
		}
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
	}
	if status.MDNSHostname != "" {
		details["mdns_hostname"] = status.MDNSHostname
	}

	if upWithAddr == 0 {
		return Check{
			Name:    "network",
			Status:  StatusFail,
			Code:    "no_link",
			Summary: "no active network interface with an IP address",
			Details: details,
		}
	}
	if len(status.Gateways) == 0 {
		return Check{
			Name:    "network",
			Status:  StatusWarn,
			Code:    "no_gateway",
			Summary: "network interface is up, but no default gateway is configured",
			Details: details,
		}
	}
	if len(status.DNS) == 0 {
		return Check{
			Name:    "network",
			Status:  StatusWarn,
			Code:    "no_dns",
			Summary: "network interface is up, but no DNS server is configured",
			Details: details,
		}
	}
	return Check{
		Name:    "network",
		Status:  StatusOK,
		Code:    "ok",
		Summary: "network, default gateway and DNS are configured",
		Details: details,
	}
}

func checkSystem(cfg Config, now time.Time) Check {
	if now.Year() < minValidYear {
		return Check{
			Name:    "system",
			Status:  StatusWarn,
			Code:    "clock_skew",
			Summary: fmt.Sprintf("system clock is set to %d; TLS and metrics history may fail", now.Year()),
			Details: map[string]string{"year": strconv.Itoa(now.Year())},
		}
	}
	avail, total, err := readMemAvailable(filepath.Join(cfg.ProcDir, "meminfo"))
	if err != nil && isPermErr(err) {
		return Check{
			Name:    "system",
			Status:  StatusUnknown,
			Code:    "permission_denied",
			Summary: "not enough rights to read memory usage",
		}
	}
	details := map[string]string{}
	if err == nil {
		details["memory_available_bytes"] = strconv.FormatUint(avail, 10)
		details["memory_total_bytes"] = strconv.FormatUint(total, 10)
		if avail < lowMemoryBytes {
			return Check{
				Name:    "system",
				Status:  StatusWarn,
				Code:    "memory_low",
				Summary: "available memory is below 128 MiB",
				Details: details,
			}
		}
	}
	return Check{
		Name:    "system",
		Status:  StatusOK,
		Code:    "ok",
		Summary: "system clock and memory look healthy",
		Details: details,
	}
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
			total = v * 1024
			gotTotal = true
		case "MemAvailable:":
			avail = v * 1024
			gotAvail = true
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
		// mountinfo format: id parent major:minor root mountpoint mountopts [optional...] - fstype source superopts
		if len(fields) < 10 {
			continue
		}
		mp := unescapeMountPath(fields[4])
		if !pathWithin(resolved, mp) {
			continue
		}
		// Prefer the longest mount point, and the last (topmost) entry on overmounts.
		if len(mp) < bestLen {
			continue
		}
		bestLen = len(mp)
		mountPoint = mp
		opts := strings.Split(fields[5], ",")
		if sep := slices.Index(fields[6:], "-"); sep >= 0 {
			superIdx := 6 + sep + 3
			if superIdx < len(fields) {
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
		_, err := os.Stat(p)
		if err == nil {
			return p, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", err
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
	return DiskSpace{
		FreeBytes:  st.Bavail * bsize,
		TotalBytes: st.Blocks * bsize,
	}, nil
}

func isPermErr(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM)
}

func readBounded(path string) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // reads fixed host diagnostic paths
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, maxReadBytes))
}
