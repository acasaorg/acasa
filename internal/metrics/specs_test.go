package metrics

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadStaticSpecsAndUptime(t *testing.T) {
	dir := t.TempDir()
	procDir := filepath.Join(dir, "proc")
	if err := os.MkdirAll(procDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(procDir, "cpuinfo"), []byte(
		"processor\t: 0\nmodel name\t: AMD Ryzen 7 7840U\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(procDir, "meminfo"), []byte(
		"MemTotal:       32768000 kB\nMemFree:        12000000 kB\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(procDir, "uptime"), []byte("12345.67 98765.43\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	osRel := filepath.Join(dir, "os-release")
	if err := os.WriteFile(osRel, []byte("NAME=\"Debian\"\nPRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	s := readStaticSpecs(procDir, osRel)
	if s.CPUModel != "AMD Ryzen 7 7840U" {
		t.Fatalf("CPUModel = %q", s.CPUModel)
	}
	if s.MemoryTotalBytes != 32768000*1024 {
		t.Fatalf("MemoryTotalBytes = %d", s.MemoryTotalBytes)
	}
	if s.OSName != "Debian GNU/Linux 13 (trixie)" {
		t.Fatalf("OSName = %q", s.OSName)
	}
	if s.CPUCores <= 0 || s.Architecture == "" {
		t.Fatalf("unexpected cores/arch: %+v", s)
	}
	if up := readUptime(procDir); up != 12345 {
		t.Fatalf("uptime = %d, want 12345", up)
	}

	fake := FakeSpecs()
	if fake.Hostname == "" || fake.CPUModel == "" || fake.MemoryTotalBytes == 0 {
		t.Fatalf("FakeSpecs missing fields: %+v", fake)
	}
}
