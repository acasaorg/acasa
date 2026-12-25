// Package storage says what the disks of the server are used for. It only looks.
//
// Whoever trusts its answer may erase a disk one day, so a doubt always counts as
// "in use". docs/architecture/storage.md explains the rules.
package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/acasaorg/acasa/internal/platform"
)

// Use is what a disk is used for.
type Use string

// The uses, from the weakest to the strongest. The strongest one on a disk counts.
const (
	// NothingFound is not a promise that the disk is empty. Without root, a disk
	// with contradicting signatures or read errors looks the same.
	NothingFound Use = "nothing_found"
	Data         Use = "data"   // files that nobody uses right now, as far as acasad sees
	InUse        Use = "in_use" // also whenever something is unclear
	Pool         Use = "pool"   // belongs to something that another system manages
	System       Use = "system" // the server runs from it
)

var strength = []Use{NothingFound, Data, InUse, Pool, System}

// Disk is one disk of the server.
type Disk struct {
	Name       string // such as sda. It can be another one after a restart
	Model      string
	Serial     string
	Connection string // sata, usb, nvme and so on
	Size       int64
	ReadOnly   bool
	Contents   []Filesystem
	Verdict
}

// Filesystem is something that was recognised on a disk.
type Filesystem struct{ Type, Label string }

// Verdict is what a disk is used for, and how sure that is.
type Verdict struct {
	Use     Use
	Unclear bool   // only with InUse: it counts as used because nobody can tell
	Pool    string // only with Pool: zfs, mdadm, lvm, luks, bcache, ceph or btrfs
}

// and keeps the stronger of two verdicts.
func (v Verdict) and(w Verdict) Verdict {
	switch d := slices.Index(strength, w.Use) - slices.Index(strength, v.Use); {
	case d > 0:
		return w
	case d == 0 && v.Unclear && !w.Unclear:
		return w
	}
	return v
}

var unclear = Verdict{Use: InUse, Unclear: true}

// columns are what lsblk is asked for. A device that lacks one is unclear.
var columns = []string{
	"NAME", "KNAME", "MAJ:MIN", "TYPE", "SIZE", "MODEL", "SERIAL", "TRAN", "RM", "RO",
	"PTTYPE", "PARTTYPE", "FSTYPE", "LABEL", "UUID", "MOUNTPOINTS",
}

// device is a disk, a partition, or something that the kernel builds from them.
type device struct {
	Name, KName, Type, Model, Serial, Tran string
	Number                                 string `json:"maj:min"`
	Size                                   int64
	RM, RO                                 bool
	PTType, PartType, FSType, Label, UUID  string
	MountPoints                            []string
	Children                               []device

	incomplete bool
}

// UnmarshalJSON notices when lsblk left something out.
func (d *device) UnmarshalJSON(raw []byte) error {
	type plain device
	if err := json.Unmarshal(raw, (*plain)(d)); err != nil {
		return err
	}
	var has map[string]json.RawMessage
	if err := json.Unmarshal(raw, &has); err != nil {
		return err
	}
	for _, c := range columns {
		if _, ok := has[strings.ToLower(c)]; !ok {
			d.incomplete = true
		}
	}
	// Some versions write [null] when nothing is mounted.
	d.MountPoints = slices.DeleteFunc(d.MountPoints, func(m string) bool { return m == "" })
	return nil
}

// each visits a device and everything on it.
func (d *device) each(visit func(*device)) {
	visit(d)
	for i := range d.Children {
		d.Children[i].each(visit)
	}
}

// reader knows where to look. Tests look elsewhere.
type reader struct {
	lsblk    func(ctx context.Context, columns ...string) ([]byte, error)
	udev     string // what udev knows about each device
	sysfs    string // the file systems that the kernel has open
	class    string // what the kernel says about each device
	mounts   string // the mounts that this program sees
	patience time.Duration
}

// List reads which disks the server has, and what each is used for.
func List(ctx context.Context) ([]Disk, error) {
	return reader{lsblk: platform.Lsblk, udev: "/run/udev/data", sysfs: "/sys/fs", class: "/sys/class/block", mounts: "/proc/self/mountinfo", patience: 10 * time.Second}.list(ctx)
}

func (r reader) list(ctx context.Context) ([]Disk, error) {
	ctx, stop := context.WithTimeout(ctx, r.patience)
	defer stop()
	raw, err := r.lsblk(ctx, columns...)
	if err != nil {
		return nil, err
	}
	var answer struct{ BlockDevices *[]device }
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, fmt.Errorf("lsblk: %w", err)
	}
	if answer.BlockDevices == nil {
		return nil, fmt.Errorf("lsblk: an answer without blockdevices")
	}
	devices := *answer.BlockDevices
	s := survey{
		open: r.openFilesystems(),
		examined: func(d *device) bool {
			_, err := os.Stat(filepath.Join(r.udev, "b"+d.Number))
			return d.Number != "" && err == nil
		},
		local: func(d *device) bool {
			if d.Tran != "nvme" {
				return slices.Contains(connections, d.Tran)
			}
			// lsblk also says nvme for a disk in another computer.
			transport, _ := os.ReadFile(filepath.Join(r.class, d.KName, "device/transport"))
			return strings.TrimSpace(string(transport)) == "pcie"
		},
	}
	mounted, err := r.mountinfo()
	if err != nil {
		return nil, err
	}
	for i := range devices {
		r.addHolders(&devices[i], mounted)
	}
	s.group(devices)

	var disks []Disk
	for i := range devices {
		d := &devices[i]
		if hidden(d) {
			continue
		}
		disk := Disk{
			Name: d.Name, Model: d.Model, Serial: d.Serial, Connection: d.Tran, Size: d.Size, ReadOnly: d.RO,
			Verdict: s.judge(d),
		}
		d.each(func(d *device) {
			if d.FSType != "" {
				f := Filesystem{Type: d.FSType, Label: d.Label}
				if !slices.Contains(disk.Contents, f) {
					disk.Contents = append(disk.Contents, f)
				}
			}
		})
		disks = append(disks, disk)
	}
	slices.SortFunc(disks, func(a, b Disk) int { return strings.Compare(a.Name, b.Name) })
	return disks, nil
}

// holder is the type of a device that lsblk didn't mention.
const holder = "holder"

// addHolders adds what the kernel builds from a device and lsblk leaves out. LVM,
// LUKS and everything else of the device mapper is missing in its answer when
// /dev/mapper can't be seen, and systemd hides /dev from acasad.
func (r reader) addHolders(d *device, mounted map[string][]string) {
	entries, err := os.ReadDir(filepath.Join(r.class, d.KName, "holders"))
	if err != nil || d.KName == "" {
		d.incomplete = true
	}
	for _, e := range entries {
		name := e.Name()
		if slices.ContainsFunc(d.Children, func(c device) bool { return c.KName == name }) {
			continue
		}
		read := func(file string) string {
			text, _ := os.ReadFile(filepath.Join(r.class, name, file)) //nolint:gosec // the kernel gives the name
			return strings.TrimSpace(string(text))
		}
		child := device{Name: name, KName: name, Type: holder, Number: read("dev")}
		child.MountPoints = slices.Concat(mounted[child.Number], mounted["/dev/mapper/"+read("dm/name")])
		d.Children = append(d.Children, child)
	}
	for i := range d.Children {
		r.addHolders(&d.Children[i], mounted)
	}
}

// mountinfo says where each device is mounted, by its number and by its path.
// Btrfs has a number of its own, so there only the path helps.
func (r reader) mountinfo() (map[string][]string, error) {
	text, err := os.ReadFile(r.mounts)
	if err != nil {
		return nil, err
	}
	mounted := map[string][]string{}
	for line := range strings.Lines(string(text)) {
		about, source, _ := strings.Cut(line, " - ")
		a, b := strings.Fields(about), strings.Fields(source)
		if len(a) < 5 || len(b) < 2 {
			continue
		}
		mounted[a[2]] = append(mounted[a[2]], a[4])
		mounted[b[1]] = append(mounted[b[1]], a[4])
	}
	return mounted, nil
}

// openFilesystems asks the kernel which file systems are mounted anywhere. systemd
// hides mounts below /home from acasad, but not these. Only some kinds are here, all
// by device, and Btrfs also by UUID.
func (r reader) openFilesystems() map[string]bool {
	open := map[string]bool{}
	for _, kind := range []string{"ext4", "xfs", "f2fs", "btrfs"} {
		entries, _ := filepath.Glob(filepath.Join(r.sysfs, kind, "*"))
		// udev knows no UUID for a disk that it couldn't read, but the kernel its name.
		devices, _ := filepath.Glob(filepath.Join(r.sysfs, kind, "*/devices/*"))
		for _, path := range slices.Concat(entries, devices) {
			open[filepath.Base(path)] = true
		}
	}
	return open
}

var inMemory = regexp.MustCompile(`^(zram|ram)\d+$`)

// hidden is for what isn't a disk to a person: files that look like one, memory,
// CD drives, and a card reader without a card. A USB disk of zero bytes that isn't
// removable is broken, and stays.
func hidden(d *device) bool {
	return d.Type == "loop" || d.Type == "rom" || inMemory.MatchString(d.KName) ||
		!d.incomplete && d.Size == 0 && d.RM && d.Tran == "usb" && len(d.Children) == 0
}

// survey is what is known about all disks together.
type survey struct {
	open     map[string]bool
	examined func(*device) bool // by udev
	local    func(*device) bool // connected in a way that no other computer shares
	// btrfs has every file system by its UUID, because each disk of one has the same,
	// and only one of them says where it is mounted.
	btrfs map[string]*btrfs
}

type btrfs struct {
	devices map[string]bool
	verdict Verdict // of its mounts
}

func (s *survey) group(devices []device) {
	s.btrfs = map[string]*btrfs{}
	for i := range devices {
		devices[i].each(func(d *device) {
			if d.FSType != "btrfs" {
				return
			}
			g := s.btrfs[d.UUID]
			if g == nil {
				g = &btrfs{devices: map[string]bool{}, verdict: Verdict{Use: NothingFound}}
				s.btrfs[d.UUID] = g
			}
			g.devices[d.KName] = true
			g.verdict = g.verdict.and(s.mounts(d))
		})
	}
}

// ownedBy says who manages what blkid calls a member of something.
var ownedBy = map[string]string{
	"zfs_member":        "zfs",
	"linux_raid_member": "mdadm",
	"LVM1_member":       "lvm",
	"LVM2_member":       "lvm",
	"crypto_LUKS":       "luks",
	"bcache":            "bcache",
	"ceph_bluestore":    "ceph",
}

// typeOwnedBy is the same for the type in the partition table. It still says so
// when the signature inside the partition can't be read.
var typeOwnedBy = map[string]string{
	"6a898cc3-1dd2-11b2-99a6-080020736631": "zfs",
	"a19d880f-05fc-4d3b-a006-743f0f84911e": "mdadm",
	"0xfd":                                 "mdadm",
	"e6d6d379-f507-44c2-a23c-238f2a3df928": "lvm",
	"0x8e":                                 "lvm",
	"ca7d7ccb-63ed-4c53-861c-1742536059cc": "luks",
	"4fbd7e29-9d25-41b8-afd0-062c0ceff05d": "ceph",
}

// filesystems hold files and nothing else. Everything that isn't here is unclear.
var filesystems = []string{
	"apfs", "BitLocker", "btrfs", "exfat", "ext2", "ext3", "ext4", "f2fs", "hfs", "hfsplus",
	"iso9660", "jfs", "ntfs", "reiserfs", "squashfs", "udf", "vfat", "xfs",
}

// noFilesystem are partitions that never have a file system: the reserved one of
// Windows, the one for old boot loaders, and the frame around more partitions.
var noFilesystem = []string{
	"e3c9e316-0b5c-4db8-817d-f92df00215ae", "21686148-6449-6e6f-744e-656564454649", "0x5", "0xf", "0x85",
}

// Only for these can "nothing found" mean something. Other machines can use a disk
// on the network, and other programs make disks that are none.
var (
	hardware    = regexp.MustCompile(`^(sd[a-z]+|vd[a-z]+|nvme\d+n\d+|mmcblk\d+)$`)
	connections = []string{"ata", "mmc", "sas", "sata", "usb", "virtio"}
)

// judge finds the strongest use of a device and of everything on it.
func (s *survey) judge(d *device) Verdict {
	v := s.contents(d).and(s.mounts(d))
	if d.incomplete {
		v = v.and(unclear)
	}
	for i := range d.Children {
		child := &d.Children[i]
		if child.Type != "part" {
			v = v.and(Verdict{Use: InUse}) // the kernel builds something from this device
		}
		v = v.and(s.judge(child))
	}
	return v
}

// contents judges by what is written on one device itself.
func (s *survey) contents(d *device) Verdict {
	owner := ownedBy[d.FSType]
	if owner == "" && d.Type == "part" {
		owner = typeOwnedBy[strings.ToLower(d.PartType)]
	}
	group := s.btrfs[d.UUID]
	switch {
	case owner != "":
		return Verdict{Use: Pool, Pool: owner}
	case d.FSType == "btrfs" && d.UUID == "":
		return unclear
	case d.FSType == "btrfs" && len(group.devices) > 1:
		return Verdict{Use: Pool, Pool: "btrfs"}.and(group.verdict)
	case d.FSType == "swap":
		return Verdict{Use: InUse}
	case slices.Contains(filesystems, d.FSType):
		return Verdict{Use: Data}
	case d.FSType != "":
		return unclear
	case d.Type == "part" && slices.Contains(noFilesystem, strings.ToLower(d.PartType)):
		return Verdict{Use: Data}
	case d.Type == "disk" && d.PTType != "" && len(d.Children) > 0:
		return Verdict{Use: Data} // the partitions say more
	case d.Type == "disk" && d.PTType == "" && len(d.Children) == 0 && d.Size > 0 &&
		hardware.MatchString(d.KName) && s.local(d) && s.examined(d):
		return Verdict{Use: NothingFound}
	}
	return unclear
}

// mounts judges by where one device is mounted.
func (s *survey) mounts(d *device) Verdict {
	v := Verdict{Use: NothingFound}
	if s.open[d.KName] || d.FSType == "btrfs" && s.open[d.UUID] {
		v = Verdict{Use: InUse}
	}
	for _, m := range d.MountPoints {
		v = v.and(Verdict{Use: InUse})
		top, _, _ := strings.Cut(strings.TrimPrefix(m, "/"), "/")
		if slices.Contains([]string{"", "boot", "efi", "etc", "usr", "var"}, top) {
			v = Verdict{Use: System}
		}
	}
	return v
}
