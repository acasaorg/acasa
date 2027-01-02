package platform

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSameDisk(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	class := filepath.Join(root, "class")
	for _, folder := range []string{"block/sda/sda1", "block/sda/sda2", "block/sdb/sdb1", "block/sdc", "virtual/dm-0/slaves/sda2", "class"} {
		if err := os.MkdirAll(filepath.Join(root, folder), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, at := range map[string]string{"sda": "block/sda", "sda1": "block/sda/sda1", "sda2": "block/sda/sda2", "sdb1": "block/sdb/sdb1", "sdc": "block/sdc", "dm-0": "virtual/dm-0"} {
		if err := os.Symlink(filepath.Join(root, at), filepath.Join(class, name)); err != nil {
			t.Fatal(err)
		}
		if name[len(name)-1] == '1' || name == "sda2" {
			if err := os.WriteFile(filepath.Join(root, at, "partition"), []byte("1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	const mounts = `1 0 8:1 / / rw - ext4 /dev/sda1 rw
2 1 253:0 / /home rw - ext4 /dev/dm-0 rw
3 1 8:17 / /mnt/back\040up rw shared:1 - ext4 /dev/sdb1 rw
4 1 0:50 / /mnt/net rw - nfs4 nas:/x rw
5 1 8:32 / /mnt/whole rw - ext4 /dev/sdc rw
`
	for _, c := range []struct {
		folder string
		same   bool
	}{
		{"/srv/backups", true},
		{"/home/backups", true},
		{"/mnt/back up/acasa", false},
		{"/mnt/back", true},
		{"/mnt/net/acasa", false},
		{"/mnt/whole", false},
	} {
		if got := sameDisk(mounts, class, "/var/lib/acasa", c.folder); got != c.same {
			t.Errorf("%s: %v", c.folder, got)
		}
	}
}
