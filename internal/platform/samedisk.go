package platform

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// SameDisk says whether two folders are on the same disk, so that both are lost
// with it. Linux can't always tell, for example for a folder on another
// computer. Then the answer is no.
func SameDisk(a, b string) bool {
	text, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	return sameDisk(string(text), "/sys/class/block", a, b)
}

func sameDisk(mounts, class, a, b string) bool {
	x, y := disksOf(mounts, class, a), disksOf(mounts, class, b)
	return slices.ContainsFunc(x, func(disk string) bool { return slices.Contains(y, disk) })
}

// disksOf returns the disks below the file system of a folder. There is more
// than one below a RAID.
func disksOf(mounts, class, folder string) []string {
	best, source := "", ""
	for line := range strings.Lines(mounts) {
		about, from, _ := strings.Cut(line, " - ")
		x, y := strings.Fields(about), strings.Fields(from)
		if len(x) < 5 || len(y) < 2 {
			continue
		}
		at := octal.Replace(x[4])
		if (at == "/" || folder == at || strings.HasPrefix(folder, at+"/")) && len(at) >= len(best) {
			best, source = at, octal.Replace(y[1])
		}
	}
	if !strings.HasPrefix(source, "/dev/") {
		return nil
	}
	if path, err := filepath.EvalSymlinks(source); err == nil { // such as /dev/mapper/home
		source = path
	}
	return below(class, filepath.Base(source), 0)
}

// octal is how Linux writes a space in the path of a mount.
var octal = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

func below(class, name string, depth int) []string {
	parts, _ := os.ReadDir(filepath.Join(class, name, "slaves"))
	if len(parts) == 0 || depth > 8 {
		if _, err := os.Stat(filepath.Join(class, name, "partition")); err == nil {
			// The link leads to .../block/sda/sda1.
			if path, err := filepath.EvalSymlinks(filepath.Join(class, name)); err == nil {
				name = filepath.Base(filepath.Dir(path))
			}
		}
		return []string{name}
	}
	var all []string
	for _, p := range parts {
		all = append(all, below(class, p.Name(), depth+1)...)
	}
	return all
}
