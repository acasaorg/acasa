package vm

import "testing"

func TestDisks(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := boot(t, system, 1<<30, 1<<30, 1<<30, 1<<30)
		out, _ := m.try(`id; command -v mkfs.ext4 mkfs.btrfs mkfs.xfs mkfs.vfat mdadm pvcreate cryptsetup zpool sfdisk python3 make-bcache || true
ls -ld /run/udev/data; ls -l /run/udev/data | head -5; ls /sys/fs
mkfs.ext4 -q /dev/vdb; mkfs.ext4 -q /dev/vdc
python3 - <<'P'
import struct
f=open("/dev/vdc","r+b"); size=1<<30
for base in (0, 262144, size-524288, size-262144):
    for i in range(8,64):
        f.seek(base+131072+i*1024); f.write(struct.pack("<QQQQQ",0x00bab10c,5000,i,0,1))
f.close()
P
udevadm trigger --settle /dev/vdb /dev/vdc /dev/vdd || udevadm settle
mkdir -p /home/disk; mount /dev/vdb /home/disk
C=NAME,KNAME,MAJ:MIN,TYPE,SIZE,TRAN,SERIAL,PTTYPE,PARTTYPE,FSTYPE,MOUNTPOINTS
blkid -p /dev/vdc || echo "blkid rc $?"
wipefs --no-act /dev/vdc
echo ROOT; lsblk -o $C
echo TESTER; runuser -u tester -- lsblk -o $C
cat /run/udev/data/b*:16 | head -20; echo; cat /run/udev/data/b*:32 | head -30
echo SANDBOX; systemd-run --quiet --wait --pipe -p User=tester -p ProtectSystem=strict -p PrivateDevices=yes -p PrivateTmp=yes -p ProtectHome=yes -p ProtectProc=invisible -p ProtectKernelTunables=yes -p ProtectControlGroups=yes -p NoNewPrivileges=yes -p RestrictNamespaces=yes -p MemoryDenyWriteExecute=yes -p SystemCallFilter=@system-service -p "CapabilityBoundingSet=" bash -c "lsblk -o $C; ls /sys/fs/ext4 /run/udev/data | head -20" 2>&1`)
		t.Log("\n" + out)
	})
}
