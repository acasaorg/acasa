package vm

import (
	"encoding/json"
	"strings"
	"testing"
)

// zfsLabels writes what blkid looks for on a disk of ZFS, because the systems come
// without ZFS itself: a description of the pool and the marks of its uberblocks,
// in all four labels. Older versions read only the marks, newer ones the description.
const zfsLabels = `
import struct, sys
def number(name, value): return pair(name, struct.pack(">IIQ", 8, 1, value))
def text(name, value): return pair(name, struct.pack(">III", 9, 1, len(value)) + value + bytes(-len(value) % 4))
def pair(name, value):
    body = struct.pack(">I", len(name)) + name + bytes(-len(name) % 4) + value
    return struct.pack(">II", len(body) + 8, len(body) + 8) + body
pool = bytes([1, 1, 0, 0]) + struct.pack(">II", 0, 1) + number(b"version", 5000) + text(b"name", b"tank") \
    + number(b"state", 0) + number(b"txg", 4) + number(b"pool_guid", 1234567) + number(b"guid", 7654321) + bytes(8)
disk = open(sys.argv[1], "r+b")
size = disk.seek(0, 2)
for label in (0, 256 << 10, size - (512 << 10), size - (256 << 10)):
    disk.seek(label + (16 << 10))
    disk.write(pool)
    for i in range(128):
        disk.seek(label + (128 << 10) + i * 1024)
        disk.write(struct.pack("<QQQQQ", 0x00bab10c, 5000, i + 1, 0, 1))
`

// TestDisks looks at disks through the installed acasad, with the few rights that
// it has on a real server.
func TestDisks(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		sizes := make([]int64, 11)
		for i := range sizes {
			sizes[i] = 1 << 30
		}
		m := boot(t, system, sizes...)
		m.put("../../dist/acasa-linux-amd64.tar.gz", "/root/acasa.tar.gz")
		m.run("tar -C /root -xzf /root/acasa.tar.gz")
		m.run("cat > /root/zfs.py <<'EOF'" + zfsLabels + "EOF")

		// A stable name for each disk, because the system gives out the others.
		const at = "/dev/disk/by-id/virtio-extra"
		want := map[string]string{"extra0": "nothing_found"}
		prepare := func(serial, use, script string) {
			t.Helper()
			m.run("d=" + strings.Replace(at, "extra", serial, 1) + "; " + script)
			want[serial] = use
		}
		prepare("extra1", "data", "mkfs.ext4 -q $d")
		prepare("extra2", "in_use", "mkfs.ext4 -q $d; mkdir -p /home/photos; mount $d /home/photos") // systemd hides it from acasad
		prepare("extra3", "pool zfs", "python3 /root/zfs.py $d")
		prepare("extra4", "in_use", "mkswap $d; swapon $d")
		prepare("extra5", "in_use unclear", `printf 'label: gpt\n,\n' | sfdisk --quiet $d`)
		prepare("extra6", "in_use unclear", `printf 'label: gpt\n' | sfdisk --quiet $d`)
		prepare("extra7", "pool zfs", `printf 'label: gpt\ntype=6A898CC3-1DD2-11B2-99A6-080020736631\n' | sfdisk --quiet $d`)
		prepare("extra8", "in_use", "echo 0 $(blockdev --getsz $d) linear $d 0 | dmsetup create held")
		// Contradicting signatures. udev writes down nothing, so this disk of a pool
		// looks like a new one. That is why nobody may call it empty.
		prepare("extra9", "nothing_found", "mkfs.ext4 -q $d; python3 /root/zfs.py $d")
		prepare("extra10", "data", "mkfs.vfat $d")
		m.run("udevadm trigger --settle --subsystem-match=block; udevadm settle")

		const name, phrase = "Ana", "seven quiet windows at night"
		code := codeIn(t, m.run(install))
		if got := m.send("setup", "code", code, "name", name, "password", phrase); got != "200" {
			t.Fatalf("setup answers %s", got)
		}
		// The system itself writes to extra2, which is mounted, and to extra4, its swap.
		sums := "sync; for d in " + at + "?*; do case $d in *-part*|*extra2|*extra4) ;; *) sha256sum $(readlink -f $d);; esac; done"
		before := m.run(sums)
		m.run("curl -sS --max-time 10 -c /root/cookies -o /dev/null http://127.0.0.1/api/v1/session -H 'Content-Type: application/json' --data " +
			quote(`{"name": "`+name+`", "password": "`+phrase+`"}`))
		var answer struct {
			Disks []struct {
				Serial, Use, Pool string
				Unclear           bool
				Size              int64 `json:"size_bytes"`
			}
		}
		raw := m.run("curl -sS --max-time 20 -b /root/cookies http://127.0.0.1/api/v1/disks")
		must(t, json.Unmarshal([]byte(raw), &answer))
		got, running := map[string]string{}, 0
		for _, d := range answer.Disks {
			use := d.Use
			if d.Pool != "" {
				use += " " + d.Pool
			}
			if d.Unclear {
				use += " unclear"
			}
			if use == "system" {
				running++
				continue
			}
			got[d.Serial] = use
			if d.Size != 1<<30 {
				t.Errorf("%s has %d bytes", d.Serial, d.Size)
			}
		}
		for serial, use := range want {
			if got[serial] != use {
				t.Errorf("%s: got %q, want %q", serial, got[serial], use)
			}
		}
		if running != 1 || len(got) != len(want) {
			t.Errorf("%d system disks, and %d others in %s", running, len(got), raw)
		}
		if after := m.run(sums); after != before {
			t.Errorf("looking changed a disk:\n%s\n%s", before, after)
		}
		if t.Failed() {
			t.Log(raw)
			t.Log(m.run("lsblk --output NAME,TYPE,SERIAL,TRAN,PTTYPE,PARTTYPE,FSTYPE,MOUNTPOINTS; ls /sys/fs/ext4; for d in " + at + "3 " + at + "9; do blkid -p $d || true; done"))
		}
	})
}
