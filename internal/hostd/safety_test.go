package hostd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestIsDevVersion(t *testing.T) {
	t.Parallel()

	for _, dev := range []string{
		"", "devel", "dev", "0.0.0", "v0.0.0", "v0.0.0-beta.1",
		"v0.0.0-20261224-abcdef", "v1.0.0-dev", "v1.0.0-rc.1", "v1.0.0+dirty",
		"+1.0.0", "v+1.+0.+0", "v01.00.00", " v1.0.0", "v1.0.0\n", "dirty",
	} {
		if !IsDevVersion(dev) {
			t.Errorf("IsDevVersion(%q) = false, want true", dev)
		}
	}
	for _, rel := range []string{"v1.0.0", "1.0.0", "v0.1.0", "2.15.3", "v1.0.0-beta.1", "v1.0.0-edge.42"} {
		if IsDevVersion(rel) {
			t.Errorf("IsDevVersion(%q) = true, want false", rel)
		}
	}
}

func TestAllowDestructive(t *testing.T) {
	t.Parallel()

	write := func(t *testing.T, dir, name, content string, mode os.FileMode) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("release build allowed even without VM or marker", func(t *testing.T) {
		t.Parallel()
		env := safetyEnv{procCPUInfo: filepath.Join(t.TempDir(), "none"), markerPath: filepath.Join(t.TempDir(), "none")}
		if err := env.allowDestructive("v1.0.0"); err != nil {
			t.Fatalf("release build should be allowed: %v", err)
		}
		srv := New(t.TempDir(), "v1.0.0", nil, nil)
		if err := srv.AllowDestructive(); err != nil {
			t.Fatalf("Server.AllowDestructive(v1.0.0) = %v", err)
		}
	})

	t.Run("dev build on bare metal refused including misleading DMI substrings", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		env := safetyEnv{
			procCPUInfo:         write(t, dir, "cpuinfo", "processor : 0\nflags : fpu vme de sse\n", 0o600),
			dmiProductName:      write(t, dir, "product", "ThinkPad Xenon KVM-Switch LXD900\n", 0o600),
			dmiSysVendor:        write(t, dir, "vendor", "Nexen Hardware Corp\n", 0o600),
			markerPath:          write(t, dir, "marker", TestVMMarkerContent+"\n", 0o644),
			allowNonRootForTest: true,
		}
		if err := env.allowDestructive("devel"); !errors.Is(err, ErrDestructiveRefused) {
			t.Fatalf("err = %v, want ErrDestructiveRefused", err)
		}
	})

	t.Run("dev build in VM without marker refused", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		env := safetyEnv{
			procCPUInfo:         write(t, dir, "cpuinfo", "flags\t\t: fpu sse hypervisor\n", 0o600),
			markerPath:          filepath.Join(dir, "missing-marker"),
			allowNonRootForTest: true,
		}
		if err := env.allowDestructive("devel"); !errors.Is(err, ErrDestructiveRefused) {
			t.Fatalf("err = %v, want ErrDestructiveRefused", err)
		}
	})

	t.Run("dev build rejects symlink, FIFO, writable, oversized, wrong-content, and non-root markers", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		cpu := write(t, dir, "cpuinfo", "flags : hypervisor\n", 0o600)
		realMarker := write(t, dir, "real-marker", TestVMMarkerContent+"\n", 0o644)

		sym := filepath.Join(dir, "sym-marker")
		if err := os.Symlink(realMarker, sym); err != nil {
			t.Fatal(err)
		}
		if err := (safetyEnv{procCPUInfo: cpu, markerPath: sym, allowNonRootForTest: true}).allowDestructive("devel"); !errors.Is(err, ErrDestructiveRefused) {
			t.Errorf("symlink marker: err = %v, want ErrDestructiveRefused", err)
		}

		fifo := filepath.Join(dir, "fifo-marker")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := (safetyEnv{procCPUInfo: cpu, markerPath: fifo, allowNonRootForTest: true}).allowDestructive("devel"); !errors.Is(err, ErrDestructiveRefused) {
			t.Errorf("fifo marker: err = %v, want ErrDestructiveRefused", err)
		}

		groupWritable := write(t, dir, "group-marker", TestVMMarkerContent+"\n", 0o664)
		if err := (safetyEnv{procCPUInfo: cpu, markerPath: groupWritable, allowNonRootForTest: true}).allowDestructive("devel"); !errors.Is(err, ErrDestructiveRefused) {
			t.Errorf("group-writable marker: err = %v, want ErrDestructiveRefused", err)
		}

		worldWritable := write(t, dir, "world-marker", TestVMMarkerContent+"\n", 0o666)
		if err := (safetyEnv{procCPUInfo: cpu, markerPath: worldWritable, allowNonRootForTest: true}).allowDestructive("devel"); !errors.Is(err, ErrDestructiveRefused) {
			t.Errorf("world-writable marker: err = %v, want ErrDestructiveRefused", err)
		}

		oversized := write(t, dir, "big-marker", TestVMMarkerContent+strings.Repeat(" ", 80)+"\n", 0o644)
		if err := (safetyEnv{procCPUInfo: cpu, markerPath: oversized, allowNonRootForTest: true}).allowDestructive("devel"); !errors.Is(err, ErrDestructiveRefused) {
			t.Errorf("oversized marker: err = %v, want ErrDestructiveRefused", err)
		}

		wrongContent := write(t, dir, "wrong-marker", "not-the-marker\n", 0o644)
		if err := (safetyEnv{procCPUInfo: cpu, markerPath: wrongContent, allowNonRootForTest: true}).allowDestructive("devel"); !errors.Is(err, ErrDestructiveRefused) {
			t.Errorf("wrong content marker: err = %v, want ErrDestructiveRefused", err)
		}

		if os.Geteuid() != 0 {
			// Zero value of allowNonRootForTest enforces root ownership by default.
			if err := (safetyEnv{procCPUInfo: cpu, markerPath: realMarker}).allowDestructive("devel"); !errors.Is(err, ErrDestructiveRefused) {
				t.Errorf("non-root marker: err = %v, want ErrDestructiveRefused", err)
			}
		}
	})

	t.Run("dev build in x86 VM, DMI QEMU VM, or arm64 QEMU VM with valid marker allowed", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		marker := write(t, dir, "marker", TestVMMarkerContent+"\n", 0o644)

		x86 := safetyEnv{
			procCPUInfo:         write(t, dir, "cpuinfo-x86", "flags : fpu vme hypervisor\n", 0o600),
			markerPath:          marker,
			allowNonRootForTest: true,
		}
		if err := x86.allowDestructive("devel"); err != nil {
			t.Errorf("x86 VM with marker refused: %v", err)
		}

		dmi := safetyEnv{
			dmiProductName:      write(t, dir, "dmi", "Standard PC (Q35 + ICH9, 2009)\n", 0o600),
			dmiSysVendor:        write(t, dir, "vendor", "QEMU\n", 0o600),
			markerPath:          marker,
			allowNonRootForTest: true,
		}
		if err := dmi.allowDestructive("devel"); err != nil {
			t.Errorf("DMI QEMU VM with marker refused: %v", err)
		}

		arm64 := safetyEnv{
			deviceTreeCompatible: write(t, dir, "dt", "linux,dummy-virt\x00", 0o600),
			markerPath:           marker,
			allowNonRootForTest:  true,
		}
		if err := arm64.allowDestructive("devel"); err != nil {
			t.Errorf("arm64 virt VM with marker refused: %v", err)
		}
	})
}
