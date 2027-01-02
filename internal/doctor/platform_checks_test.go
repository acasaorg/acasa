package doctor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckBtrfsHealthyMissingAndReadonly(t *testing.T) {
	t.Parallel()

	// 1. No btrfs mounts or sysfs entries -> ok/none.
	cfg := newHealthyFixture(t, true)
	c := checkBtrfs(cfg)
	if c.Status != StatusOK || c.Code != "none" || c.Details["filesystems"] != "0" {
		t.Fatalf("no btrfs got %+v, want ok/none", c)
	}

	// 2. Healthy btrfs filesystem in sysfs + rw mountinfo -> ok/ok.
	uuid := "12345678-1234-1234-1234-1234567890ab"
	writeFile(t, filepath.Join(cfg.SysDir, "fs/btrfs", uuid, "devinfo/1/missing"), "0\n", 0o644)
	writeFile(t, filepath.Join(cfg.ProcDir, "self/mountinfo"),
		"42 1 0:30 / /mnt/data rw,relatime - btrfs /dev/sda1 rw,space_cache=v2\n", 0o644)
	c = checkBtrfs(cfg)
	if c.Status != StatusOK || c.Code != "ok" || c.Details["filesystems"] != "1" {
		t.Fatalf("healthy btrfs got %+v, want ok/ok", c)
	}

	// 3. Missing device in degraded pool -> fail/missing_device.
	writeFile(t, filepath.Join(cfg.SysDir, "fs/btrfs", uuid, "devinfo/2/missing"), "1\n", 0o644)
	c = checkBtrfs(cfg)
	if c.Status != StatusFail || c.Code != "missing_device" || c.Details["missing_devices"] != "1" {
		t.Fatalf("missing btrfs device got %+v, want fail/missing_device", c)
	}

	// 4. Read-only btrfs mount (with devices present) -> fail/readonly.
	writeFile(t, filepath.Join(cfg.SysDir, "fs/btrfs", uuid, "devinfo/2/missing"), "0\n", 0o644)
	writeFile(t, filepath.Join(cfg.ProcDir, "self/mountinfo"),
		"42 1 0:30 / /mnt/data ro,relatime - btrfs /dev/sda1 ro\n", 0o644)
	c = checkBtrfs(cfg)
	if c.Status != StatusFail || c.Code != "readonly" || c.Details["readonly_mounts"] != "1" {
		t.Fatalf("readonly btrfs got %+v, want fail/readonly", c)
	}

	// 5. Diag bundle allow-lists btrfs counts and never leaks UUIDs or mount paths!
	diag := summarizeReport(Report{Checks: []Check{c}})
	if len(diag.Checks) != 1 || diag.Checks[0].Details["readonly_mounts"] != "1" {
		t.Fatalf("diag btrfs summary wrong: %+v", diag.Checks)
	}
	for k, v := range diag.Checks[0].Details {
		if strings.Contains(v, uuid) || strings.Contains(v, "/mnt/data") {
			t.Fatalf("diag btrfs leaked %s=%s", k, v)
		}
	}
}

// acasad sees every mount read-only except its own folder (ProtectSystem=strict).
// Only what stands after the "-" says how the file system itself is.
func TestBtrfsInsideAcasadIsNotReadOnly(t *testing.T) {
	t.Parallel()
	cfg := newHealthyFixture(t, true)
	mountinfo := filepath.Join(cfg.ProcDir, "self/mountinfo")
	for name, c := range map[string]struct{ lines, code, filesystems, readonly string }{
		"healthy": {"42 1 0:30 / / ro,relatime master:1 - btrfs /dev/sda1 rw,ssd,subvol=/\n" +
			"43 42 0:30 /home /home ro,relatime master:2 - btrfs /dev/sda1 rw,ssd,subvol=/home\n" +
			"44 42 0:30 /core /var/lib/acasa/core rw,relatime - btrfs /dev/sda1 rw,ssd,subvol=/\n", "ok", "1", "0"},
		"one of two broke, mounted twice": {"42 1 0:30 / / ro,relatime - btrfs /dev/sda1 rw,ssd\n" +
			"43 42 0:41 / /data rw,relatime - btrfs /dev/sdb1 ro,ssd\n" +
			"44 42 0:41 /photos /photos rw,relatime - btrfs /dev/sdb1 ro,ssd\n", "readonly", "2", "1"},
	} {
		writeFile(t, mountinfo, c.lines, 0o644)
		got := checkBtrfs(cfg)
		if got.Code != c.code || got.Details["filesystems"] != c.filesystems || got.Details["readonly_mounts"] != c.readonly {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}

func TestCheckSystemdActiveSocketIdleFailedAndNotSystemd(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	// 1. Non-systemd container environment (no /run/systemd/system) -> ok/not_systemd.
	cfgNoSystemd := Config{RunDir: t.TempDir()}
	c := checkSystemd(ctx, cfgNoSystemd)
	if c.Status != StatusOK || c.Code != "not_systemd" || c.Details["systemd"] != "false" {
		t.Fatalf("non-systemd got %+v, want ok/not_systemd", c)
	}

	// 2. Socket-activated idle acasad (socket=active, service=inactive) + active hostd -> ok/ok!
	cfgIdle := Config{
		UnitState: func(_ context.Context, unit string) (string, error) {
			if unit == "acasad.service" {
				return "inactive", nil
			}
			return "active", nil
		},
	}
	c = checkSystemd(ctx, cfgIdle)
	if c.Status != StatusOK || c.Code != "ok" || c.Details["active_units"] != "3" {
		t.Fatalf("socket-activated idle got %+v, want ok/ok", c)
	}

	// 2b. Inactive acasa-hostd.service (not socket-activated) -> warn/unit_inactive!
	cfgHostdInactive := Config{
		UnitState: func(_ context.Context, unit string) (string, error) {
			if unit == "acasa-hostd.service" {
				return "inactive", nil
			}
			return "active", nil
		},
	}
	c = checkSystemd(ctx, cfgHostdInactive)
	if c.Status != StatusWarn || c.Code != "unit_inactive" || c.Details["units"] != "acasa-hostd.service" {
		t.Fatalf("inactive hostd got %+v, want warn/unit_inactive", c)
	}

	// Remote access is off for most people, and a failure is no reason to worry about the rest.
	for state, want := range map[string]string{"inactive": "ok", "failed": "remote_access_failed"} {
		c = checkSystemd(ctx, Config{UnitState: func(_ context.Context, unit string) (string, error) {
			if unit == "acasa-tailscale.service" {
				return state, nil
			}
			return "active", nil
		}})
		if c.Code != want || c.Status == StatusFail {
			t.Errorf("remote access is %s: %+v", state, c)
		}
	}

	// 3. Failed unit -> fail/unit_failed.
	cfgFail := Config{
		UnitState: func(_ context.Context, unit string) (string, error) {
			if unit == "acasa-hostd.service" {
				return "failed", nil
			}
			return "active", nil
		},
	}
	c = checkSystemd(ctx, cfgFail)
	if c.Status != StatusFail || c.Code != "unit_failed" || c.Details["units"] != "acasa-hostd.service" {
		t.Fatalf("failed unit got %+v, want fail/unit_failed", c)
	}

	// 4. Inactive socket -> warn/unit_inactive.
	cfgInactive := Config{
		UnitState: func(_ context.Context, unit string) (string, error) {
			if unit == "acasad.socket" {
				return "inactive", nil
			}
			return "active", nil
		},
	}
	c = checkSystemd(ctx, cfgInactive)
	if c.Status != StatusWarn || c.Code != "unit_inactive" || c.Details["units"] != "acasad.socket" {
		t.Fatalf("inactive socket got %+v, want warn/unit_inactive", c)
	}

	// 5. Permission error -> unknown/permission_denied.
	cfgPerm := Config{
		UnitState: func(_ context.Context, _ string) (string, error) {
			return "", os.ErrPermission
		},
	}
	c = checkSystemd(ctx, cfgPerm)
	if c.Status != StatusUnknown || c.Code != "permission_denied" {
		t.Fatalf("permission error got %+v, want unknown/permission_denied", c)
	}

	// 6. Query failure -> unknown/unavailable.
	cfgErr := Config{
		UnitState: func(_ context.Context, _ string) (string, error) {
			return "", errors.New("dbus unavailable")
		},
	}
	c = checkSystemd(ctx, cfgErr)
	if c.Status != StatusUnknown || c.Code != "unavailable" {
		t.Fatalf("query error got %+v, want unknown/unavailable", c)
	}
}
