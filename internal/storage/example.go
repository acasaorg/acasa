package storage

import "context"

// Example answers like List, for a server that doesn't exist. Development and the
// tests of the web interface use it, so that they never show a real computer.
func Example(context.Context) ([]Disk, error) {
	const gb = 1_000_000_000
	disk := func(name, model, serial, connection string, size int64, v Verdict, contents ...Filesystem) Disk {
		return Disk{Name: name, Model: model, Serial: serial, Connection: connection, Size: size, Verdict: v, Contents: contents}
	}
	return []Disk{
		disk("nvme0n1", "Samsung SSD 980 PRO 500GB", "EXAMPLE1", "nvme", 500*gb, Verdict{Use: System}, Filesystem{Type: "vfat"}, Filesystem{Type: "ext4"}),
		disk("sda", "WDC WD40EFRX-68N32N0", "EXAMPLE2", "sata", 4000*gb, Verdict{Use: Pool, Pool: "zfs"}, Filesystem{Type: "zfs_member", Label: "tank"}),
		disk("sdb", "WDC WD40EFRX-68N32N0", "EXAMPLE3", "sata", 4000*gb, Verdict{Use: Pool, Pool: "zfs"}, Filesystem{Type: "zfs_member", Label: "tank"}),
		disk("sdc", "ST2000DM008-2FR102", "EXAMPLE4", "sata", 2000*gb, Verdict{Use: InUse}, Filesystem{Type: "ext4", Label: "media"}),
		disk("sdd", "CT2000MX500SSD1", "EXAMPLE5", "sata", 2000*gb, Verdict{Use: InUse, Unclear: true}),
		disk("sde", "Elements 2621", "EXAMPLE6", "usb", 2000*gb, Verdict{Use: Data}, Filesystem{Type: "ntfs", Label: "Fotografii vechi"}),
		disk("sdf", "ST4000VN008-2DR166", "EXAMPLE7", "sata", 4000*gb, Verdict{Use: NothingFound}),
	}, nil
}
