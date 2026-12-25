package apps

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

var plainPath = regexp.MustCompile(`^(/[A-Za-z0-9_-][A-Za-z0-9._-]*){2,}$`)

// checkFolder is a net under acasa-hostd, which chooses the folder. Nothing in
// the path may mean something to YAML or Compose.
func checkFolder(folder string) error {
	if !plainPath.MatchString(folder) || path.Clean(folder) != folder {
		return refuse("app", "%q can't be the folder of an app", folder)
	}
	switch top := strings.Split(folder, "/"); top[1] {
	case "bin", "boot", "dev", "etc", "lib", "lib32", "lib64", "proc", "root", "run", "sbin", "sys", "tmp", "usr":
		return refuse("app", "%q belongs to the system", folder)
	case "var":
		if top[2] != "lib" || len(top) < 5 { // /var/lib/acasa/… is ours
			return refuse("app", "%q belongs to the system", folder)
		}
	}
	return nil
}

// CheckFolders has to pass before every start of an app. Docker follows links, and
// looks a folder up again each time. The folders must be real ones, in a folder
// where only root can swap them. Whatever is above that belongs to acasa-hostd.
func CheckFolders(app App) error {
	top, err := os.Lstat(app.Folder)
	if err != nil {
		return missing(app.Folder, err)
	}
	owner, ok := top.Sys().(*syscall.Stat_t)
	if !top.IsDir() || !ok || int(owner.Uid) != os.Geteuid() || top.Mode().Perm()&0o022 != 0 {
		return refuse("folder", "others can change %q", app.Folder)
	}
	for _, name := range app.Data {
		if !dataName.MatchString(name) {
			return refuse("folder", "%q can't be a data folder", name)
		}
		folder := filepath.Join(app.Folder, name)
		found, err := os.Lstat(folder)
		if err != nil {
			return missing(folder, err)
		}
		if !found.IsDir() {
			return refuse("folder", "%q isn't a real folder", folder)
		}
	}
	return nil
}

func missing(folder string, err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return refuse("folder", "%q is missing", folder)
	}
	return err
}
