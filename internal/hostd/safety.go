package hostd

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

const (
	// TestVMMarkerPath is written only into acasa's throwaway test VM images.
	TestVMMarkerPath = "/etc/acasa-test-vm"
	// TestVMMarkerContent is the expected single-line content of TestVMMarkerPath.
	TestVMMarkerContent = "acasa-test-vm"
	maxMarkerBytes      = 64
)

// ErrDestructiveRefused is returned when a development build of acasa-hostd is
// asked to run a destructive host action outside a marked test VM.
var ErrDestructiveRefused = errors.New("development build refused destructive action outside a marked test VM")

// safetyEnv locates the host files inspected to decide whether a development
// build is running inside an isolated test VM. Zero values fail closed
// (root ownership required, empty paths rejected).
type safetyEnv struct {
	procCPUInfo          string
	dmiProductName       string
	dmiSysVendor         string
	deviceTreeCompatible string
	markerPath           string
	allowNonRootForTest  bool
}

func defaultSafetyEnv() safetyEnv {
	return safetyEnv{
		procCPUInfo:          "/proc/cpuinfo",
		dmiProductName:       "/sys/class/dmi/id/product_name",
		dmiSysVendor:         "/sys/class/dmi/id/sys_vendor",
		deviceTreeCompatible: "/sys/firmware/devicetree/base/compatible",
		markerPath:           TestVMMarkerPath,
	}
}

// AllowDestructive enforces the rule from docs/architecture/ai-development.md:
// development builds refuse destructive actions (such as disk formatting)
// unless they detect both a virtual machine AND the test-image marker file.
func AllowDestructive(version string) error {
	return defaultSafetyEnv().allowDestructive(version)
}

// AllowDestructive checks whether this hostd server instance may execute
// destructive host operations.
func (s *Server) AllowDestructive() error {
	return AllowDestructive(s.version)
}

func (e safetyEnv) allowDestructive(version string) error {
	if !IsDevVersion(version) {
		return nil
	}
	if !e.isVM() {
		return fmt.Errorf("%w: no virtual machine detected", ErrDestructiveRefused)
	}
	if err := e.checkMarker(); err != nil {
		return fmt.Errorf("%w: %w", ErrDestructiveRefused, err)
	}
	return nil
}

var releaseVersionRe = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-(?:beta|edge)\.[0-9]+)?$`)

// IsDevVersion reports whether version is a development build rather than a
// release tag (such as "v1.0.0", "1.2.3", or "v1.0.0-beta.1"). Unrecognized,
// dirty, or zero versions fail closed and are treated as development builds.
func IsDevVersion(version string) bool {
	if !releaseVersionRe.MatchString(version) {
		return true
	}
	trimmed := strings.TrimPrefix(version, "v")
	base, _, _ := strings.Cut(trimmed, "-")
	return base == "0.0.0"
}

// DMI vendor/product prefixes matching systemd's detect_vm_dmi table so short
// tokens like "xen" or "kvm" never match unrelated bare-metal hardware names.
var dmiVMPrefixes = []string{
	"qemu",
	"kvm",
	"vmware",
	"virtualbox",
	"innotek gmbh",
	"bochs",
	"xen",
	"bhyve",
	"incus",
	"lxd",
	"microsoft corporation",
	"virtual machine",
	"standard pc (q35",
	"standard pc (i440fx",
}

func (e safetyEnv) isVM() bool {
	if e.procCPUInfo != "" {
		if data, err := readSmallFile(e.procCPUInfo); err == nil && cpuInfoHasHypervisor(string(data)) {
			return true
		}
	}
	for _, path := range []string{e.dmiProductName, e.dmiSysVendor} {
		if path == "" {
			continue
		}
		if data, err := readSmallFile(path); err == nil && dmiLooksLikeVM(string(data)) {
			return true
		}
	}
	if e.deviceTreeCompatible != "" {
		if data, err := readSmallFile(e.deviceTreeCompatible); err == nil && deviceTreeLooksLikeVM(data) {
			return true
		}
	}
	return false
}

func dmiLooksLikeVM(raw string) bool {
	line := strings.ToLower(strings.TrimSpace(raw))
	if line == "" {
		return false
	}
	for _, prefix := range dmiVMPrefixes {
		if line == prefix || strings.HasPrefix(line, prefix+" ") || strings.HasPrefix(line, prefix+"-") || strings.HasPrefix(line, prefix+",") {
			return true
		}
	}
	return false
}

func deviceTreeLooksLikeVM(raw []byte) bool {
	for entry := range bytes.SplitSeq(raw, []byte{0}) {
		s := strings.ToLower(strings.TrimSpace(string(entry)))
		if s == "linux,dummy-virt" || strings.HasPrefix(s, "qemu,") {
			return true
		}
	}
	return false
}

func cpuInfoHasHypervisor(content string) bool {
	for line := range strings.SplitSeq(content, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		if key != "flags" && key != "Features" {
			continue
		}
		if slices.Contains(strings.Fields(v), "hypervisor") {
			return true
		}
	}
	return false
}

func (e safetyEnv) checkMarker() error {
	if e.markerPath == "" {
		return errors.New("test VM marker path is empty")
	}
	// Open directly with O_NOFOLLOW|O_NONBLOCK so symlinks fail with ELOOP and
	// FIFOs never block, avoiding any TOCTOU window between stat and open.
	f, err := os.OpenFile(e.markerPath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // fixed root-only test VM marker path
	if err != nil {
		return fmt.Errorf("open test VM marker %s: %w", e.markerPath, err)
	}
	defer func() { _ = f.Close() }()

	fst, err := f.Stat()
	if err != nil {
		return err
	}
	if !fst.Mode().IsRegular() {
		return fmt.Errorf("test VM marker %s must be a regular file", e.markerPath)
	}
	if fst.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("test VM marker %s must not be group- or world-writable", e.markerPath)
	}
	if !e.allowNonRootForTest {
		sys, ok := fst.Sys().(*syscall.Stat_t)
		if !ok || sys.Uid != 0 {
			return fmt.Errorf("test VM marker %s must be owned by root", e.markerPath)
		}
	}
	if fst.Size() > maxMarkerBytes {
		return fmt.Errorf("test VM marker %s is too large", e.markerPath)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxMarkerBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > maxMarkerBytes || string(bytes.TrimSpace(raw)) != TestVMMarkerContent {
		return fmt.Errorf("test VM marker %s has unexpected content", e.markerPath)
	}
	return nil
}

func readSmallFile(path string) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // reads fixed kernel/sysfs identification paths
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, 1<<20))
}
