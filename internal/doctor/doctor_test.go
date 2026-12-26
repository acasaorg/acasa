package doctor

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/hostd"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/network"
	"github.com/acasaorg/acasa/internal/service"
)

func TestRunHealthyServer(t *testing.T) {
	t.Parallel()

	cfg := newHealthyFixture(t, true)
	report := Run(t.Context(), cfg)
	if report.Status != StatusOK {
		t.Fatalf("overall status = %q, want ok; checks = %+v", report.Status, report.Checks)
	}
	if len(report.Checks) != 10 {
		t.Fatalf("len(Checks) = %d, want 10", len(report.Checks))
	}
	for _, c := range report.Checks {
		if c.Status != StatusOK {
			t.Errorf("check %s = %s (%s): %s", c.Name, c.Status, c.Code, c.Summary)
		}
		if _, hasRawErr := c.Details["error"]; hasRawErr {
			t.Errorf("check %s must not expose raw error text in details: %+v", c.Name, c.Details)
		}
	}
	nc := findCheck(t, report, "network")
	if _, leaked := nc.Details["mdns_hostname"]; leaked {
		t.Errorf("doctor network check must not expose mdns_hostname: %+v", nc.Details)
	}
	if nc.Details["mdns_active"] != "true" {
		t.Errorf("mdns_active = %q, want true", nc.Details["mdns_active"])
	}
}

func TestRunFreshWaitingSetupReportsGreen(t *testing.T) {
	t.Parallel()

	// Freshly installed server waiting for first-time setup must report green.
	cfg := newHealthyFixture(t, false)
	report := Run(t.Context(), cfg)
	if report.Status != StatusOK {
		t.Fatalf("status = %q, want ok; checks = %+v", report.Status, report.Checks)
	}
	hc := findCheck(t, report, "hostd")
	if hc.Status != StatusOK || hc.Code != "setup_waiting" {
		t.Errorf("hostd check = %+v, want ok/setup_waiting", hc)
	}
}

func TestDetectAPIURL(t *testing.T) {
	t.Parallel()

	etc := t.TempDir()
	if got := detectAPIURL(etc); got != "http://127.0.0.1:80" {
		t.Fatalf("default URL = %q, want http://127.0.0.1:80", got)
	}
	writeFile(t, filepath.Join(etc, "systemd/system/acasad.socket"), "[Socket]\nListenStream=80\n", 0o644)
	if got := detectAPIURL(etc); got != "http://127.0.0.1:80" {
		t.Fatalf("socket URL = %q, want http://127.0.0.1:80", got)
	}
	writeFile(t, filepath.Join(etc, "systemd/system/acasad.socket.d/port.conf"),
		"[Socket]\nListenStream=\nListenStream=0.0.0.0:8443\n", 0o644)
	if got := detectAPIURL(etc); got != "http://127.0.0.1:8443" {
		t.Fatalf("drop-in URL = %q, want http://127.0.0.1:8443", got)
	}
}

func TestRunEachPartBrokenOnce(t *testing.T) {
	t.Parallel()

	t.Run("acasad unreachable still runs other checks without raw error text", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		cfg.APIURL = "http://127.0.0.1:1"
		report := Run(t.Context(), cfg)
		if report.Status != StatusFail {
			t.Fatalf("status = %q, want fail", report.Status)
		}
		c := findCheck(t, report, "acasad")
		if c.Status != StatusFail || c.Code != "unreachable" || c.Details["reason"] == "" {
			t.Errorf("acasad = %+v", c)
		}
		if _, hasRaw := c.Details["error"]; hasRaw {
			t.Errorf("acasad must not put raw error text in details: %+v", c.Details)
		}
		if hc := findCheck(t, report, "hostd"); hc.Status != StatusOK {
			t.Errorf("hostd should still pass when acasad is down: %+v", hc)
		}
	})

	t.Run("hostd missing socket", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		cfg.HostSocket = filepath.Join(t.TempDir(), "missing.sock")
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "hostd"); c.Status != StatusFail || c.Code != "unreachable" {
			t.Errorf("hostd = %+v", c)
		}
	})

	t.Run("hostd credentials damaged", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		badDir := t.TempDir()
		cfg.HostSocket = startTestHostd(t, badDir, brand.Version())
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "hostd"); c.Status != StatusFail || c.Code != "credentials_damaged" {
			t.Errorf("hostd = %+v", c)
		}
	})

	t.Run("version mismatch between acasad and hostd", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		hostDir := filepath.Join(cfg.DataDir, "hostd")
		cfg.HostSocket = startTestHostd(t, hostDir, "9.9.9-other")
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "hostd"); c.Status != StatusWarn || c.Code != "version_mismatch" {
			t.Errorf("hostd = %+v", c)
		}
	})

	t.Run("empty data folder is not reported ok", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		cfg.DataDir = t.TempDir()
		if err := os.Chmod(cfg.DataDir, 0o755); err != nil {
			t.Fatal(err)
		}
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "installation"); c.Status != StatusWarn || c.Code != "installation_incomplete" {
			t.Errorf("installation = %+v, want warn/installation_incomplete", c)
		}
	})

	t.Run("installation unfinished", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		writeFile(t, filepath.Join(cfg.DataDir, "installation.json"), `{"version":"1.0.0","finished":false}`, 0o644)
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "installation"); c.Status != StatusWarn || c.Code != "installation_unfinished" {
			t.Errorf("installation = %+v", c)
		}
	})

	t.Run("installation.json damaged", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		writeFile(t, filepath.Join(cfg.DataDir, "installation.json"), `{not-json`, 0o644)
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "installation"); c.Status != StatusFail || c.Code != "installation_damaged" {
			t.Errorf("installation = %+v", c)
		}
	})

	t.Run("core folder wrong mode", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		if err := os.Chmod(filepath.Join(cfg.DataDir, "core"), 0o755); err != nil {
			t.Fatal(err)
		}
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "installation"); c.Status != StatusFail || c.Code != "permissions_wrong" {
			t.Errorf("installation = %+v", c)
		}
	})

	t.Run("installation wrong owner", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		cfg.OwnerLookup = func(name string) (int, int, bool) {
			if name == "acasa" {
				return os.Getuid() + 1, os.Getgid(), true
			}
			return os.Getuid(), os.Getgid(), true
		}
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "installation"); c.Status != StatusFail || c.Code != "ownership_wrong" {
			t.Errorf("installation = %+v", c)
		}
	})

	t.Run("acasad invalid version with escape sequence is rejected", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"status":  "ok",
				"version": "\x1b[2Jfake maria@example.com 192.168.1.99",
			})
		}))
		t.Cleanup(srv.Close)

		cfg := newHealthyFixture(t, false)
		cfg.APIURL = srv.URL
		cfg.HTTPClient = srv.Client()
		report := Run(t.Context(), cfg)
		c := findCheck(t, report, "acasad")
		if c.Status != StatusFail || c.Code != "unhealthy" {
			t.Errorf("acasad = %+v, want fail/unhealthy", c)
		}
		rawReport, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		for _, leaked := range []string{"\x1b", "\\u001b", "maria@example.com", "192.168.1.99"} {
			if strings.Contains(string(rawReport), leaked) {
				t.Errorf("untrusted version string leaked %q into report: %s", leaked, rawReport)
			}
		}
		var buf bytes.Buffer
		if _, err := WriteBundle(t.Context(), cfg, &buf); err != nil {
			t.Fatalf("WriteBundle: %v", err)
		}
		for name, content := range readTarGz(t, buf.Bytes()) {
			for _, leaked := range []string{"\x1b", "\\u001b", "maria@example.com", "192.168.1.99"} {
				if strings.Contains(content, leaked) {
					t.Errorf("untrusted version string leaked %q into %s", leaked, name)
				}
			}
		}
	})

	t.Run("missing meminfo does not claim memory looks healthy", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		if err := os.Remove(filepath.Join(cfg.ProcDir, "meminfo")); err != nil {
			t.Fatal(err)
		}
		report := Run(t.Context(), cfg)
		c := findCheck(t, report, "system")
		if strings.Contains(c.Summary, "memory looks healthy") {
			t.Errorf("system summary should not claim memory looks healthy when meminfo is missing: %+v", c)
		}
		if _, ok := c.Details["memory_available_bytes"]; ok {
			t.Errorf("memory_available_bytes should be omitted when meminfo is missing: %+v", c.Details)
		}
	})

	t.Run("acasad redirect is refused", func(t *testing.T) {
		t.Parallel()
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "version": brand.Version()})
		}))
		t.Cleanup(target.Close)
		redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/api/v1/health", http.StatusFound)
		}))
		t.Cleanup(redirector.Close)

		cfg := newHealthyFixture(t, false)
		cfg.APIURL = redirector.URL
		cfg.HTTPClient = redirector.Client()
		report := Run(t.Context(), cfg)
		c := findCheck(t, report, "acasad")
		if c.Status != StatusFail || c.Code != "unhealthy" || c.Details["http_status"] != "302" {
			t.Errorf("acasad = %+v, want fail/unhealthy with http_status=302", c)
		}
	})

	t.Run("missing releases/current symlink", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		if err := os.Remove(filepath.Join(cfg.DataDir, "releases/current")); err != nil {
			t.Fatal(err)
		}
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "installation"); c.Status != StatusFail || c.Code != "installation_incomplete" {
			t.Errorf("installation = %+v, want fail/installation_incomplete", c)
		}
	})

	t.Run("unfinished installation missing releases/current warns", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		writeFile(t, filepath.Join(cfg.DataDir, "installation.json"), `{"version":"1.0.0","finished":false}`, 0o644)
		if err := os.Remove(filepath.Join(cfg.DataDir, "releases/current")); err != nil {
			t.Fatal(err)
		}
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "installation"); c.Status != StatusWarn || c.Code != "installation_incomplete" {
			t.Errorf("installation = %+v, want warn/installation_incomplete", c)
		}
	})

	t.Run("ProtectSystem=strict read-only DataDir with rw core is healthy", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		coreDir := filepath.Join(cfg.DataDir, "core")
		writeFile(t, filepath.Join(cfg.ProcDir, "self/mountinfo"),
			"22 1 8:1 / "+cfg.DataDir+" ro,relatime - ext4 /dev/sda1 rw\n"+
				"23 22 8:1 /core "+coreDir+" rw,relatime - ext4 /dev/sda1 rw\n", 0o600)
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "storage"); c.Status != StatusOK {
			t.Errorf("storage should be ok when core is rw under ProtectSystem=strict: %+v", c)
		}
	})

	t.Run("storage overmount read-only on core wins over shadowed rw mount", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		coreDir := filepath.Join(cfg.DataDir, "core")
		writeFile(t, filepath.Join(cfg.ProcDir, "self/mountinfo"),
			"22 1 8:1 / "+coreDir+" rw,relatime - ext4 /dev/sda1 rw\n"+
				"23 22 8:2 / "+coreDir+" ro,relatime - ext4 /dev/sdb1 ro\n", 0o600)
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "storage"); c.Status != StatusFail || c.Code != "mount_readonly" {
			t.Errorf("storage = %+v", c)
		}
	})

	t.Run("storage mounted noexec on DataDir fails", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		writeFile(t, filepath.Join(cfg.ProcDir, "self/mountinfo"),
			"22 1 8:1 / "+cfg.DataDir+" rw,noexec,relatime - ext4 /dev/sda1 rw\n", 0o600)
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "storage"); c.Status != StatusFail || c.Code != "mount_noexec" {
			t.Errorf("storage = %+v", c)
		}
	})

	t.Run("large 20 TB disk with 819 GB free is not a false alarm", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		cfg.Statfs = func(string) (DiskSpace, error) {
			return DiskSpace{FreeBytes: 819 << 30, TotalBytes: 20 << 40}, nil
		}
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "storage"); c.Status != StatusOK {
			t.Errorf("20 TB disk with 819 GB free should be ok, got %+v", c)
		}
	})

	t.Run("storage critically low disk space", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		cfg.Statfs = func(string) (DiskSpace, error) {
			return DiskSpace{FreeBytes: 500 << 20, TotalBytes: 10 << 30}, nil
		}
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "storage"); c.Status != StatusFail || c.Code != "disk_critical" {
			t.Errorf("storage = %+v", c)
		}
	})

	t.Run("storage low disk space warning", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		cfg.Statfs = func(string) (DiskSpace, error) {
			return DiskSpace{FreeBytes: 1500 << 20, TotalBytes: 20 << 30}, nil
		}
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "storage"); c.Status != StatusWarn || c.Code != "disk_low" {
			t.Errorf("storage = %+v", c)
		}
	})

	t.Run("database permissions too open", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		if err := os.Chmod(filepath.Join(cfg.DataDir, "core/acasa.db"), 0o644); err != nil {
			t.Fatal(err)
		}
		report := Run(t.Context(), cfg)
		c := findCheck(t, report, "database")
		if c.Status != StatusFail || c.Code != "permissions_too_open" || c.Details["mode"] == "" {
			t.Errorf("database = %+v", c)
		}
	})

	t.Run("database symlink is refused without following", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		dbPath := filepath.Join(cfg.DataDir, "core/acasa.db")
		target := filepath.Join(t.TempDir(), "real.db")
		writeFile(t, target, sqliteHeader+strings.Repeat("\x00", 84), 0o600)
		if err := os.Remove(dbPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, dbPath); err != nil {
			t.Fatal(err)
		}
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "database"); c.Status != StatusFail || c.Code != "database_not_regular" {
			t.Errorf("database symlink = %+v, want fail/database_not_regular", c)
		}
	})

	t.Run("database FIFO is refused without hanging", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		dbPath := filepath.Join(cfg.DataDir, "core/acasa.db")
		if err := os.Remove(dbPath); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(dbPath, 0o600); err != nil {
			t.Fatal(err)
		}
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "database"); c.Status != StatusFail || c.Code != "database_not_regular" {
			t.Errorf("database fifo = %+v, want fail/database_not_regular", c)
		}
	})

	t.Run("database corrupt header", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		writeFile(t, filepath.Join(cfg.DataDir, "core/acasa.db"), "not a sqlite file", 0o600)
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "database"); c.Status != StatusFail || c.Code != "database_corrupt" {
			t.Errorf("database = %+v", c)
		}
	})

	t.Run("metrics.db corrupt warns while acasa.db intact", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		writeFile(t, filepath.Join(cfg.DataDir, "core/metrics.db"), "corrupt", 0o600)
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "database"); c.Status != StatusWarn || c.Code != "metrics_corrupt" {
			t.Errorf("database = %+v", c)
		}
	})

	t.Run("network no active link", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		cfg.Network = func(context.Context) (network.Status, error) {
			return network.Status{Interfaces: []network.Interface{}, Gateways: []network.Gateway{}, DNS: []netip.Addr{}}, nil
		}
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "network"); c.Status != StatusFail || c.Code != "no_link" {
			t.Errorf("network = %+v", c)
		}
	})

	t.Run("network no gateway", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		cfg.Network = func(context.Context) (network.Status, error) {
			return network.Status{
				Interfaces: []network.Interface{{Name: "eth0", LinkUp: true, IPv4: []netip.Prefix{netip.MustParsePrefix("192.168.1.5/24")}}},
				DNS:        []netip.Addr{netip.MustParseAddr("1.1.1.1")},
			}, nil
		}
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "network"); c.Status != StatusWarn || c.Code != "no_gateway" {
			t.Errorf("network = %+v", c)
		}
	})

	t.Run("network no DNS", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		cfg.Network = func(context.Context) (network.Status, error) {
			return network.Status{
				Interfaces: []network.Interface{{Name: "eth0", LinkUp: true, IPv4: []netip.Prefix{netip.MustParsePrefix("192.168.1.5/24")}}},
				Gateways:   []network.Gateway{{Family: "ipv4", Address: netip.MustParseAddr("192.168.1.1"), Interface: "eth0"}},
			}, nil
		}
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "network"); c.Status != StatusWarn || c.Code != "no_dns" {
			t.Errorf("network = %+v", c)
		}
	})

	t.Run("system clock skew", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		cfg.Now = func() time.Time { return time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC) }
		report := Run(t.Context(), cfg)
		c := findCheck(t, report, "system")
		if c.Status != StatusWarn || c.Code != "clock_skew" || c.Details["year"] != "2020" {
			t.Errorf("system = %+v", c)
		}
	})

	t.Run("system low memory", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		writeFile(t, filepath.Join(cfg.ProcDir, "meminfo"), "MemTotal: 1048576 kB\nMemAvailable: 65536 kB\n", 0o600)
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "system"); c.Status != StatusWarn || c.Code != "memory_low" {
			t.Errorf("system = %+v", c)
		}
	})
}

func TestPermissionDeniedReportsUnknownNotOK(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root bypasses file permission checks")
	}

	cfg := newHealthyFixture(t, false)
	// Make core/ unreadable so database check hits EACCES.
	coreDir := filepath.Join(cfg.DataDir, "core")
	if err := os.Chmod(coreDir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(coreDir, 0o700) })

	// Make hostd socket non-connectable so hostd check hits EACCES.
	if err := os.Chmod(cfg.HostSocket, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cfg.HostSocket, 0o660) })

	// Make mountinfo and meminfo unreadable so storage and system checks report unknown, not ok.
	mountinfo := filepath.Join(cfg.ProcDir, "self/mountinfo")
	meminfo := filepath.Join(cfg.ProcDir, "meminfo")
	if err := os.Chmod(mountinfo, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(mountinfo, 0o600) })
	if err := os.Chmod(meminfo, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(meminfo, 0o600) })

	report := Run(t.Context(), cfg)
	for _, name := range []string{"database", "hostd", "storage", "system"} {
		if c := findCheck(t, report, name); c.Status != StatusUnknown || c.Code != "permission_denied" {
			t.Errorf("%s = %+v, want unknown/permission_denied", name, c)
		}
	}
}

func TestWriteBundleAllowListsNetworkAndAuditAndOmitsSecrets(t *testing.T) {
	t.Parallel()

	cfg := newHealthyFixture(t, true)
	writeFile(t, filepath.Join(cfg.DataDir, "installation.json"),
		`{"version":"1.0.0","finished":true,"owner":"Maria","email":"maria@example.com","lan_ip":"192.168.1.99"}`, 0o644)

	// Add rich identifying network fields that MUST NOT enter network.json or doctor.json.
	speed := 1000
	cfg.Network = func(context.Context) (network.Status, error) {
		return network.Status{
			Hostname:      "household-nas",
			MDNSHostname:  "household-nas.local",
			SearchDomains: []string{"home.arpa"},
			Interfaces: []network.Interface{
				{
					Name:      "enp3s0",
					Kind:      "ethernet",
					State:     "up",
					LinkUp:    true,
					SpeedMbps: &speed,
					MAC:       "aa:bb:cc:dd:ee:ff",
					IPv4:      []netip.Prefix{netip.MustParsePrefix("203.0.113.42/24"), netip.MustParsePrefix("192.168.1.50/24")},
					IPv6:      []netip.Prefix{netip.MustParsePrefix("2001:db8:abcd::1/64"), netip.MustParsePrefix("fe80::1/64")},
				},
			},
			Gateways: []network.Gateway{{Family: "ipv4", Address: netip.MustParseAddr("192.168.1.1"), Interface: "enp3s0"}},
			DNS:      []netip.Addr{netip.MustParseAddr("192.168.1.53")},
		}, nil
	}

	var buf bytes.Buffer
	written, err := WriteBundle(t.Context(), cfg, &buf)
	if err != nil {
		t.Fatalf("WriteBundle: %v", err)
	}
	if len(written) < 4 {
		t.Fatalf("written files = %v, want at least 4", written)
	}

	files := readTarGz(t, buf.Bytes())
	for _, want := range []string{
		"acasa-diag/summary.json",
		"acasa-diag/doctor.json",
		"acasa-diag/network.json",
		"acasa-diag/installation.json",
		"acasa-diag/audit.jsonl",
	} {
		if _, ok := files[want]; !ok {
			t.Errorf("missing expected file %s in bundle; got keys %v", want, mapKeys(files))
		}
	}

	for _, jf := range []string{"acasa-diag/summary.json", "acasa-diag/doctor.json", "acasa-diag/network.json", "acasa-diag/installation.json"} {
		if !json.Valid([]byte(files[jf])) {
			t.Errorf("%s is not valid JSON:\n%s", jf, files[jf])
		}
	}

	// Verify allow-listed network.json contains counts/kind/state/speed, never IPs, MACs, hostnames, DNS or gateways.
	var netOut diagNetwork
	if err := json.Unmarshal([]byte(files["acasa-diag/network.json"]), &netOut); err != nil {
		t.Fatalf("decode network.json: %v", err)
	}
	if !netOut.HasGateway || !netOut.HasDNS || !netOut.MDNSActive || len(netOut.Interfaces) != 1 {
		t.Errorf("unexpected network.json summary: %+v", netOut)
	}
	if got := netOut.Interfaces[0].AddressCounts; got["ipv4_public"] != 1 || got["ipv4_private"] != 1 || got["ipv6_global"] != 1 || got["ipv6_link_local"] != 1 {
		t.Errorf("unexpected address counts: %+v", got)
	}

	// Verify installation.json keeps only allow-listed fields (version, finished).
	var instOut map[string]any
	if err := json.Unmarshal([]byte(files["acasa-diag/installation.json"]), &instOut); err != nil {
		t.Fatalf("decode installation.json: %v", err)
	}
	for k := range instOut {
		if k != "version" && k != "finished" {
			t.Errorf("unexpected field %q in bundle installation.json: %v", k, instOut)
		}
	}
	if strings.Contains(files["acasa-diag/doctor.json"], cfg.DataDir) || strings.Contains(files["acasa-diag/doctor.json"], cfg.ConfigDir) {
		t.Errorf("non-standard paths leaked into doctor.json:\n%s", files["acasa-diag/doctor.json"])
	}

	// Verify household identifiers never appear anywhere in the bundle.
	forbidden := []string{
		"household-nas", "home.arpa", "aa:bb:cc:dd:ee:ff",
		"203.0.113.42", "192.168.1.50", "192.168.1.1", "192.168.1.53",
		"2001:db8:abcd::1", "fe80::1", "enp3s0",
		"Maria", "maria@example.com", "192.168.1.99",
	}
	for name, content := range files {
		for _, item := range forbidden {
			if strings.Contains(content, item) {
				t.Errorf("household identifier %q leaked into %s", item, name)
			}
		}
		if strings.Contains(name, "acasa.db") || strings.Contains(name, "metrics.db") ||
			strings.Contains(name, "admin-credentials") || strings.Contains(name, "setup.json") {
			t.Errorf("sensitive file %q must never appear in diagnostic bundle", name)
		}
	}

	// Verify audit.jsonl keeps only action, result, version (no account_id, plan_id, or exact timestamps).
	auditLines := strings.Split(strings.TrimSpace(files["acasa-diag/audit.jsonl"]), "\n")
	if len(auditLines) == 0 {
		t.Fatal("expected at least one audit line after ClaimServer")
	}
	var auditRow map[string]any
	if err := json.Unmarshal([]byte(auditLines[0]), &auditRow); err != nil {
		t.Fatalf("decode audit line: %v", err)
	}
	for k := range auditRow {
		if k != "action" && k != "result" && k != "version" {
			t.Errorf("unexpected field %q in bundle audit.jsonl: %v", k, auditRow)
		}
	}
}

func TestWriteBundleUnparseableInstallationJSON(t *testing.T) {
	t.Parallel()

	cfg := newHealthyFixture(t, false)
	writeFile(t, filepath.Join(cfg.DataDir, "installation.json"), `{not json maria@example.com`, 0o644)

	var buf bytes.Buffer
	if _, err := WriteBundle(t.Context(), cfg, &buf); err != nil {
		t.Fatalf("WriteBundle: %v", err)
	}
	files := readTarGz(t, buf.Bytes())
	if _, ok := files["acasa-diag/installation.json"]; ok {
		t.Errorf("unparseable installation.json must not be included in bundle")
	}
	for name, content := range files {
		if strings.Contains(content, "maria@example.com") {
			t.Errorf("planted string from unparseable installation.json leaked into %s", name)
		}
	}
	var summary bundleSummary
	if err := json.Unmarshal([]byte(files["acasa-diag/summary.json"]), &summary); err != nil {
		t.Fatalf("decode summary.json: %v", err)
	}
	foundNote := false
	for _, note := range summary.Notes {
		if strings.Contains(note, "installation.json: unparseable") {
			foundNote = true
		}
	}
	if !foundNote {
		t.Errorf("summary notes = %v, want installation.json: unparseable", summary.Notes)
	}

	// An invalid version string in installation.json must also be rejected as unparseable.
	writeFile(t, filepath.Join(cfg.DataDir, "installation.json"), `{"version":"maria@example.com","finished":true}`, 0o644)
	buf.Reset()
	if _, err := WriteBundle(t.Context(), cfg, &buf); err != nil {
		t.Fatalf("WriteBundle: %v", err)
	}
	files = readTarGz(t, buf.Bytes())
	if _, ok := files["acasa-diag/installation.json"]; ok {
		t.Errorf("installation.json with invalid version must not be included in bundle")
	}
	for name, content := range files {
		if strings.Contains(content, "maria@example.com") {
			t.Errorf("invalid version from installation.json leaked into %s", name)
		}
	}
}

func TestWriteBundleOmitsStoragePathsAndMountPoints(t *testing.T) {
	t.Parallel()

	cfg := newHealthyFixture(t, false)
	root := t.TempDir()
	realTarget := filepath.Join(root, "real-disk-popescu")
	mustMkdir(t, realTarget, 0o755)
	linkParent := filepath.Join(root, "link-parent")
	if err := os.Symlink(realTarget, linkParent); err != nil {
		t.Fatal(err)
	}
	cfg.DataDir = filepath.Join(linkParent, "familie-popescu", "acasa")
	cfg.DatabasePath = filepath.Join(cfg.DataDir, "core", "acasa.db")
	writeFile(t, filepath.Join(cfg.ProcDir, "self/mountinfo"),
		"22 1 8:1 / /media/ana/disk ro,noexec,relatime - ext4 /dev/sda1 ro\n"+
			"23 1 8:2 / "+realTarget+" ro,relatime - ext4 /dev/sdb1 ro\n", 0o600)

	var buf bytes.Buffer
	if _, err := WriteBundle(t.Context(), cfg, &buf); err != nil {
		t.Fatalf("WriteBundle: %v", err)
	}
	files := readTarGz(t, buf.Bytes())
	docJSON := files["acasa-diag/doctor.json"]
	for _, forbidden := range []string{
		"/media/ana/disk", "ana", "familie-popescu", "real-disk-popescu",
		cfg.DataDir, cfg.ConfigDir, "mount_point", "exec_mount_point", `"summary"`,
	} {
		if strings.Contains(docJSON, forbidden) {
			t.Errorf("forbidden value %q leaked into doctor.json:\n%s", forbidden, docJSON)
		}
	}

	var parsed diagReport
	if err := json.Unmarshal([]byte(docJSON), &parsed); err != nil {
		t.Fatalf("decode doctor.json: %v", err)
	}
	var storageCheck *diagCheck
	for i := range parsed.Checks {
		if parsed.Checks[i].Name == "storage" {
			storageCheck = &parsed.Checks[i]
			break
		}
	}
	if storageCheck == nil {
		t.Fatalf("storage check missing from doctor.json: %+v", parsed)
	}
	if storageCheck.Details["target"] == "" {
		t.Errorf("storage check should keep target label: %+v", storageCheck)
	}
	if storageCheck.Details["readonly"] != "true" {
		t.Errorf("storage check should record readonly=true: %+v", storageCheck)
	}
}

func TestRedactScrubsSecretsAndPreservesJSON(t *testing.T) {
	t.Parallel()

	secretPass := "Pass-" + rand.Text()
	secretBearer := "Tok-" + rand.Text()
	secretAcasaTok := "acasa_" + rand.Text() + rand.Text()
	secretCookie := "Sess-" + rand.Text()
	secretQuery := "Magic-" + rand.Text()
	secretURLTok := "UrlTok-" + rand.Text()
	secretArgon := "$argon2id$v=19$m=65536,t=3,p=4$c2FsdHlzYWx0eXNhbHQ$" + rand.Text()
	secretSetupUpper := strings.Join([]string{"K7QF", "2MXP", "9TRD"}, "-")
	secretSetupLower := strings.ToLower(secretSetupUpper)
	secretTSKey := strings.Join([]string{"tskey", "auth", rand.Text()}, "-")
	secretJWT := strings.Join([]string{"eyJ" + "hbGciOiJIUzI1NiJ9", "eyJ" + "zdWIiOiJhZG1pbiJ9", rand.Text()}, ".")
	secretPEMBody := "MIIE" + rand.Text()

	sample := strings.Join([]string{
		"password=" + secretPass,
		"pwd=" + secretPass,
		"Authorization: " + secretBearer,
		"Cookie: __Host-acasa_session=" + secretCookie,
		"token=" + secretAcasaTok,
		"https://" + secretURLTok + "@example.com/repo",
		"https://acasa.local/claim?token=" + secretQuery + "&setup_code=" + secretSetupUpper,
		"lower " + secretSetupLower,
		secretArgon,
		secretTSKey,
		secretJWT,
		"-----BEGIN PRIVATE KEY-----\n" + secretPEMBody,
	}, "\n")

	got := Redact(sample)
	for _, secret := range []string{
		secretPass, secretBearer, secretAcasaTok, secretCookie, secretQuery,
		secretURLTok, secretArgon, secretSetupUpper, secretSetupLower, secretTSKey, secretJWT, secretPEMBody,
	} {
		if strings.Contains(got, secret) {
			t.Errorf("secret %q leaked in Redact output", secret)
		}
	}

	rawJSON := []byte(`{"note":"Cookie: __Host-acasa_session=` + secretCookie + `","preshared_key":"` + secretBearer + `","ok":true}`)
	redactedJSON := redactJSON(rawJSON, false)
	if !json.Valid(redactedJSON) {
		t.Fatalf("redactJSON produced invalid JSON: %s", redactedJSON)
	}
	if strings.Contains(string(redactedJSON), secretCookie) || strings.Contains(string(redactedJSON), secretBearer) {
		t.Fatalf("secret leaked in redactJSON: %s", redactedJSON)
	}
}

func newHealthyFixture(t *testing.T, claimed bool) Config {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "var/lib/acasa")
	configDir := filepath.Join(root, "etc/acasa")
	procDir := filepath.Join(root, "proc")
	etcDir := filepath.Join(root, "etc")
	runDir := filepath.Join(root, "run")

	mustMkdir(t, dataDir, 0o755)
	mustMkdir(t, filepath.Join(dataDir, "core"), 0o700)
	mustMkdir(t, filepath.Join(dataDir, "hostd"), 0o700)
	relDir := filepath.Join(dataDir, "releases", "1.0.0")
	mustMkdir(t, relDir, 0o755)
	if err := os.Symlink(relDir, filepath.Join(dataDir, "releases", "current")); err != nil {
		t.Fatal(err)
	}
	mustMkdir(t, configDir, 0o755)
	writeFile(t, filepath.Join(dataDir, "installation.json"), `{"version":"1.0.0","finished":true}`, 0o644)
	writeFile(t, filepath.Join(dataDir, "core/acasa.db"), sqliteHeader+strings.Repeat("\x00", 84), 0o600)
	writeFile(t, filepath.Join(procDir, "self/mountinfo"),
		"22 1 8:1 / "+dataDir+" rw,relatime - ext4 /dev/sda1 rw\n", 0o600)
	writeFile(t, filepath.Join(procDir, "meminfo"),
		"MemTotal: 8388608 kB\nMemAvailable: 4194304 kB\n", 0o600)
	writeFile(t, filepath.Join(procDir, "sys/kernel/osrelease"), "6.12.0-acasa\n", 0o600)
	writeFile(t, filepath.Join(etcDir, "os-release"), "PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\n", 0o600)

	hostDir := filepath.Join(dataDir, "hostd")
	code, err := hostd.CreateSetupCode(hostDir)
	if err != nil {
		t.Fatalf("CreateSetupCode: %v", err)
	}
	socket := startTestHostd(t, hostDir, brand.Version())

	if claimed {
		conn, err := grpc.NewClient("unix:"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		_, err = hostdv1.NewHostServiceClient(conn).ClaimServer(t.Context(), &hostdv1.ClaimServerRequest{
			SetupCode: code,
			AccountId: rand.Text(),
			Password:  "correct-horse-" + rand.Text(),
		})
		if err != nil {
			t.Fatalf("ClaimServer: %v", err)
		}
	}

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/health" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "version": brand.Version()})
	}))
	t.Cleanup(apiSrv.Close)

	uid, gid := os.Getuid(), os.Getgid()
	return Config{
		DataDir:    dataDir,
		ConfigDir:  configDir,
		HostSocket: socket,
		APIURL:     apiSrv.URL,
		ProcDir:    procDir,
		SysDir:     t.TempDir(),
		EtcDir:     etcDir,
		RunDir:     runDir,
		UnitState: func(context.Context, string) (string, error) {
			return "active", nil
		},
		HTTPClient: apiSrv.Client(),
		Now:        func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) },
		OwnerLookup: func(string) (int, int, bool) {
			return uid, gid, true
		},
		Statfs: func(string) (DiskSpace, error) {
			return DiskSpace{FreeBytes: 50 << 30, TotalBytes: 100 << 30}, nil
		},
		Network: func(context.Context) (network.Status, error) {
			return network.Status{
				Hostname:     "homeserver",
				MDNSHostname: "homeserver.local",
				Interfaces: []network.Interface{
					{Name: "enp3s0", Kind: "ethernet", State: "up", LinkUp: true, IPv4: []netip.Prefix{netip.MustParsePrefix("192.168.1.50/24")}},
				},
				Gateways: []network.Gateway{
					{Family: "ipv4", Address: netip.MustParseAddr("192.168.1.1"), Interface: "enp3s0", Metric: 100},
				},
				DNS: []netip.Addr{netip.MustParseAddr("1.1.1.1")},
			}, nil
		},
	}
}

func startTestHostd(t *testing.T, dir, version string) string {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "hostd.sock")
	ln, err := service.ListenUnix(t.Context(), socket, 0o660)
	if err != nil {
		t.Fatalf("ListenUnix: %v", err)
	}
	srv := grpc.NewServer(hostd.ServerOptions()...)
	hostdv1.RegisterHostServiceServer(srv, hostd.New(dir, version, nil, nil))
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)
	return socket
}

func findCheck(t *testing.T, report Report, name string) Check {
	t.Helper()
	for _, c := range report.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("check %q not found in %+v", name, report.Checks)
	return Check{}
}

func readTarGz(t *testing.T, raw []byte) map[string]string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	out := map[string]string{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("tar: %v", err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("read %s: %v", hdr.Name, err)
		}
		out[hdr.Name] = string(body)
	}
	return out
}

func mapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

func mustMkdir(t *testing.T, path string, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(path, perm); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatalf("chmod %s: %v", path, err)
	}
}

func writeFile(t *testing.T, path, content string, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir parent %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatalf("chmod %s: %v", path, err)
	}
}

func TestRunChecksSelectsOnlyRequestedChecks(t *testing.T) {
	cfg := newHealthyFixture(t, false)
	cfg.Network = func(context.Context) (network.Status, error) {
		t.Error("network check must not run when not selected")
		return network.Status{}, nil
	}
	cfg.UnitState = func(context.Context, string) (string, error) {
		t.Error("systemd check must not run when not selected")
		return "", nil
	}

	report := RunChecks(t.Context(), cfg, "storage", "btrfs", "database", "system")
	if len(report.Checks) != 4 {
		t.Fatalf("got %d checks, want 4: %+v", len(report.Checks), report.Checks)
	}
	want := []string{"storage", "btrfs", "database", "system"}
	for i, name := range want {
		if report.Checks[i].Name != name {
			t.Errorf("check[%d] = %q, want %q", i, report.Checks[i].Name, name)
		}
		if report.Checks[i].Status != StatusOK {
			t.Errorf("check %q = %s (%s), want ok", name, report.Checks[i].Status, report.Checks[i].Code)
		}
	}
}
