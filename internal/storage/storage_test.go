package storage

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var systems = []string{"debian-13", "ubuntu-24.04", "ubuntu-26.04"}

// look reads an answer of lsblk, on a server whose udev has examined every device.
func look(t *testing.T, answer string) map[string]Disk {
	t.Helper()
	udev := t.TempDir()
	var tree struct{ BlockDevices []device }
	if err := json.Unmarshal([]byte(answer), &tree); err != nil {
		t.Fatal(err)
	}
	for i := range tree.BlockDevices {
		tree.BlockDevices[i].each(func(d *device) {
			if err := os.WriteFile(filepath.Join(udev, "b"+d.Number), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		})
	}
	return lookWith(t, answer, udev, t.TempDir())
}

func lookWith(t *testing.T, answer, udev, sysfs string) map[string]Disk {
	t.Helper()
	r := reader{udev: udev, sysfs: sysfs, patience: time.Minute, lsblk: func(context.Context, ...string) ([]byte, error) {
		return []byte(answer), nil
	}}
	disks, err := r.list(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Disk{}
	for _, d := range disks {
		byName[d.Name] = d
	}
	return byName
}

func recording(t *testing.T, system, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", system, name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// say puts a verdict into one word.
func say(v Verdict) string {
	switch {
	case v.Unclear:
		return string(v.Use) + "?"
	case v.Pool != "":
		return v.Pool
	}
	return string(v.Use)
}

func TestRecordings(t *testing.T) {
	want := map[string]map[string]string{
		"nothing": {},
		"simple": {
			"nvme0n1": "system", "sda": "nothing_found", "sdb": "data", "sdc": "in_use",
			// sdd is a card reader without a card, zram0 is memory, and loop0 a file.
		},
		"pools": {
			"vda": "system", "sda": "zfs", "sdb": "zfs", "sdc": "mdadm", "sdd": "mdadm", "sde": "mdadm", "sdf": "mdadm",
			"sdg": "lvm", "sdh": "lvm", "sdi": "luks", "sdj": "luks", "sdk": "btrfs", "sdl": "btrfs", "sdm": "btrfs", "sdn": "btrfs",
			"sdo": "ceph", "sdp": "bcache", "sdq": "mdadm", "sdr": "in_use?", "sds": "data",
		},
		"btrfs": {"nvme0n1": "system", "nvme1n1": "system"},
	}
	for _, system := range systems {
		for name, want := range want {
			got := map[string]string{}
			for disk, d := range look(t, recording(t, system, name)) {
				got[disk] = say(d.Verdict)
			}
			if !maps.Equal(got, want) {
				t.Errorf("%s, %s:\ngot  %v\nwant %v", system, name, got, want)
			}
		}
	}
}

func TestDetails(t *testing.T) {
	for _, system := range systems {
		d := look(t, recording(t, system, "simple"))["sdb"]
		if d.Model != "Elements 2621" || d.Serial != "575833314" || d.Connection != "usb" || d.Size != 2e12 ||
			len(d.Contents) != 1 || d.Contents[0] != (Filesystem{"ntfs", "Fotografii vechi"}) {
			t.Errorf("%s: got %+v", system, d)
		}
	}
}

// blank is a disk on which nothing was found. The cases below change one thing.
func blank() map[string]any {
	return map[string]any{
		"name": "sda", "kname": "sda", "maj:min": "8:0", "type": "disk", "size": 4e12, "model": "WDC", "serial": "1", "tran": "sata",
		"ro": false, "pttype": nil, "parttype": nil, "fstype": nil, "label": nil, "uuid": nil, "mountpoints": []any{nil},
	}
}

func with(d map[string]any, pairs ...any) map[string]any {
	d = maps.Clone(d)
	for i := 0; i < len(pairs); i += 2 {
		d[pairs[i].(string)] = pairs[i+1]
	}
	return d
}

func answer(t *testing.T, devices ...any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"blockdevices": devices})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestOddDisks(t *testing.T) {
	part := func(pairs ...any) map[string]any {
		return with(with(blank(), "name", "sda1", "kname", "sda1", "maj:min", "8:1", "type", "part", "tran", nil,
			"pttype", "gpt", "parttype", "0fc63daf-8483-4772-8e79-3d69d8477de4"), pairs...)
	}
	parts := func(all ...any) map[string]any { return with(blank(), "pttype", "gpt", "children", all) }
	on := func(kind string, pairs ...any) []any {
		return []any{with(with(blank(), "name", "x", "kname", "dm-0", "maj:min", "252:0", "type", kind, "tran", nil), pairs...)}
	}
	for name, c := range map[string]struct {
		disk map[string]any
		want string
	}{
		"nothing on it":                      {blank(), "nothing_found"},
		"read-only":                          {with(blank(), "ro", true), "nothing_found"},
		"a file system without a table":      {with(blank(), "fstype", "ext4"), "data"},
		"mounted without a table":            {with(blank(), "fstype", "ext4", "mountpoints", []any{"/srv/x"}), "in_use"},
		"mounted, but nobody knows what":     {with(blank(), "mountpoints", []any{"/srv/x"}), "in_use"},
		"swap":                               {with(blank(), "fstype", "swap", "mountpoints", []any{"[SWAP]"}), "in_use"},
		"swap that is off":                   {parts(part("fstype", "swap")), "in_use"},
		"a table without partitions":         {with(blank(), "pttype", "gpt"), "in_use?"},
		"partitions without a table":         {with(parts(part("fstype", "ext4")), "pttype", nil), "in_use?"},
		"a partition without a file system":  {parts(part("fstype", "ext4"), part()), "in_use?"},
		"a Windows disk":                     {parts(part("parttype", "e3c9e316-0b5c-4db8-817d-f92df00215ae"), part("fstype", "ntfs")), "data"},
		"a signature that nobody knows":      {with(blank(), "fstype", "new_member"), "in_use?"},
		"a ZFS partition without signature":  {parts(part("parttype", "6A898CC3-1DD2-11B2-99A6-080020736631")), "zfs"},
		"an old RAID partition":              {parts(part("pttype", "dos", "parttype", "0xfd")), "mdadm"},
		"btrfs without a UUID":               {with(blank(), "fstype", "btrfs"), "in_use?"},
		"a holder on a disk that says none":  {with(blank(), "children", on("mpath")), "in_use"},
		"a holder that is mounted":           {with(blank(), "children", on("dm", "fstype", "ext4", "mountpoints", []any{"/srv/x"})), "in_use"},
		"the system on LVM in LUKS":          {parts(part("fstype", "crypto_LUKS", "children", on("crypt", "fstype", "LVM2_member", "children", on("lvm", "mountpoints", []any{"/"})))), "system"},
		"files and a pool on one disk":       {parts(part("fstype", "ext4"), part("fstype", "zfs_member")), "zfs"},
		"only /boot":                         {parts(part("fstype", "vfat", "mountpoints", []any{"/boot/efi"})), "system"},
		"/variety isn't /var":                {with(blank(), "fstype", "ext4", "mountpoints", []any{"/variety"}), "in_use"},
		"a disk on the network":              {with(blank(), "tran", "iscsi"), "in_use?"},
		"nobody knows how it is connected":   {with(blank(), "tran", nil), "in_use?"},
		"a disk that ZFS makes":              {with(blank(), "name", "zd0", "kname", "zd0", "tran", nil), "in_use?"},
		"the boot area of a memory card":     {with(blank(), "name", "mmcblk0boot0", "kname", "mmcblk0boot0", "tran", "mmc"), "in_use?"},
		"a type that nobody knows":           {with(blank(), "type", "tape"), "in_use?"},
		"no type":                            {with(blank(), "type", nil), "in_use?"},
		"a broken disk that says 0 bytes":    {with(blank(), "size", 0), "in_use?"},
		"a size that nobody knows":           {with(blank(), "size", nil), "in_use?"},
		"nobody knows which device it is":    {with(blank(), "maj:min", nil), "in_use?"},
		"a USB stick on which nothing is":    {with(blank(), "tran", "usb"), "nothing_found"},
		"an unknown signature on a system":   {parts(part("fstype", "new"), part("mountpoints", []any{"/"})), "system"},
		"a mounted disk with something else": {parts(part("fstype", "new"), part("fstype", "ext4", "mountpoints", []any{"/srv/x"})), "in_use"},
	} {
		if got := say(look(t, answer(t, c.disk))[c.disk["name"].(string)].Verdict); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}

func TestAMissingColumnIsADoubt(t *testing.T) {
	for _, c := range columns {
		d := blank()
		delete(d, strings.ToLower(c))
		for name, got := range look(t, answer(t, d)) {
			if got.Use != InUse || !got.Unclear {
				t.Errorf("without %s, %q is %s", c, name, say(got.Verdict))
			}
		}
	}
}

func TestADiskThatUdevHasNotExamined(t *testing.T) {
	if got := say(lookWith(t, answer(t, blank()), t.TempDir(), t.TempDir())["sda"].Verdict); got != "in_use?" {
		t.Errorf("got %s", got)
	}
}

// systemd hides what is mounted below /home from acasad.
func TestMountsThatAcasadCannotSee(t *testing.T) {
	sysfs := t.TempDir()
	for _, folder := range []string{"ext4/features", "ext4/sda", "btrfs/11111111-0000-4000-8000-000000000001"} {
		if err := os.MkdirAll(filepath.Join(sysfs, folder), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	disks := lookWith(t, answer(t,
		with(blank(), "fstype", "ext4"),
		with(blank(), "name", "sdb", "kname", "sdb", "fstype", "btrfs", "uuid", "11111111-0000-4000-8000-000000000001"),
		with(blank(), "name", "sdc", "kname", "sdc", "fstype", "ext4"),
	), t.TempDir(), sysfs)
	for name, want := range map[string]string{"sda": "in_use", "sdb": "in_use", "sdc": "data"} {
		if got := say(disks[name].Verdict); got != want {
			t.Errorf("%s: got %s, want %s", name, got, want)
		}
	}
}

func TestFailures(t *testing.T) {
	for name, lsblk := range map[string]func(context.Context, ...string) ([]byte, error){
		"it fails":         func(context.Context, ...string) ([]byte, error) { return nil, errors.New("no") },
		"nothing":          func(context.Context, ...string) ([]byte, error) { return nil, nil },
		"something else":   func(context.Context, ...string) ([]byte, error) { return []byte(`{}`), nil },
		"it never answers": func(ctx context.Context, _ ...string) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() },
	} {
		if disks, err := (reader{lsblk: lsblk, patience: time.Millisecond}).list(t.Context()); err == nil {
			t.Errorf("%s: got %v", name, disks)
		}
	}
}
