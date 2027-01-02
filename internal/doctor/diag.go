package doctor

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/network"
)

const (
	bundlePrefix  = "acasa-diag/"
	maxAuditBytes = 1 << 20 // 1 MiB tail when reading audit.jsonl directly
	maxAuditKeep  = 500
	maxAuditFetch = 500
	maxAuditPages = 200
)

type diagInstallation struct {
	Version  string `json:"version,omitempty"`
	Finished *bool  `json:"finished,omitempty"`
}

// diagReport is an allow-listed doctor report for the diagnostic bundle. It
// omits free-form summaries, mount points, and filesystem paths.
type diagReport struct {
	CheckedAt time.Time   `json:"checked_at"`
	Status    string      `json:"status"`
	Version   string      `json:"version"`
	Checks    []diagCheck `json:"checks"`
}

type diagCheck struct {
	Name    string            `json:"name"`
	Status  string            `json:"status"`
	Code    string            `json:"code"`
	Details map[string]string `json:"details,omitempty"`
}

var allowedDoctorDetails = map[string]map[string]bool{
	"acasad":       {"version": true, "http_status": true, "reason": true},
	"hostd":        {"version": true, "setup_state": true, "acasad_version": true, "reason": true},
	"installation": {"installed_version": true, "items": true},
	"storage":      {"target": true, "readonly": true, "noexec": true, "free_bytes": true, "total_bytes": true, "free_percent": true, "mount_info_reason": true, "reason": true},
	"database":     {"mode": true, "reason": true},
	"network":      {"interfaces_up": true, "gateways": true, "dns_servers": true, "mdns_active": true, "reason": true},
	"system":       {"year": true, "clock_synchronized": true, "memory_available_bytes": true, "memory_total_bytes": true},
	"btrfs":        {"filesystems": true, "missing_devices": true, "readonly_mounts": true, "reason": true},
	"systemd":      {"systemd": true, "active_units": true, "failed_units": true, "inactive_units": true, "units": true, "reason": true},
	"backups":      {"good": true, "problem": true, "reason": true},
	"updates":      {"open_update": true, "step": true, "last_worked": true, "from": true, "to": true, "reason": true},
}

type bundleSummary struct {
	GeneratedAt   time.Time `json:"generated_at"`
	Version       string    `json:"version"`
	OS            string    `json:"os"`
	Arch          string    `json:"arch"`
	GoVersion     string    `json:"go_version"`
	KernelRelease string    `json:"kernel_release,omitempty"`
	OSRelease     string    `json:"os_release,omitempty"`
	Notes         []string  `json:"notes"`
}

// diagNetwork is an explicit allow-listed network summary that omits IPs, MACs,
// interface names, hostnames, search domains, gateways and DNS server addresses.
type diagNetwork struct {
	Interfaces []diagInterface `json:"interfaces"`
	HasGateway bool            `json:"has_gateway"`
	HasDNS     bool            `json:"has_dns"`
	MDNSActive bool            `json:"mdns_active"`
}

type diagInterface struct {
	Kind          string         `json:"kind"`
	State         string         `json:"state"`
	LinkUp        bool           `json:"link_up"`
	SpeedMbps     *int           `json:"speed_mbps,omitempty"`
	AddressCounts map[string]int `json:"address_counts"`
}

// diagAuditEntry keeps only non-identifying fields from hostd's audit log.
type diagAuditEntry struct {
	Action  string `json:"action"`
	Result  string `json:"result"`
	Version string `json:"version,omitempty"`
}

// WriteBundle collects diagnostics from an allow-listed set of fields, redacts
// every section as a second net, and writes a .tar.gz archive to w. It returns
// the list of archive entries written. Databases, credentials, setup codes and
// identifying network addresses are never included.
func WriteBundle(ctx context.Context, cfg Config, w io.Writer) (files []string, err error) {
	cfg = cfg.withDefaults()
	now := cfg.Now().UTC()

	gz := gzip.NewWriter(w)
	defer func() { err = joinErr(err, gz.Close()) }()
	tw := tar.NewWriter(gz)
	defer func() { err = joinErr(err, tw.Close()) }()

	var notes []string
	writeRaw := func(name string, safe []byte) error {
		full := bundlePrefix + name
		hdr := &tar.Header{
			Name:    full,
			Mode:    0o644,
			Size:    int64(len(safe)),
			ModTime: now,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := tw.Write(safe); err != nil {
			return err
		}
		files = append(files, full)
		return nil
	}
	writeJSON := func(name string, raw []byte) error {
		return writeRaw(name, redactJSON(raw, true))
	}

	// 1. Allow-listed doctor report (no summaries, mount points, or filesystem paths).
	report := summarizeReport(Run(ctx, cfg))
	if data, err := json.Marshal(report); err == nil {
		if err := writeJSON("doctor.json", data); err != nil {
			return files, err
		}
	}

	// 2. Allow-listed host network summary (no IPs, MACs, DNS, gateways or names).
	if netStatus, err := cfg.Network(ctx); err == nil {
		if data, err := json.Marshal(summarizeNetwork(netStatus)); err == nil {
			if err := writeJSON("network.json", data); err != nil {
				return files, err
			}
		}
	} else {
		notes = append(notes, "network: "+errReason(err))
	}

	// 3. Installation metadata (allow-listed fields only; never credentials or setup.json).
	instPath := filepath.Join(cfg.DataDir, "installation.json")
	if raw, err := readRegularBounded(instPath); err == nil {
		var inst diagInstallation
		if err := json.Unmarshal(raw, &inst); err != nil || (inst.Version != "" && !isValidVersion(inst.Version)) {
			notes = append(notes, "installation.json: unparseable")
		} else if data, err := json.Marshal(inst); err == nil {
			if err := writeJSON("installation.json", data); err != nil {
				return files, err
			}
		}
	} else if !os.IsNotExist(err) {
		notes = append(notes, "installation.json: "+errReason(err))
	}

	// 4. Recent audit log (only action, result and version).
	if auditBytes, note := collectAudit(ctx, cfg); len(auditBytes) > 0 {
		if err := writeRaw("audit.jsonl", redactJSONL(auditBytes)); err != nil {
			return files, err
		}
	} else if note != "" {
		notes = append(notes, note)
	}

	// 5. Summary metadata.
	if notes == nil {
		notes = []string{}
	}
	summary := bundleSummary{
		GeneratedAt:   now,
		Version:       brand.Version(),
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		GoVersion:     runtime.Version(),
		KernelRelease: readTrimmed(filepath.Join(cfg.ProcDir, "sys", "kernel", "osrelease")),
		OSRelease:     readOSPrettyName(filepath.Join(cfg.EtcDir, "os-release")),
		Notes:         notes,
	}
	summaryJSON, err := json.Marshal(summary)
	if err != nil {
		return files, err
	}
	if err := writeJSON("summary.json", summaryJSON); err != nil {
		return files, err
	}
	return files, nil
}

func summarizeNetwork(status network.Status) diagNetwork {
	out := diagNetwork{
		Interfaces: make([]diagInterface, 0, len(status.Interfaces)),
		HasGateway: len(status.Gateways) > 0,
		HasDNS:     len(status.DNS) > 0,
		MDNSActive: status.MDNSHostname != "",
	}
	for _, iface := range status.Interfaces {
		counts := map[string]int{}
		for _, p := range iface.IPv4 {
			counts[classifyAddr(p.Addr().Unmap())]++
		}
		for _, p := range iface.IPv6 {
			counts[classifyAddr(p.Addr().Unmap())]++
		}
		out.Interfaces = append(out.Interfaces, diagInterface{
			Kind:          iface.Kind,
			State:         iface.State,
			LinkUp:        iface.LinkUp,
			SpeedMbps:     iface.SpeedMbps,
			AddressCounts: counts,
		})
	}
	return out
}

func classifyAddr(addr netip.Addr) string {
	if !addr.IsValid() {
		return "other"
	}
	if addr.Is4() {
		switch {
		case addr.IsLoopback():
			return "ipv4_loopback"
		case addr.IsLinkLocalUnicast():
			return "ipv4_link_local"
		case addr.IsPrivate():
			return "ipv4_private"
		default:
			return "ipv4_public"
		}
	}
	switch {
	case addr.IsLoopback():
		return "ipv6_loopback"
	case addr.IsLinkLocalUnicast():
		return "ipv6_link_local"
	case addr.IsPrivate():
		return "ipv6_ula"
	default:
		return "ipv6_global"
	}
}

func collectAudit(ctx context.Context, cfg Config) ([]byte, string) {
	// Prefer tailing audit.jsonl directly when readable (root) so even logs with
	// >100,000 entries always yield the newest ones without scanning from 0.
	auditPath := filepath.Join(cfg.DataDir, "hostd", "audit.jsonl")
	if raw, err := readRegularTailBounded(auditPath, maxAuditBytes); err == nil {
		return filterAuditJSONL(raw), ""
	}
	data, err := fetchAuditFromHostd(ctx, cfg.HostSocket)
	if err != nil {
		return nil, "audit log unavailable: " + errReason(err)
	}
	return data, ""
}

func filterAuditJSONL(raw []byte) []byte {
	var entries []diagAuditEntry
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), maxAuditBytes)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var parsed diagAuditEntry
		if err := json.Unmarshal(line, &parsed); err != nil {
			continue
		}
		if parsed.Action == "" && parsed.Result == "" {
			continue
		}
		entries = append(entries, parsed)
		if len(entries) > maxAuditKeep {
			entries = entries[len(entries)-maxAuditKeep:]
		}
	}
	return encodeAuditEntries(entries)
}

func fetchAuditFromHostd(ctx context.Context, socket string) ([]byte, error) {
	if _, err := os.Stat(socket); err != nil {
		return nil, err
	}
	absSocket, err := filepath.Abs(socket)
	if err != nil {
		absSocket = socket
	}
	conn, err := grpc.NewClient("unix:"+absSocket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()

	client := hostdv1.NewHostServiceClient(conn)
	callCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	var (
		after  int64
		recent []diagAuditEntry
	)
	for range maxAuditPages {
		resp, err := client.ListAuditEntries(callCtx, &hostdv1.ListAuditEntriesRequest{
			After: after,
			Limit: maxAuditFetch,
		})
		if err != nil {
			return nil, err
		}
		entries := resp.GetEntries()
		if len(entries) == 0 {
			break
		}
		for _, e := range entries {
			recent = append(recent, diagAuditEntry{
				Action:  e.GetAction(),
				Result:  e.GetResult(),
				Version: e.GetVersion(),
			})
		}
		if len(recent) > maxAuditKeep {
			recent = recent[len(recent)-maxAuditKeep:]
		}
		nextAfter := entries[len(entries)-1].GetNumber()
		if nextAfter <= after || len(entries) < maxAuditFetch {
			break
		}
		after = nextAfter
	}
	return encodeAuditEntries(recent), nil
}

func encodeAuditEntries(entries []diagAuditEntry) []byte {
	var out bytes.Buffer
	for _, e := range entries {
		line, err := json.Marshal(e)
		if err != nil {
			continue
		}
		out.Write(line)
		out.WriteByte('\n')
	}
	return out.Bytes()
}

// readRegularTailBounded reads up to limit bytes from the end of a regular file,
// refusing symlinks and FIFOs, and drops any partial leading line when truncated.
func readRegularTailBounded(path string, limit int64) ([]byte, error) {
	f, info, err := openRegularNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if info.Size() <= limit {
		return io.ReadAll(io.LimitReader(f, limit))
	}
	if _, err := f.Seek(info.Size()-limit, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return nil, err
	}
	if i := bytes.IndexByte(data, '\n'); i >= 0 && i+1 < len(data) {
		data = data[i+1:]
	}
	return data, nil
}

func readTrimmed(path string) string {
	data, err := readBounded(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func readOSPrettyName(path string) string {
	data, err := readBounded(path)
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && k == "PRETTY_NAME" {
			return strings.Trim(v, `"'`)
		}
	}
	return ""
}

func joinErr(a, b error) error {
	if a == nil {
		return b
	}
	return a
}

// summarizeReport copies only check names, statuses, codes, and allow-listed
// non-path detail keys into the diagnostic bundle representation.
func summarizeReport(report Report) diagReport {
	out := diagReport{
		CheckedAt: report.CheckedAt,
		Status:    report.Status,
		Version:   report.Version,
		Checks:    make([]diagCheck, len(report.Checks)),
	}
	for i, c := range report.Checks {
		dc := diagCheck{
			Name:   c.Name,
			Status: c.Status,
			Code:   c.Code,
		}
		if allow := allowedDoctorDetails[c.Name]; allow != nil && len(c.Details) > 0 {
			for k, v := range c.Details {
				if !allow[k] {
					continue
				}
				if dc.Details == nil {
					dc.Details = make(map[string]string)
				}
				dc.Details[k] = v
			}
		}
		out.Checks[i] = dc
	}
	return out
}
