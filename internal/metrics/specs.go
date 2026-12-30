package metrics

import (
	"bufio"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// Specs describes the server's hardware, operating system, and uptime.
type Specs struct {
	Hostname         string
	CPUModel         string
	CPUCores         int
	MemoryTotalBytes uint64
	OSName           string
	Kernel           string
	Architecture     string
	UptimeSeconds    uint64
}

var (
	staticSpecsOnce sync.Once
	staticSpecs     Specs
)

// ReadSpecs returns hardware and OS specifications for the host server.
// Static hardware facts are read once from /proc and /etc; uptime and hostname
// are refreshed on each call. No root privileges are required.
func ReadSpecs() Specs {
	staticSpecsOnce.Do(func() {
		staticSpecs = readStaticSpecs("/proc", "/etc/os-release")
	})
	out := staticSpecs
	if host, err := os.Hostname(); err == nil && strings.TrimSpace(host) != "" {
		out.Hostname = strings.TrimSpace(host)
	}
	out.UptimeSeconds = readUptime("/proc")
	return out
}

// FakeSpecs returns realistic example hardware specs for --fake development mode.
func FakeSpecs() Specs {
	return Specs{
		Hostname:         "acasa-home",
		CPUModel:         "AMD Ryzen 5 5600G",
		CPUCores:         6,
		MemoryTotalBytes: 16 * 1024 * 1024 * 1024,
		OSName:           "Debian GNU/Linux 13",
		Kernel:           "6.12.0-acasa",
		Architecture:     runtime.GOARCH,
		UptimeSeconds:    5*86400 + 7*3600 + 42*60,
	}
}

func readStaticSpecs(procDir, osReleasePath string) Specs {
	s := Specs{
		CPUModel:         readCPUModel(procDir),
		CPUCores:         runtime.NumCPU(),
		MemoryTotalBytes: readMemTotal(procDir),
		OSName:           readOSName(osReleasePath),
		Kernel:           readKernel(),
		Architecture:     runtime.GOARCH,
	}
	if s.CPUModel == "" {
		s.CPUModel = runtime.GOARCH + " processor"
	}
	if s.OSName == "" {
		s.OSName = "Linux"
	}
	return s
}

func readCPUModel(procDir string) string {
	f, err := os.Open(filepath.Join(procDir, "cpuinfo")) //nolint:gosec // procDir is always /proc in production (overridden only in unit tests)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "model name", "Model", "Hardware":
			if v := strings.TrimSpace(val); v != "" {
				return v
			}
		}
	}
	return ""
}

func readMemTotal(procDir string) uint64 {
	f, err := os.Open(filepath.Join(procDir, "meminfo")) //nolint:gosec // procDir is always /proc in production (overridden only in unit tests)
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			kb, err := strconv.ParseUint(fields[1], 10, 64)
			if err == nil {
				return kb * 1024
			}
		}
	}
	return 0
}

func readOSName(osReleasePath string) string {
	f, err := os.Open(osReleasePath) //nolint:gosec // osReleasePath is always /etc/os-release in production (overridden only in unit tests)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()

	var name string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "PRETTY_NAME=") {
			return strings.Trim(strings.TrimPrefix(line, "PRETTY_NAME="), `"'`)
		}
		if strings.HasPrefix(line, "NAME=") {
			name = strings.Trim(strings.TrimPrefix(line, "NAME="), `"'`)
		}
	}
	return name
}

func readUptime(procDir string) uint64 {
	data, err := os.ReadFile(filepath.Join(procDir, "uptime")) //nolint:gosec // procDir is always /proc in production (overridden only in unit tests)
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0
	}
	secs, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || secs < 0 {
		return 0
	}
	return uint64(secs)
}

func readKernel() string {
	var u syscall.Utsname
	if err := syscall.Uname(&u); err != nil {
		return ""
	}
	buf := make([]byte, 0, len(u.Release))
	for _, b := range u.Release {
		if b <= 0 {
			break
		}
		buf = append(buf, byte(b))
	}
	return strings.TrimSpace(string(buf))
}
