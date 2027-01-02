package doctor

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/acasaorg/acasa/internal/platform"
)

var coreSystemdUnits = []struct {
	name      string
	pairedSkt string // non-empty for socket-activated services
}{
	{name: "acasad.socket"},
	{name: "acasad.service", pairedSkt: "acasad.socket"},
	{name: "acasa-hostd.service"},
}

// Only those that an admin turned on run, so only a failure counts.
var remoteUnits = []string{"acasa-tailscale.service", "acasa-headscale.service", "acasa-remote.service"}

func checkBtrfs(cfg Config) Check {
	mountPath := filepath.Join(cfg.ProcDir, "self", "mountinfo")
	mountedCount, readonlyMounts, mountErr := inspectBtrfsMounts(mountPath)
	if mountErr != nil && isPermErr(mountErr) {
		return result("btrfs", StatusUnknown, "permission_denied", "not enough rights to inspect btrfs mounts", map[string]string{"reason": "permission_denied"})
	}

	btrfsDir := filepath.Join(cfg.SysDir, "fs", "btrfs")
	fsCount, missingDevices, sysErr := inspectBtrfsSysfs(btrfsDir)
	if sysErr != nil && isPermErr(sysErr) {
		return result("btrfs", StatusUnknown, "permission_denied", "not enough rights to inspect btrfs kernel status", map[string]string{"reason": "permission_denied"})
	}
	if fsCount == 0 && mountedCount > 0 {
		fsCount = mountedCount
	}

	details := map[string]string{
		"filesystems":     strconv.Itoa(fsCount),
		"missing_devices": strconv.Itoa(missingDevices),
		"readonly_mounts": strconv.Itoa(readonlyMounts),
	}
	switch {
	case missingDevices > 0:
		return result("btrfs", StatusFail, "missing_device",
			fmt.Sprintf("btrfs filesystem has %d missing device(s); replace or recover before writing more data", missingDevices), details)
	case readonlyMounts > 0:
		return result("btrfs", StatusFail, "readonly",
			fmt.Sprintf("%d btrfs filesystem(s) became read-only; check kernel logs and disk health", readonlyMounts), details)
	case fsCount == 0:
		return result("btrfs", StatusOK, "none", "no btrfs filesystems mounted", details)
	default:
		return result("btrfs", StatusOK, "ok", fmt.Sprintf("%d btrfs filesystem(s) healthy", fsCount), details)
	}
}

// inspectBtrfsMounts counts file systems, not mounts: one can be mounted often.
// It looks only at the options of the file system itself, after the "-". Those of
// a mount say little: acasad sees each one read-only (ProtectSystem=strict).
func inspectBtrfsMounts(mountinfoPath string) (mounted, readonly int, err error) {
	data, err := readBounded(mountinfoPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	seen := map[string]bool{} // by device number, which all mounts of one share
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 10 {
			continue
		}
		sep := slices.Index(fields[6:], "-")
		if sep < 0 {
			continue
		}
		after := fields[6+sep+1:] // type, source, options
		if len(after) < 3 || after[0] != "btrfs" || seen[fields[2]] {
			continue
		}
		seen[fields[2]] = true
		mounted++
		if slices.Contains(strings.Split(after[2], ","), "ro") {
			readonly++
		}
	}
	return mounted, readonly, nil
}

func inspectBtrfsSysfs(btrfsDir string) (filesystems, missingDevices int, err error) {
	entries, err := os.ReadDir(btrfsDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !looksLikeUUID(entry.Name()) {
			continue
		}
		filesystems++
		devinfoDir := filepath.Join(btrfsDir, entry.Name(), "devinfo")
		devs, readErr := os.ReadDir(devinfoDir)
		if readErr != nil {
			if isPermErr(readErr) {
				return filesystems, missingDevices, readErr
			}
			continue
		}
		for _, dev := range devs {
			if !dev.IsDir() {
				continue
			}
			raw, mErr := readBounded(filepath.Join(devinfoDir, dev.Name(), "missing"))
			if mErr != nil {
				if isPermErr(mErr) {
					return filesystems, missingDevices, mErr
				}
				continue
			}
			if strings.TrimSpace(string(raw)) == "1" {
				missingDevices++
			}
		}
	}
	return filesystems, missingDevices, nil
}

func looksLikeUUID(name string) bool {
	if len(name) != 36 {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

func checkSystemd(ctx context.Context, cfg Config) Check {
	unitState := cfg.UnitState
	if unitState == nil {
		st, err := os.Stat(filepath.Join(cfg.RunDir, "systemd", "system"))
		if err != nil || !st.IsDir() {
			return result("systemd", StatusOK, "not_systemd", "systemd is not active in this environment", map[string]string{"systemd": "false"})
		}
		unitState = systemctlUnitState
	}

	states := make(map[string]string, len(coreSystemdUnits))
	for _, u := range coreSystemdUnits {
		state, err := unitState(ctx, u.name)
		if err != nil {
			if isPermErr(err) {
				return result("systemd", StatusUnknown, "permission_denied", "not enough rights to query systemd units", map[string]string{"systemd": "true", "reason": "permission_denied"})
			}
			return result("systemd", StatusUnknown, "unavailable", "could not query systemd unit state", map[string]string{"systemd": "true", "reason": errReason(err)})
		}
		states[u.name] = strings.TrimSpace(state)
	}

	var failed, inactive, transitioning []string
	activeCount := 0
	for _, u := range coreSystemdUnits {
		st := states[u.name]
		switch st {
		case "active":
			activeCount++
		case "failed":
			failed = append(failed, u.name)
		case "activating", "reloading":
			transitioning = append(transitioning, u.name)
		default:
			// A socket-activated service that is currently inactive while its socket is active is healthy.
			if u.pairedSkt != "" && states[u.pairedSkt] == "active" {
				activeCount++
				continue
			}
			inactive = append(inactive, u.name)
		}
	}

	var remoteFailed []string
	for _, name := range remoteUnits {
		if state, err := unitState(ctx, name); err == nil && strings.TrimSpace(state) == "failed" {
			remoteFailed = append(remoteFailed, name)
		}
	}

	details := map[string]string{
		"systemd":        "true",
		"active_units":   strconv.Itoa(activeCount),
		"failed_units":   strconv.Itoa(len(failed)),
		"inactive_units": strconv.Itoa(len(inactive)),
	}
	switch {
	case len(failed) > 0:
		details["units"] = strings.Join(failed, ", ")
		return result("systemd", StatusFail, "unit_failed",
			fmt.Sprintf("core systemd unit(s) failed: %s", strings.Join(failed, ", ")), details)
	case len(inactive) > 0:
		details["units"] = strings.Join(inactive, ", ")
		return result("systemd", StatusWarn, "unit_inactive",
			fmt.Sprintf("core systemd unit(s) are not active: %s", strings.Join(inactive, ", ")), details)
	case len(transitioning) > 0:
		details["units"] = strings.Join(transitioning, ", ")
		return result("systemd", StatusWarn, "unit_transitioning",
			fmt.Sprintf("core systemd unit(s) are still starting or reloading: %s", strings.Join(transitioning, ", ")), details)
	case len(remoteFailed) > 0:
		details["units"] = strings.Join(remoteFailed, ", ")
		return result("systemd", StatusWarn, "remote_access_failed",
			fmt.Sprintf("remote access doesn't work, because these units failed: %s", strings.Join(remoteFailed, ", ")), details)
	default:
		return result("systemd", StatusOK, "ok", "core acasa systemd units are active", details)
	}
}

func systemctlUnitState(ctx context.Context, unit string) (string, error) {
	uCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	return platform.UnitActiveState(uCtx, unit)
}
