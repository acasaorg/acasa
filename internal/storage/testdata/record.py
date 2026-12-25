"""Records what the lsblk of each supported system says about example disks.

It writes each example as a folder that looks like /sys, /dev and /proc, and
lsblk reads that folder instead of the computer. No disk is opened, and nothing
needs root. Take lsblk and its libraries out of a system's image first.

Usage: python3 record.py <folder with debian-13/lsblk, debian-13/lib and so on>
"""
import json, pathlib, subprocess, sys, tempfile

here = pathlib.Path(__file__).parent
COLUMNS = "NAME,KNAME,PATH,MAJ:MIN,TYPE,SIZE,MODEL,SERIAL,TRAN,ROTA,RM,RO,PTTYPE,PARTTYPE,FSTYPE,LABEL,UUID,MOUNTPOINTS,FSROOTS"
GB = 10**9
LVM, RAID = "e6d6d379-f507-44c2-a23c-238f2a3df928", "a19d880f-05fc-4d3b-a006-743f0f84911e"
LINUX, EFI = "0fc63daf-8483-4772-8e79-3d69d8477de4", "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"
ZFS = "6a898cc3-1dd2-11b2-99a6-080020736631"
BUS = {
    "sata": "pci0000:00/0000:00:17.0/ata{n}/host{n}/target{n}:0:0/{n}:0:0:0",
    "usb": "pci0000:00/0000:00:14.0/usb1/1-{n}/1-{n}:1.0/host{n}/target{n}:0:0/{n}:0:0:0",
    "nvme": "pci0000:00/0000:00:1d.0/0000:03:00.{n}/nvme/nvme{n}",
    "virtio": "pci0000:00/0000:00:0{n}.0/virtio{n}",
    "mmc": "pci0000:00/0000:00:1a.0/mmc_host/mmc{n}/mmc{n}:aaaa",
}


class Machine:
    def __init__(self, root):
        self.root, self.minor, self.disks, self.numbers, self.places = root, 0, 0, {}, {}
        for d in ("sys/block", "sys/dev/block", "sys/class/block", "dev", "proc/self", "etc"):
            (root / d).mkdir(parents=True)
        self.mounts = ["22 1 0:21 / /proc rw - proc proc rw"]
        self.swaps = ["Filename\tType\tSize\tUsed\tPriority"]

    def write(self, file, value):
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(f"{value}\n")

    def device(self, name, place, size, table="", fs="", label="", uuid="", mounts=(), props=(), **files):
        major = 252 if name.startswith(("vd", "dm")) else 259 if name.startswith("nvme") else 9 if name.startswith("md") else 8
        number, self.minor = f"{major}:{self.minor}", self.minor + 1
        d = self.root / "sys/devices" / place
        self.write(d / "dev", number)
        self.write(d / "uevent", f"MAJOR={major}\nMINOR={self.minor - 1}\nDEVNAME={name}")
        self.write(d / "size", size // 512)
        self.write(d / "ro", files.pop("ro", 0))
        for file, value in files.items():
            self.write(d / file.replace("__", "/"), value)
        for sub in ("holders", "slaves"):
            (d / sub).mkdir()
        (self.root / "sys/dev/block" / number).symlink_to(f"../../devices/{place}")
        (self.root / "sys/class/block" / name).symlink_to(f"../../devices/{place}")
        if "partition" not in files:
            (self.root / "sys/block" / name).symlink_to(f"../devices/{place}")
        udev = {"ID_PART_TABLE_TYPE": table, "ID_FS_TYPE": fs, "ID_FS_LABEL_ENC": label, "ID_FS_UUID_ENC": uuid, **dict(props)}
        self.write(self.root / "dev" / (f"mapper/{files['dm__name']}" if "dm__name" in files else name), "\n".join(f"{k}={v}" for k, v in udev.items() if v))
        self.numbers[name], self.places[name] = number, d
        for where in mounts:
            where, _, inside = where.partition("=")
            if where == "[SWAP]":
                self.swaps.append(f"/dev/{name}\tpartition\t1000\t0\t-2")
                continue
            anonymous = "0:35" if fs == "btrfs" else number
            self.mounts.append(f"{30 + len(self.mounts)} 1 {anonymous} {inside or '/'} {where} rw - {fs} /dev/{name} rw")

    def disk(self, name, bus, size, model="", serial="", rota=0, rm=0, parts=(), table="gpt", **more):
        self.disks += 1
        n = self.disks
        place = f"{BUS[bus].format(n=n)}/block/{name}"
        self.device(name, place, size, table=table if parts else "", removable=rm, queue__rotational=rota,
                    props={"ID_MODEL": model, "ID_SERIAL_SHORT": serial, "ID_BUS": "ata" if bus == "sata" else bus}, **more)
        hardware = self.root / "sys/devices" / BUS[bus].format(n=n)
        (self.places[name] / "device").symlink_to(hardware)
        if bus in ("sata", "usb"):
            self.write(self.root / f"sys/class/scsi_host/host{n}/proc_name", "ahci" if bus == "sata" else "uas")
            (self.root / "sys/bus/scsi/devices").mkdir(parents=True, exist_ok=True)
            (self.root / f"sys/bus/scsi/devices/{n}:0:0:0").symlink_to(f"../../../devices/{BUS[bus].format(n=n)}")
        for i, part in enumerate(parts, 1):
            child = f"{name}{'p' if name[-1].isdigit() else ''}{i}"
            kind = part.pop("kind", LINUX)
            self.device(child, f"{place}/{child}", table=table, partition=i, start=2048 * i,
                        props={"ID_PART_ENTRY_TYPE": kind, "ID_PART_ENTRY_SCHEME": table}, **part)

    def on(self, name, members, size, **more):
        """Something that the kernel builds from other devices: RAID, LVM or encryption."""
        self.device(name, f"virtual/block/{name}", size, queue__rotational=0, removable=0, **more)
        for member in members:
            (self.places[member] / "holders" / name).symlink_to(self.places[name])
            (self.places[name] / "slaves" / member).symlink_to(self.places[member])


def nothing(m): pass


def simple(m):
    m.disk("nvme0n1", "nvme", 512 * GB, "Samsung SSD 980 PRO 500GB", "S5GXNX0T123456", parts=[
        dict(size=GB, fs="vfat", uuid="A1B2-C3D4", kind=EFI, mounts=["/boot/efi"]),
        dict(size=500 * GB, fs="ext4", uuid="11111111-0000-4000-8000-000000000001", mounts=["/", "/tmp=/tmp/systemd-private-0a1b-acasad.service-x/tmp", "/var/lib/acasa/core=/var/lib/acasa/core"]),
        dict(size=8 * GB, fs="swap", uuid="11111111-0000-4000-8000-000000000002", mounts=["[SWAP]"])])
    m.disk("sda", "sata", 4000 * GB, "WDC WD40EFRX-68N32N0", "WD-WCC7K0000001", rota=1)
    m.disk("sdb", "usb", 2000 * GB, "Elements 2621", "575833314", rota=1, parts=[
        dict(size=2000 * GB, fs="ntfs", label="Fotografii\\x20vechi", uuid="5E3A0C1D3A0BF0A1")], table="dos")
    m.disk("sdc", "usb", 32 * GB, "Ultra Fit", "", rota=1, rm=1, fs="exfat", label="STICK", uuid="1234-ABCD", mounts=["/media/stick"])
    m.disk("sdd", "usb", 0, "Card Reader", "0001", rota=1, rm=1)
    m.device("zram0", "virtual/block/zram0", 8 * GB, fs="swap", mounts=["[SWAP]"], queue__rotational=0, removable=0)
    m.device("loop0", "virtual/block/loop0", GB, fs="squashfs", mounts=["/snap/core/1"], queue__rotational=0, removable=0, loop__backing_file="/x")


def pools(m):
    u = "22222222-0000-4000-8000-0000000000{:02}"
    m.disk("vda", "virtio", 20 * GB, serial="", rota=1, parts=[dict(size=20 * GB, fs="ext4", uuid=u.format(1), mounts=["/"])])
    def two(first, second, **what):
        for name in (first, second):
            m.disk(name, "sata", 4000 * GB, "ST4000VN008-2DR166", f"ZDH{name.upper()}", rota=1, **{k: v for k, v in what.items()})
    for name in ("sda", "sdb"):  # imported by ZFS, which shows neither a mount nor a holder
        m.disk(name, "sata", 4000 * GB, "ST4000VN008-2DR166", f"ZDH{name.upper()}", rota=1, parts=[
            dict(size=3990 * GB, fs="zfs_member", label="tank", uuid="1234567890123456789", kind=ZFS), dict(size=8 * 1024**2, kind="6a945a3b-1dd2-11b2-99a6-080020736631")])
    two("sdc", "sdd", fs="linux_raid_member", label="nas:0", uuid=u.format(2))
    m.on("md0", ["sdc", "sdd"], 4000 * GB, fs="ext4", uuid=u.format(3), mounts=["/srv/raid"], md__level="raid1")
    two("sde", "sdf", fs="linux_raid_member", label="old:1", uuid=u.format(4))  # not started
    for name, id in (("sdg", 5), ("sdh", 6)):
        m.disk(name, "sata", 2000 * GB, "CT2000MX500SSD1", f"LV{name.upper()}", fs="LVM2_member", uuid=u.format(id))
    m.on("dm-0", ["sdg", "sdh"], 3000 * GB, fs="xfs", uuid=u.format(7), dm__name="vg-media", dm__uuid="LVM-abc")
    m.disk("sdi", "sata", 2000 * GB, "CT2000MX500SSD1", "LUKSLOCKED", fs="crypto_LUKS", uuid=u.format(8))
    m.disk("sdj", "sata", 2000 * GB, "CT2000MX500SSD1", "LUKSOPEN", parts=[dict(size=2000 * GB, fs="crypto_LUKS", uuid=u.format(9))])
    m.on("dm-1", ["sdj1"], 2000 * GB, fs="ext4", uuid=u.format(10), mounts=["/srv/private"], dm__name="private", dm__uuid="CRYPT-LUKS2-abc")
    m.disk("sdk", "sata", 2000 * GB, "CT2000MX500SSD1", "BTRFSA", fs="btrfs", label="media", uuid=u.format(11), mounts=["/srv/media"])
    m.disk("sdl", "sata", 2000 * GB, "CT2000MX500SSD1", "BTRFSB", fs="btrfs", label="media", uuid=u.format(11))
    for name in ("sdm", "sdn"):  # not mounted
        m.disk(name, "sata", 2000 * GB, "CT2000MX500SSD1", f"OFF{name.upper()}", fs="btrfs", label="off", uuid=u.format(12))
    m.disk("sdo", "sata", 2000 * GB, "CT2000MX500SSD1", "CEPH", fs="ceph_bluestore")
    m.disk("sdp", "sata", 2000 * GB, "CT2000MX500SSD1", "BCACHE", fs="bcache", uuid=u.format(13))
    m.disk("sdq", "sata", 2000 * GB, "CT2000MX500SSD1", "RAIDTYPE", parts=[dict(size=2000 * GB, kind=RAID)])
    m.disk("sdr", "sata", 2000 * GB, "CT2000MX500SSD1", "TABLEONLY", table="gpt", parts=[dict(size=2000 * GB)])
    m.disk("sds", "sata", 2000 * GB, "CT2000MX500SSD1", "SINGLE", fs="btrfs", uuid=u.format(14))


def btrfs(m):
    u = "33333333-0000-4000-8000-000000000001"
    m.disk("nvme0n1", "nvme", 1000 * GB, "KINGSTON SNV2S1000G", "50026B7785", parts=[
        dict(size=GB, fs="vfat", uuid="AAAA-BBBB", kind=EFI, mounts=["/boot"]),
        dict(size=999 * GB, fs="btrfs", uuid=u, mounts=["/=/@", "/home=/@home", "/var/tmp=/@tmp/systemd-private-0a1b-acasad.service-x/tmp", "/var/lib/acasa/core=/@/var/lib/acasa/core"])])
    m.disk("nvme1n1", "nvme", 1000 * GB, "KINGSTON SNV2S1000G", "50026B7786", fs="btrfs", uuid=u)


for system in sorted(p.name for p in pathlib.Path(sys.argv[1]).iterdir() if (p / "lsblk").exists()):
    tools = pathlib.Path(sys.argv[1]).resolve() / system
    for example in (nothing, simple, pools, btrfs):
        with tempfile.TemporaryDirectory() as folder:
            m = Machine(pathlib.Path(folder))
            example(m)
            m.write(m.root / "proc/self/mountinfo", "\n".join(m.mounts))
            m.write(m.root / "proc/swaps", "\n".join(m.swaps))
            out = subprocess.run([tools / "lib/ld-linux-x86-64.so.2", "--library-path", tools / "lib", tools / "lsblk",
                "--sysroot", folder, "--json", "--bytes", "--output", COLUMNS], capture_output=True, text=True)
            if out.returncode or out.stderr:
                print(system, example.__name__, out.returncode, out.stderr, file=sys.stderr)
            (here / system).mkdir(exist_ok=True)
            (here / system / f"{example.__name__}.json").write_text(out.stdout)
