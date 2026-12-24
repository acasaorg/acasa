package doctor

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

const (
	bundlePrefix  = "acasa-diag/"
	maxLogBytes   = 1 << 20 // 1 MiB per log file
	maxAuditFetch = 500
	maxAuditPages = 50
)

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

// WriteBundle collects diagnostics, redacts every section, and writes a .tar.gz
// archive to w. It never includes databases, credentials, or setup codes.
func WriteBundle(ctx context.Context, cfg Config, w io.Writer) (err error) {
	cfg = cfg.withDefaults()
	now := cfg.Now().UTC()

	gz := gzip.NewWriter(w)
	defer func() { err = joinErr(err, gz.Close()) }()
	tw := tar.NewWriter(gz)
	defer func() { err = joinErr(err, tw.Close()) }()

	var notes []string
	writeRaw := func(name string, safe []byte) error {
		hdr := &tar.Header{
			Name:    bundlePrefix + name,
			Mode:    0o644,
			Size:    int64(len(safe)),
			ModTime: now,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := tw.Write(safe)
		return err
	}
	writeJSON := func(name string, raw []byte) error {
		return writeRaw(name, redactJSON(raw, true))
	}
	writeText := func(name string, raw []byte) error {
		return writeRaw(name, RedactBytes(raw))
	}

	// 1. Doctor report.
	report := Run(ctx, cfg)
	if data, err := json.Marshal(report); err == nil {
		if err := writeJSON("doctor.json", data); err != nil {
			return err
		}
	}

	// 2. Host network status.
	if netStatus, err := cfg.Network(ctx); err == nil {
		if data, err := json.Marshal(netStatus); err == nil {
			if err := writeJSON("network.json", data); err != nil {
				return err
			}
		}
	} else {
		notes = append(notes, "network: "+err.Error())
	}

	// 3. Installation metadata (never credentials or setup.json).
	instPath := filepath.Join(cfg.DataDir, "installation.json")
	if raw, err := readBounded(instPath); err == nil {
		if err := writeJSON("installation.json", raw); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		notes = append(notes, "installation.json: "+err.Error())
	}

	// 4. Audit log (via hostd gRPC first, falling back to reading audit.jsonl directly).
	if auditBytes, note := collectAudit(ctx, cfg); len(auditBytes) > 0 {
		if err := writeRaw("audit.jsonl", redactJSONL(auditBytes)); err != nil {
			return err
		}
	} else if note != "" {
		notes = append(notes, note)
	}

	// 5. Optional caller-supplied log files (each bounded and redacted).
	for i, logPath := range cfg.LogFiles {
		raw, err := readTailBounded(logPath, maxLogBytes)
		if err != nil {
			notes = append(notes, fmt.Sprintf("log %s: %v", filepath.Base(logPath), err))
			continue
		}
		entryName := fmt.Sprintf("logs/%02d-%s", i+1, sanitizeFilename(filepath.Base(logPath)))
		if err := writeText(entryName, raw); err != nil {
			return err
		}
	}

	// 6. Summary metadata.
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
		return err
	}
	return writeJSON("summary.json", summaryJSON)
}

func collectAudit(ctx context.Context, cfg Config) ([]byte, string) {
	if data, err := fetchAuditFromHostd(ctx, cfg.HostSocket); err == nil {
		// hostd answered cleanly; an empty log on a fresh server is normal.
		return data, ""
	}
	auditPath := filepath.Join(cfg.DataDir, "hostd", "audit.jsonl")
	raw, err := readTailBounded(auditPath, maxLogBytes)
	if err != nil {
		return nil, "audit log unavailable: " + err.Error()
	}
	return raw, ""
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
		recent []*hostdv1.AuditEntry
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
		recent = append(recent, entries...)
		if len(recent) > maxAuditFetch {
			recent = recent[len(recent)-maxAuditFetch:]
		}
		nextAfter := entries[len(entries)-1].GetNumber()
		if nextAfter <= after {
			break
		}
		after = nextAfter
		if len(entries) < maxAuditFetch {
			break
		}
	}

	var out strings.Builder
	for _, e := range recent {
		line, err := json.Marshal(struct {
			Number    int64             `json:"number"`
			Time      time.Time         `json:"time"`
			Version   string            `json:"version"`
			StartedAs int64             `json:"started_as,omitempty"`
			Action    string            `json:"action"`
			Result    string            `json:"result"`
			ProvenBy  string            `json:"proven_by,omitempty"`
			Details   map[string]string `json:"details,omitempty"`
		}{
			Number:    e.GetNumber(),
			Time:      e.GetTime().AsTime().UTC(),
			Version:   e.GetVersion(),
			StartedAs: e.GetStartedAs(),
			Action:    e.GetAction(),
			Result:    e.GetResult(),
			ProvenBy:  e.GetProvenBy(),
			Details:   e.GetDetails(),
		})
		if err != nil {
			continue
		}
		out.Write(line)
		out.WriteByte('\n')
	}
	return []byte(out.String()), nil
}

// readTailBounded reads up to limit bytes from the end of path, dropping any
// partial leading line when truncated.
func readTailBounded(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // caller-specified diagnostic log path
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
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
	if i := strings.IndexByte(string(data), '\n'); i >= 0 && i+1 < len(data) {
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

func sanitizeFilename(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	s := strings.Trim(b.String(), ".")
	if s == "" {
		return "log.txt"
	}
	return s
}

func joinErr(a, b error) error {
	if a == nil {
		return b
	}
	return a
}
