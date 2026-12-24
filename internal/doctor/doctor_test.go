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
	if len(report.Checks) != 7 {
		t.Fatalf("len(Checks) = %d, want 7", len(report.Checks))
	}
	for _, c := range report.Checks {
		if c.Status != StatusOK {
			t.Errorf("check %s = %s (%s): %s", c.Name, c.Status, c.Code, c.Summary)
		}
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

func TestRunEachPartBrokenOnce(t *testing.T) {
	t.Parallel()

	t.Run("acasad unreachable still runs other checks", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		cfg.APIURL = "http://127.0.0.1:1"
		report := Run(t.Context(), cfg)
		if report.Status != StatusFail {
			t.Fatalf("status = %q, want fail", report.Status)
		}
		if c := findCheck(t, report, "acasad"); c.Status != StatusFail || c.Code != "unreachable" {
			t.Errorf("acasad = %+v", c)
		}
		if c := findCheck(t, report, "hostd"); c.Status != StatusOK {
			t.Errorf("hostd should still pass when acasad is down: %+v", c)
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

	t.Run("core folder too open", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		if err := os.Chmod(filepath.Join(cfg.DataDir, "core"), 0o755); err != nil {
			t.Fatal(err)
		}
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "installation"); c.Status != StatusFail || c.Code != "permissions_too_open" {
			t.Errorf("installation = %+v", c)
		}
	})

	t.Run("storage overmount read-only wins over shadowed rw mount", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		writeFile(t, filepath.Join(cfg.ProcDir, "self/mountinfo"),
			"22 1 8:1 / "+cfg.DataDir+" rw,relatime - ext4 /dev/sda1 rw\n"+
				"23 22 8:2 / "+cfg.DataDir+" ro,relatime - ext4 /dev/sdb1 ro\n", 0o600)
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "storage"); c.Status != StatusFail || c.Code != "mount_readonly" {
			t.Errorf("storage = %+v", c)
		}
	})

	t.Run("storage mounted noexec", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		writeFile(t, filepath.Join(cfg.ProcDir, "self/mountinfo"),
			"22 1 8:1 / "+cfg.DataDir+" rw,noexec,relatime - ext4 /dev/sda1 rw\n", 0o600)
		report := Run(t.Context(), cfg)
		if c := findCheck(t, report, "storage"); c.Status != StatusFail || c.Code != "mount_noexec" {
			t.Errorf("storage = %+v", c)
		}
	})

	t.Run("storage critically low disk space", func(t *testing.T) {
		t.Parallel()
		cfg := newHealthyFixture(t, false)
		cfg.Statfs = func(string) (DiskSpace, error) {
			return DiskSpace{FreeBytes: 100 << 20, TotalBytes: 10 << 30}, nil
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
			return DiskSpace{FreeBytes: 1 << 30, TotalBytes: 10 << 30}, nil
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
	if report.Status != StatusUnknown {
		t.Fatalf("overall status = %q, want unknown; checks = %+v", report.Status, report.Checks)
	}
	for _, name := range []string{"database", "hostd", "storage", "system"} {
		if c := findCheck(t, report, name); c.Status != StatusUnknown || c.Code != "permission_denied" {
			t.Errorf("%s = %+v, want unknown/permission_denied", name, c)
		}
	}
}

func TestWriteBundleRedactsPlantedSecretsAndKeepsValidJSON(t *testing.T) {
	t.Parallel()

	cfg := newHealthyFixture(t, false)

	// Generate secrets dynamically so betterleaks never mistakes test fixtures for real credentials.
	secretPass := "Pass-" + rand.Text()
	secretEscaped := "Esc-" + rand.Text()
	secretBearer := "Tok-" + rand.Text()
	secretAcasaTok := "acasa_" + rand.Text() + rand.Text()
	secretCookie := "Sess-" + rand.Text()
	secretDigest := "Dig-" + rand.Text()
	secretQuery := "Magic-" + rand.Text()
	secretFrag := "Frag-" + rand.Text()
	secretURLPass := "UrlPw-" + rand.Text()
	secretArgon := "$argon2id$v=19$m=65536,t=3,p=4$c2FsdHlzYWx0eXNhbHQ$" + rand.Text()
	secretSetupUpper := strings.Join([]string{"K7QF", "2MXP", "9TRD"}, "-")
	secretSetupLower := strings.ToLower(secretSetupUpper)
	secretTSKey := strings.Join([]string{"tskey", "auth", rand.Text()}, "-")
	secretJWT := strings.Join([]string{"eyJ" + "hbGciOiJIUzI1NiJ9", "eyJ" + "zdWIiOiJhZG1pbiJ9", rand.Text()}, ".")
	secretPEMBody := "MIIE" + rand.Text()
	secretTruncPEM := "-----BEGIN PRIVATE KEY-----\n" + secretPEMBody
	secretPrefixKV := "Pref-" + rand.Text()

	logPath := filepath.Join(t.TempDir(), "server.log")
	logText := strings.Join([]string{
		"level=INFO msg=\"started acasad\" version=1.0.0",
		"level=WARN msg=\"login failed\" password=" + secretPass,
		`level=WARN password="part\"` + secretEscaped + `"`,
		"level=WARN secret_key=" + secretPrefixKV + " passphrase=" + secretPrefixKV + " credentials=" + secretPrefixKV,
		`{"event":"auth","api_key":"` + secretBearer + `"}`,
		"raw session: " + secretAcasaTok,
		"Authorization: Digest username=\"admin\", response=\"" + secretDigest + "\"",
		"Cookie: __Host-acasa_session=" + secretCookie + "; theme=dark",
		"sign-in link: https://acasa.local/claim?token=" + secretQuery + "&setup_code=" + secretSetupUpper + "#access_token=" + secretFrag,
		"lowercase code: " + secretSetupLower,
		"remote: https://admin:" + secretURLPass + "@backup.example.com/repo",
		"stored hash=" + secretArgon,
		"tailscale key=" + secretTSKey,
		"jwt=" + secretJWT,
		secretTruncPEM,
	}, "\n") + "\n"
	writeFile(t, logPath, logText, 0o600)
	cfg.LogFiles = []string{logPath}

	var buf bytes.Buffer
	if err := WriteBundle(t.Context(), cfg, &buf); err != nil {
		t.Fatalf("WriteBundle: %v", err)
	}

	files := readTarGz(t, buf.Bytes())
	for _, want := range []string{
		"acasa-diag/summary.json",
		"acasa-diag/doctor.json",
		"acasa-diag/network.json",
		"acasa-diag/installation.json",
		"acasa-diag/logs/01-server.log",
	} {
		if _, ok := files[want]; !ok {
			t.Errorf("missing expected file %s in bundle; got keys %v", want, mapKeys(files))
		}
	}

	// All JSON files in the bundle must remain valid JSON after redaction.
	for _, jf := range []string{"acasa-diag/summary.json", "acasa-diag/doctor.json", "acasa-diag/network.json", "acasa-diag/installation.json"} {
		if !json.Valid([]byte(files[jf])) {
			t.Errorf("%s is not valid JSON after redaction:\n%s", jf, files[jf])
		}
	}

	// A healthy fresh hostd with 0 audit entries must not produce a spurious permission-denied note.
	var summary bundleSummary
	if err := json.Unmarshal([]byte(files["acasa-diag/summary.json"]), &summary); err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	if len(summary.Notes) != 0 {
		t.Errorf("fresh server should have no collection notes, got %v", summary.Notes)
	}

	// Databases, credentials, and setup codes must never be copied into the archive.
	for name := range files {
		if strings.Contains(name, "acasa.db") || strings.Contains(name, "metrics.db") ||
			strings.Contains(name, "admin-credentials") || strings.Contains(name, "setup.json") {
			t.Errorf("sensitive file %q must never appear in diagnostic bundle", name)
		}
	}

	planted := []string{
		secretPass, secretEscaped, secretBearer, secretAcasaTok, secretCookie, secretDigest,
		secretQuery, secretFrag, secretURLPass, secretArgon, secretSetupUpper, secretSetupLower,
		secretTSKey, secretJWT, secretPEMBody, secretPrefixKV,
	}
	for name, content := range files {
		for _, secret := range planted {
			if strings.Contains(content, secret) {
				t.Errorf("planted secret %q leaked into %s", secret, name)
			}
		}
	}

	// Non-secret log information must remain intact.
	if !strings.Contains(files["acasa-diag/logs/01-server.log"], "started acasad") {
		t.Errorf("normal log line was unexpectedly lost: %s", files["acasa-diag/logs/01-server.log"])
	}
}

func TestRedactJSONPreservesStructureWhenCookieHeaderInsideValue(t *testing.T) {
	t.Parallel()

	raw := []byte(`{"error":"upstream failed with Cookie: __Host-acasa_session=secret123; a=b","ok":true}`)
	out := redactJSON(raw, false)
	if !json.Valid(out) {
		t.Fatalf("redactJSON produced invalid JSON: %s", out)
	}
	if strings.Contains(string(out), "secret123") {
		t.Fatalf("secret leaked: %s", out)
	}
}

func newHealthyFixture(t *testing.T, claimed bool) Config {
	t.Helper()
	root := t.TempDir()
	dataDir := filepath.Join(root, "var/lib/acasa")
	configDir := filepath.Join(root, "etc/acasa")
	procDir := filepath.Join(root, "proc")
	etcDir := filepath.Join(root, "etc")

	mustMkdir(t, filepath.Join(dataDir, "core"), 0o700)
	mustMkdir(t, filepath.Join(dataDir, "hostd"), 0o700)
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

	return Config{
		DataDir:    dataDir,
		ConfigDir:  configDir,
		HostSocket: socket,
		APIURL:     apiSrv.URL,
		ProcDir:    procDir,
		EtcDir:     etcDir,
		HTTPClient: apiSrv.Client(),
		Now:        func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) },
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
	ln, err := service.ListenUnix(t.Context(), socket)
	if err != nil {
		t.Fatalf("ListenUnix: %v", err)
	}
	srv := grpc.NewServer(hostd.ServerOptions()...)
	hostdv1.RegisterHostServiceServer(srv, hostd.New(dir, version))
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
