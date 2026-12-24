// Package backup manages encrypted restic backups, recovery keys, JSON output
// parsing, and automated monthly test restores.
// docs/architecture/backups.md and docs/design/2026-12-24-backups.md explain
// the rules.
package backup

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math/big"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// TargetKind identifies where an encrypted restic repository lives.
type TargetKind string

const (
	// TargetLocal stores the encrypted restic repository on a local disk path.
	TargetLocal TargetKind = "local"
	// TargetSFTP stores the encrypted restic repository on an SFTP server.
	TargetSFTP TargetKind = "sftp"
	// TargetS3 stores the encrypted restic repository in an S3-compatible bucket.
	TargetS3 TargetKind = "s3"
	// TargetAcasa stores the encrypted restic repository on another acasa server over SFTP.
	TargetAcasa TargetKind = "acasa"
)

// Sentinel errors returned by package backup.
var (
	ErrRecoveryKeyNotConfirmed = errors.New("recovery key must be confirmed as saved before running backups")
	ErrInvalidRecoveryKey      = errors.New("invalid recovery key format")
	ErrInvalidTarget           = errors.New("invalid backup target configuration")
	ErrBackupBusy              = errors.New("another backup or restore operation is already in progress")
	ErrNoSnapshots             = errors.New("no backup snapshots available to restore")
	ErrTestRestoreFailed       = errors.New("monthly test restore verification failed")
)

var (
	recoveryKeyRe = regexp.MustCompile(`^([0-9A-F]{4}-){15}[0-9A-F]{4}$`)
	snapshotIDRe  = regexp.MustCompile(`^[0-9a-f]{8,64}$`)
	sftpUserRe    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9._-]{0,31}$`)
	dnsLabelRe    = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	sftpPathRe    = regexp.MustCompile(`^[A-Za-z0-9/_.-]{1,512}$`)
	tagRe         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

	blockedIPPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("255.255.255.255/32"),
		netip.MustParsePrefix("::/96"),
		netip.MustParsePrefix("::ffff:0:0:0/96"),
		netip.MustParsePrefix("64:ff9b::/96"),
		netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("2001::/32"),
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("2002::/16"),
	}

	sensitiveLocalRoots = []string{"/etc", "/usr", "/proc", "/sys", "/dev", "/boot", "/root"}
)

// ResticEnv holds secret environment variables passed to a restic child process.
// It redacts itself in fmt and slog output so credentials can never leak to logs.
type ResticEnv struct {
	vars []string
}

// Vars returns a defensive copy of the KEY=VALUE slice for os/exec.Cmd.Env.
func (e ResticEnv) Vars() []string { return slices.Clone(e.vars) }

// String redacts secret environment variables.
func (ResticEnv) String() string { return "[REDACTED_RESTIC_ENV]" }

// GoString redacts secret environment variables.
func (ResticEnv) GoString() string { return "[REDACTED_RESTIC_ENV]" }

// LogValue redacts secret environment variables in slog output.
func (ResticEnv) LogValue() slog.Value { return slog.StringValue("[REDACTED_RESTIC_ENV]") }

// GenerateRecoveryKey produces a 256-bit cryptographically random recovery key
// formatted as 16 dash-separated 4-hex-char groups for clear human transcription.
func GenerateRecoveryKey() string {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		panic("crypto/rand.Read failed: " + err.Error())
	}
	hexStr := strings.ToUpper(hex.EncodeToString(raw))
	groups := make([]string, 16)
	for i := range 16 {
		groups[i] = hexStr[i*4 : (i+1)*4]
	}
	return strings.Join(groups, "-")
}

// ValidateRecoveryKey checks that key matches the 256-bit formatted recovery key.
func ValidateRecoveryKey(key string) error {
	if !recoveryKeyRe.MatchString(strings.TrimSpace(strings.ToUpper(key))) {
		return ErrInvalidRecoveryKey
	}
	return nil
}

// KeyFingerprint returns a short non-secret SHA-256 prefix for UI display
// without logging or echoing the recovery key itself.
func KeyFingerprint(key string) string {
	norm := strings.TrimSpace(strings.ToUpper(key))
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:8])
}

// TargetConfig configures a restic repository location and credentials.
// Secrets are passed to restic exclusively via ResticEnv, never CLI args.
type TargetConfig struct {
	Kind              TargetKind
	LocalPath         string // TargetLocal: absolute clean directory path
	SFTPHost          string // TargetSFTP / TargetAcasa
	SFTPUser          string
	SFTPPath          string
	S3Endpoint        string // TargetS3: https://host/bucket[/prefix]
	AWSAccessKeyID    string
	AWSSecretKey      string
	AllowPrivate      bool // opt-in for RFC1918/ULA LAN S3/SFTP targets
	AllowInsecureHTTP bool // opt-in for LAN-only plaintext HTTP S3 (requires AllowPrivate)
}

// String redacts credentials if TargetConfig is formatted for logging.
func (cfg TargetConfig) String() string {
	return fmt.Sprintf("TargetConfig{Kind:%s, AllowPrivate:%t}", cfg.Kind, cfg.AllowPrivate)
}

// GoString redacts credentials if TargetConfig is formatted with %#v.
func (cfg TargetConfig) GoString() string { return cfg.String() }

// RepositorySpec validates cfg and returns the restic repository locator string
// plus redacted secret environment variables (NEVER included in CLI args).
func (cfg TargetConfig) RepositorySpec(recoveryKey string) (repo string, env ResticEnv, err error) {
	if err := ValidateRecoveryKey(recoveryKey); err != nil {
		return "", ResticEnv{}, err
	}
	vars := []string{"RESTIC_PASSWORD=" + strings.TrimSpace(strings.ToUpper(recoveryKey))}

	switch cfg.Kind {
	case TargetLocal:
		if err := validateLocalRepoPath(cfg.LocalPath); err != nil {
			return "", ResticEnv{}, fmt.Errorf("%w: %w", ErrInvalidTarget, err)
		}
		return cfg.LocalPath, ResticEnv{vars: vars}, nil
	case TargetSFTP, TargetAcasa:
		if !sftpUserRe.MatchString(cfg.SFTPUser) {
			return "", ResticEnv{}, fmt.Errorf("%w: invalid SFTP username", ErrInvalidTarget)
		}
		if err := validateRemoteHost(cfg.SFTPHost, cfg.AllowPrivate); err != nil {
			return "", ResticEnv{}, fmt.Errorf("%w: invalid SFTP host: %w", ErrInvalidTarget, err)
		}
		if err := validateSFTPPath(cfg.SFTPPath); err != nil {
			return "", ResticEnv{}, fmt.Errorf("%w: invalid SFTP path: %w", ErrInvalidTarget, err)
		}
		return fmt.Sprintf("sftp:%s@%s:%s", cfg.SFTPUser, cfg.SFTPHost, cfg.SFTPPath), ResticEnv{vars: vars}, nil
	case TargetS3:
		u, err := url.Parse(strings.TrimSpace(cfg.S3Endpoint))
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
			return "", ResticEnv{}, fmt.Errorf("%w: invalid S3 endpoint URL", ErrInvalidTarget)
		}
		switch u.Scheme {
		case "https":
		case "http":
			if !cfg.AllowPrivate || !cfg.AllowInsecureHTTP {
				return "", ResticEnv{}, fmt.Errorf("%w: plaintext http S3 requires both AllowPrivate and AllowInsecureHTTP", ErrInvalidTarget)
			}
		default:
			return "", ResticEnv{}, fmt.Errorf("%w: unsupported S3 scheme %q", ErrInvalidTarget, u.Scheme)
		}
		if err := validateRemoteHost(u.Hostname(), cfg.AllowPrivate); err != nil {
			return "", ResticEnv{}, fmt.Errorf("%w: %w", ErrInvalidTarget, err)
		}
		if err := validateS3BucketPath(u.Path); err != nil {
			return "", ResticEnv{}, fmt.Errorf("%w: %w", ErrInvalidTarget, err)
		}
		ak := strings.TrimSpace(cfg.AWSAccessKeyID)
		sk := strings.TrimSpace(cfg.AWSSecretKey)
		if ak == "" || sk == "" || hasControlChar(ak) || hasControlChar(sk) {
			return "", ResticEnv{}, fmt.Errorf("%w: valid S3 credentials are required", ErrInvalidTarget)
		}
		vars = append(vars, "AWS_ACCESS_KEY_ID="+ak, "AWS_SECRET_ACCESS_KEY="+sk)
		return "s3:" + u.String(), ResticEnv{vars: vars}, nil
	default:
		return "", ResticEnv{}, fmt.Errorf("%w: unknown target kind %q", ErrInvalidTarget, cfg.Kind)
	}
}

func validateLocalRepoPath(p string) error {
	if p == "" || hasControlChar(p) || !filepath.IsAbs(p) || filepath.Clean(p) != p || p == "/" {
		return errors.New("invalid local path")
	}
	for _, forbidden := range sensitiveLocalRoots {
		if p == forbidden || strings.HasPrefix(p, forbidden+"/") {
			return fmt.Errorf("local repository cannot live under %s", forbidden)
		}
	}
	return nil
}

func validateSFTPPath(p string) error {
	if !sftpPathRe.MatchString(p) || strings.HasPrefix(p, "-") {
		return errors.New("path contains disallowed characters")
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == ".." {
			return errors.New("path traversal is not allowed")
		}
	}
	return nil
}

func validateS3BucketPath(p string) error {
	trimmed := strings.Trim(p, "/")
	if trimmed == "" || hasControlChar(p) {
		return errors.New("S3 endpoint must include a bucket path")
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == ".." {
			return errors.New("S3 path traversal is not allowed")
		}
	}
	return nil
}

// validateRemoteHost validates an IP literal or DNS hostname against SSRF and
// CLI option injection (rejecting leading '-', non-canonical IPv4 encodings,
// IPv6 zones, loopback, link-local metadata, CGNAT, 0.0.0.0/8, NAT64, etc.).
// Note: external restic subprocesses perform their own DNS resolution; callers
// wiring a real runner should also enforce egress policy at the network layer.
func validateRemoteHost(host string, allowPrivate bool) error {
	host = strings.TrimSpace(host)
	if host == "" || len(host) > 253 || strings.HasPrefix(host, "-") || strings.HasPrefix(host, ".") || hasControlChar(host) {
		return errors.New("invalid host")
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return errors.New("IPv6 zone IDs are not allowed")
		}
		return checkTargetAddr(addr, allowPrivate)
	}
	lower := strings.TrimSuffix(strings.ToLower(host), ".")
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") ||
		lower == "localhost.localdomain" || lower == "ip6-localhost" ||
		lower == "metadata.google.internal" {
		return fmt.Errorf("blocked hostname %q", host)
	}
	labels := strings.Split(lower, ".")
	for _, lbl := range labels {
		if !dnsLabelRe.MatchString(lbl) {
			return fmt.Errorf("invalid DNS label %q", lbl)
		}
	}
	// Reject non-canonical IPv4 forms (decimal 2130706433, hex 0x7f000001, octal 0177.0.0.1, 127.1):
	// valid public/LAN DNS TLDs never start with a digit.
	last := labels[len(labels)-1]
	if last[0] >= '0' && last[0] <= '9' {
		return fmt.Errorf("non-canonical numeric host %q is not allowed", host)
	}
	return nil
}

func checkTargetAddr(addr netip.Addr, allowPrivate bool) error {
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsUnspecified() || addr.IsMulticast() {
		return fmt.Errorf("blocked target address %s", addr)
	}
	for _, pfx := range blockedIPPrefixes {
		if pfx.Contains(addr) {
			return fmt.Errorf("blocked target address %s", addr)
		}
	}
	if !allowPrivate && addr.IsPrivate() {
		return fmt.Errorf("private target %s requires explicit AllowPrivate opt-in", addr)
	}
	return nil
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// Command describes one restic CLI invocation with explicit args (no shell) and
// redacted secret environment variables.
type Command struct {
	Program string
	Args    []string
	Env     ResticEnv
}

// String formats Command without exposing secret environment variables.
func (c Command) String() string {
	return fmt.Sprintf("Command{Program:%q, Args:%q, Env:%s}", c.Program, c.Args, c.Env.String())
}

// Runner executes restic commands. Tests supply a fake runner so no host disk
// or restic binary is run on the developer PC.
type Runner interface {
	Run(ctx context.Context, cmd Command) ([]byte, error)
}

// Summary is parsed from the `summary` JSON line of `restic backup --json`.
type Summary struct {
	FilesNew            uint64  `json:"files_new"`
	FilesChanged        uint64  `json:"files_changed"`
	FilesUnmodified     uint64  `json:"files_unmodified"`
	TotalFilesProcessed uint64  `json:"total_files_processed"`
	DataAdded           uint64  `json:"data_added"`
	TotalBytesProcessed uint64  `json:"total_bytes_processed"`
	TotalDuration       float64 `json:"total_duration"`
	SnapshotID          string  `json:"snapshot_id"`
}

// Snapshot is one entry from `restic snapshots --json`.
type Snapshot struct {
	ID       string    `json:"id"`
	ShortID  string    `json:"short_id"`
	Time     time.Time `json:"time"`
	Hostname string    `json:"hostname"`
	Paths    []string  `json:"paths"`
	Tags     []string  `json:"tags,omitempty"`
}

// CheckSummary is parsed from the `summary` JSON line of `restic check --json`.
type CheckSummary struct {
	NumErrors     int  `json:"num_errors"`
	BrokenPacks   int  `json:"broken_packs"`
	SuggestRepair bool `json:"suggest_repair_index"`
	SuggestPrune  bool `json:"suggest_prune"`
}

// RestoreSummary is parsed from the `summary` JSON line of `restic restore --json`.
type RestoreSummary struct {
	TotalFiles    uint64 `json:"total_files"`
	FilesRestored uint64 `json:"files_restored"`
	TotalBytes    uint64 `json:"total_bytes"`
	BytesRestored uint64 `json:"bytes_restored"`
}

// ParseBackupSummary extracts and validates the summary event from `restic backup --json`.
func ParseBackupSummary(raw []byte) (Summary, error) {
	var (
		found   bool
		summary Summary
	)
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var env struct {
			MessageType string `json:"message_type"`
		}
		if err := json.Unmarshal(line, &env); err != nil {
			continue
		}
		if env.MessageType == "summary" {
			if err := json.Unmarshal(line, &summary); err != nil {
				return Summary{}, fmt.Errorf("parse restic backup summary: %w", err)
			}
			found = true
		}
	}
	if err := sc.Err(); err != nil {
		return Summary{}, fmt.Errorf("scan restic backup output: %w", err)
	}
	if !found || !snapshotIDRe.MatchString(summary.SnapshotID) {
		return Summary{}, errors.New("restic backup output contained no valid summary")
	}
	return summary, nil
}

// ParseSnapshots parses the JSON array from `restic snapshots --json`.
func ParseSnapshots(raw []byte) ([]Snapshot, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return []Snapshot{}, nil
	}
	var out []Snapshot
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil, fmt.Errorf("parse restic snapshots: %w", err)
	}
	slices.SortFunc(out, func(a, b Snapshot) int {
		if a.Time.Equal(b.Time) {
			return strings.Compare(a.ID, b.ID)
		}
		if a.Time.After(b.Time) {
			return -1
		}
		return 1
	})
	return out, nil
}

// ParseCheckSummary extracts the summary event from `restic check --json`.
func ParseCheckSummary(raw []byte) (CheckSummary, error) {
	var (
		found   bool
		summary CheckSummary
	)
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var env struct {
			MessageType string `json:"message_type"`
		}
		if err := json.Unmarshal(line, &env); err != nil {
			continue
		}
		if env.MessageType == "summary" {
			if err := json.Unmarshal(line, &summary); err != nil {
				return CheckSummary{}, fmt.Errorf("parse restic check summary: %w", err)
			}
			found = true
		}
	}
	if err := sc.Err(); err != nil {
		return CheckSummary{}, fmt.Errorf("scan restic check output: %w", err)
	}
	if !found {
		return CheckSummary{}, errors.New("restic check output contained no summary")
	}
	return summary, nil
}

// ParseRestoreSummary extracts the summary event from `restic restore --json`.
func ParseRestoreSummary(raw []byte) (RestoreSummary, error) {
	var (
		found   bool
		summary RestoreSummary
	)
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var env struct {
			MessageType string `json:"message_type"`
		}
		if err := json.Unmarshal(line, &env); err != nil {
			continue
		}
		if env.MessageType == "summary" {
			if err := json.Unmarshal(line, &summary); err != nil {
				return RestoreSummary{}, fmt.Errorf("parse restic restore summary: %w", err)
			}
			found = true
		}
	}
	if err := sc.Err(); err != nil {
		return RestoreSummary{}, fmt.Errorf("scan restic restore output: %w", err)
	}
	if !found {
		return RestoreSummary{}, errors.New("restic restore output contained no summary")
	}
	return summary, nil
}

// Status records durable proof of whether backups exist AND have been verified
// by a test restore ("A backup that was never restored does not count as working").
type Status struct {
	RecoveryKeyConfirmed bool       `json:"recovery_key_confirmed"`
	KeyFingerprint       string     `json:"key_fingerprint,omitempty"`
	LastBackupAt         *time.Time `json:"last_backup_at,omitempty"`
	LastSnapshotID       string     `json:"last_snapshot_id,omitempty"`
	LastTestRestoreAt    *time.Time `json:"last_test_restore_at,omitempty"`
	LastTestRestoreOK    bool       `json:"last_test_restore_ok"`
	VerifiedWorking      bool       `json:"verified_working"`
}

func (s Status) clone() Status {
	if s.LastBackupAt != nil {
		t := *s.LastBackupAt
		s.LastBackupAt = &t
	}
	if s.LastTestRestoreAt != nil {
		t := *s.LastTestRestoreAt
		s.LastTestRestoreAt = &t
	}
	return s
}

// Manager coordinates encrypted restic backups and automated monthly test restores.
type Manager struct {
	runner          Runner
	target          TargetConfig
	recoveryKey     string
	recoveryKeyHash [32]byte
	statusPath      string
	restoreBaseDir  string // staging directory on data disk (never hardcodes /tmp when set)
	now             func() time.Time
	onAlert         func(code, detail string)

	opMu     sync.Mutex   // serializes long-running restic operations
	statusMu sync.RWMutex // guards status reads/writes independently from opMu
	status   Status
}

// String redacts Manager secrets.
func (m *Manager) String() string {
	return fmt.Sprintf("backup.Manager{Target:%s}", m.target.String())
}

// NewManager creates a backup Manager. Recovery key confirmation must be
// recorded via ConfirmRecoveryKey before RunBackup will run. If an existing
// status file belongs to a different recovery key, confirmation and
// verification flags are reset.
func NewManager(runner Runner, target TargetConfig, recoveryKey, statusPath string, onAlert func(code, detail string)) (*Manager, error) {
	if runner == nil {
		return nil, errors.New("backup runner is required")
	}
	if _, _, err := target.RepositorySpec(recoveryKey); err != nil {
		return nil, err
	}
	normKey := strings.TrimSpace(strings.ToUpper(recoveryKey))
	fp := KeyFingerprint(normKey)
	m := &Manager{
		runner:          runner,
		target:          target,
		recoveryKey:     normKey,
		recoveryKeyHash: sha256.Sum256([]byte(normKey)),
		statusPath:      statusPath,
		now:             time.Now,
		onAlert:         onAlert,
		status: Status{
			KeyFingerprint: fp,
		},
	}
	if statusPath != "" {
		saved, err := ReadStatusFile(statusPath)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("load backup status: %w", err)
		}
		if err == nil {
			if saved.KeyFingerprint == fp {
				m.status = saved
			} else {
				// Recovery key rotated: require fresh confirmation and test restore.
				m.status = Status{KeyFingerprint: fp}
			}
		}
	}
	return m, nil
}

// SetRestoreStagingDir configures the parent directory (e.g. on the data volume)
// used for isolated monthly test restores instead of os.TempDir().
func (m *Manager) SetRestoreStagingDir(dir string) error {
	if dir == "" || hasControlChar(dir) || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" {
		return errors.New("invalid restore staging directory")
	}
	m.statusMu.Lock()
	m.restoreBaseDir = dir
	m.statusMu.Unlock()
	return nil
}

// ConfirmRecoveryKey verifies the user saved the recovery key using a full
// 256-bit constant-time digest comparison and persists the confirmation before
// updating in-memory state.
func (m *Manager) ConfirmRecoveryKey(userProvidedKey string) error {
	if err := ValidateRecoveryKey(userProvidedKey); err != nil {
		return err
	}
	norm := strings.TrimSpace(strings.ToUpper(userProvidedKey))
	gotHash := sha256.Sum256([]byte(norm))
	if subtle.ConstantTimeCompare(m.recoveryKeyHash[:], gotHash[:]) != 1 {
		return ErrInvalidRecoveryKey
	}

	m.statusMu.Lock()
	defer m.statusMu.Unlock()
	next := m.status.clone()
	next.RecoveryKeyConfirmed = true
	next.KeyFingerprint = KeyFingerprint(norm)
	if err := m.saveStatusLocked(next); err != nil {
		return err
	}
	m.status = next
	return nil
}

// Status returns a deep copy of the current backup and test-restore status
// without blocking on long-running backup/restore operations.
func (m *Manager) Status() Status {
	m.statusMu.RLock()
	defer m.statusMu.RUnlock()
	return m.status.clone()
}

// RunBackup creates an encrypted backup of paths after checking that the
// recovery key was confirmed. Rejects invalid paths and tags fail-closed.
func (m *Manager) RunBackup(ctx context.Context, paths []string, tags []string) (Summary, error) {
	if !m.opMu.TryLock() {
		return Summary{}, ErrBackupBusy
	}
	defer m.opMu.Unlock()

	if !m.Status().RecoveryKeyConfirmed {
		return Summary{}, ErrRecoveryKeyNotConfirmed
	}
	if len(paths) == 0 {
		return Summary{}, errors.New("at least one backup path is required")
	}
	cleanPaths := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == "" || p == "/" || hasControlChar(p) || !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return Summary{}, fmt.Errorf("invalid backup path %q", p)
		}
		cleanPaths = append(cleanPaths, p)
	}

	repo, env, err := m.target.RepositorySpec(m.recoveryKey)
	if err != nil {
		return Summary{}, err
	}
	args := []string{"-r", repo, "--json", "backup"}
	for _, tag := range tags {
		if !tagRe.MatchString(tag) {
			return Summary{}, fmt.Errorf("invalid backup tag %q", tag)
		}
		args = append(args, "--tag="+tag)
	}
	args = append(args, "--")
	args = append(args, cleanPaths...)

	out, err := m.runner.Run(ctx, Command{Program: "restic", Args: args, Env: env})
	if err != nil {
		return Summary{}, fmt.Errorf("restic backup failed: %w", m.scrubError(err))
	}
	summary, err := ParseBackupSummary(out)
	if err != nil {
		return Summary{}, err
	}

	now := m.now().UTC()
	m.statusMu.Lock()
	next := m.status.clone()
	next.LastBackupAt = &now
	next.LastSnapshotID = summary.SnapshotID
	saveErr := m.saveStatusLocked(next)
	if saveErr == nil {
		m.status = next
	}
	m.statusMu.Unlock()
	if saveErr != nil {
		return summary, saveErr
	}
	return summary, nil
}

// RunTestRestore performs the monthly verification: lists snapshots, selects
// includePath (or picks one random path from the latest snapshot when empty),
// restores into an isolated staging directory with --verify, confirms all
// expected files were restored and readable on disk, cleans up (making read-only
// dirs writable first), and fires an alert outside all locks if verification fails.
func (m *Manager) RunTestRestore(ctx context.Context, includePath string, verify func(restoreDir string) error) (RestoreSummary, error) {
	if !m.opMu.TryLock() {
		return RestoreSummary{}, ErrBackupBusy
	}
	defer m.opMu.Unlock()

	if includePath != "" && (hasControlChar(includePath) || !path.IsAbs(includePath) || path.Clean(includePath) != includePath || includePath == "/") {
		return RestoreSummary{}, fmt.Errorf("invalid include path %q", includePath)
	}

	repo, env, err := m.target.RepositorySpec(m.recoveryKey)
	if err != nil {
		return RestoreSummary{}, err
	}

	snapOut, err := m.runner.Run(ctx, Command{
		Program: "restic",
		Args:    []string{"-r", repo, "--json", "snapshots"},
		Env:     env,
	})
	if err != nil {
		m.recordTestRestoreFailure("list_snapshots_failed")
		return RestoreSummary{}, fmt.Errorf("%w: %w", ErrTestRestoreFailed, m.scrubError(err))
	}
	snaps, err := ParseSnapshots(snapOut)
	if err != nil {
		m.recordTestRestoreFailure("parse_snapshots_failed")
		return RestoreSummary{}, fmt.Errorf("%w: %w", ErrTestRestoreFailed, err)
	}
	if len(snaps) == 0 {
		m.recordTestRestoreFailure("no_snapshots")
		return RestoreSummary{}, ErrNoSnapshots
	}
	targetSnap := snaps[0]
	if !snapshotIDRe.MatchString(targetSnap.ID) {
		m.recordTestRestoreFailure("invalid_snapshot_id")
		return RestoreSummary{}, ErrTestRestoreFailed
	}

	// Pick one random path from the snapshot when includePath is not explicitly chosen.
	selectedInclude := includePath
	if selectedInclude == "" && len(targetSnap.Paths) > 0 {
		idx := secureRandIndex(len(targetSnap.Paths))
		cand := targetSnap.Paths[idx]
		if cand != "" && cand != "/" && !hasControlChar(cand) && path.IsAbs(cand) && path.Clean(cand) == cand {
			selectedInclude = cand
		}
	}

	m.statusMu.RLock()
	stagingParent := m.restoreBaseDir
	m.statusMu.RUnlock()
	if stagingParent != "" {
		if err := os.MkdirAll(stagingParent, 0o700); err != nil {
			return RestoreSummary{}, err
		}
	}

	restoreDir, err := os.MkdirTemp(stagingParent, "acasa-test-restore-*")
	if err != nil {
		return RestoreSummary{}, err
	}
	defer func() {
		if cerr := forceRemoveAll(restoreDir); cerr != nil {
			slog.Warn("failed to clean up test-restore staging dir", "error", cerr)
		}
	}()

	args := []string{"-r", repo, "--json", "restore", "--verify", "--target", restoreDir}
	if selectedInclude != "" {
		args = append(args, "--include="+selectedInclude)
	}
	args = append(args, "--", targetSnap.ID)

	restOut, err := m.runner.Run(ctx, Command{Program: "restic", Args: args, Env: env})
	if err != nil {
		m.recordTestRestoreFailure("restore_command_failed")
		return RestoreSummary{}, fmt.Errorf("%w: %w", ErrTestRestoreFailed, m.scrubError(err))
	}
	summary, err := ParseRestoreSummary(restOut)
	if err != nil {
		m.recordTestRestoreFailure("parse_restore_summary_failed")
		return RestoreSummary{}, fmt.Errorf("%w: %w", ErrTestRestoreFailed, err)
	}
	if summary.FilesRestored == 0 || (summary.TotalFiles > 0 && summary.FilesRestored < summary.TotalFiles) || (summary.TotalBytes > 0 && summary.BytesRestored < summary.TotalBytes) {
		m.recordTestRestoreFailure("incomplete_restore")
		return RestoreSummary{}, fmt.Errorf("%w: restored %d/%d files (%d/%d bytes)", ErrTestRestoreFailed, summary.FilesRestored, summary.TotalFiles, summary.BytesRestored, summary.TotalBytes)
	}
	if verify != nil {
		if err := verify(restoreDir); err != nil {
			m.recordTestRestoreFailure("verify_hook_failed")
			return RestoreSummary{}, fmt.Errorf("%w: %w", ErrTestRestoreFailed, err)
		}
	} else if err := verifyRestoredReadable(restoreDir); err != nil {
		m.recordTestRestoreFailure("verify_disk_failed")
		return RestoreSummary{}, fmt.Errorf("%w: %w", ErrTestRestoreFailed, err)
	}

	now := m.now().UTC()
	m.statusMu.Lock()
	next := m.status.clone()
	next.LastTestRestoreAt = &now
	next.LastTestRestoreOK = true
	next.VerifiedWorking = true
	saveErr := m.saveStatusLocked(next)
	if saveErr == nil {
		m.status = next
	}
	m.statusMu.Unlock()
	if saveErr != nil {
		return summary, saveErr
	}
	return summary, nil
}

func (m *Manager) recordTestRestoreFailure(reason string) {
	now := m.now().UTC()
	m.statusMu.Lock()
	next := m.status.clone()
	next.LastTestRestoreAt = &now
	next.LastTestRestoreOK = false
	next.VerifiedWorking = false
	// Always fail-safe in memory even if persisting the failure status hits an I/O error.
	m.status = next
	saveErr := m.saveStatusLocked(next)
	m.statusMu.Unlock()

	if saveErr != nil {
		slog.Error("failed to persist backup test-restore failure", "error", saveErr)
		reason += ":status_save_failed"
	}
	if m.onAlert != nil {
		m.onAlert("backup_test_restore_failed", reason)
	}
}

func (m *Manager) scrubError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	for _, secret := range []string{m.recoveryKey, m.target.AWSSecretKey, m.target.AWSAccessKeyID} {
		if secret != "" {
			msg = strings.ReplaceAll(msg, secret, "[REDACTED]")
		}
	}
	return errors.New(msg)
}

func (m *Manager) saveStatusLocked(st Status) (err error) {
	if m.statusPath == "" {
		return nil
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(m.statusPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".backup-status-*")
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
	if err = os.Rename(tmp, m.statusPath); err != nil { //nolint:forbidigo // atomically replacing acasa's own backup status file
		return err
	}
	d, err := os.Open(dir) //nolint:gosec // managed status directory
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// ReadStatusFile reads a persisted backup Status JSON file from path.
func ReadStatusFile(statusPath string) (Status, error) {
	data, err := os.ReadFile(statusPath) //nolint:gosec // managed backup status file path
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Status{}, fs.ErrNotExist
		}
		return Status{}, err
	}
	var st Status
	if err := json.Unmarshal(data, &st); err != nil {
		return Status{}, err
	}
	return st, nil
}

func verifyRestoredReadable(restoreDir string) error {
	foundFile := false
	err := filepath.WalkDir(restoreDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		f, oerr := os.Open(p) //nolint:gosec // walking our own temporary restore staging dir
		if oerr != nil {
			return oerr
		}
		_ = f.Close()
		foundFile = true
		return fs.SkipAll
	})
	if err != nil && !errors.Is(err, fs.SkipAll) {
		return err
	}
	if !foundFile {
		return errors.New("restore directory contained no readable regular files")
	}
	return nil
}

// forceRemoveAll makes any read-only directories inside dir writable before
// removing the tree so restored 0500 directories never leak decrypted data.
func forceRemoveAll(dir string) error {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700) //nolint:gosec // owner rwx needed on directory to unlink children during cleanup
		}
		return nil
	})
	return os.RemoveAll(dir)
}

func secureRandIndex(n int) int {
	if n <= 1 {
		return 0
	}
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		return 0
	}
	return int(v.Int64())
}
