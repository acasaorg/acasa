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
	if strings.HasPrefix(folder, "/var/lib/acasa/apps/") { // the only place in /var
		return nil
	}
	top, _, _ := strings.Cut(folder[1:], "/")
	switch top {
	case "bin", "boot", "dev", "etc", "lib", "lib32", "lib64", "proc", "root", "run", "sbin", "sys", "tmp", "usr", "var":
		return refuse("app", "%q belongs to the system", folder)
	}
	return nil
}

// CheckFolders has to pass before every start of an app. Docker follows links, and
// looks a folder up again each time. So the folders must be real ones, and only root
// may be able to swap them or any folder above.
func CheckFolders(app App) error { return checkFolders(app, "/", 0) }

// checkFolders looks at every folder from top to those of the app. Tests can't use
// the real top, because they don't run as root.
func checkFolders(app App, top string, owner uint32) error {
	if !filepath.IsAbs(app.Folder) || filepath.Clean(app.Folder) != app.Folder {
		return refuse("folder", "%q isn't a plain path from the top", app.Folder)
	}
	if err := checkAbove(filepath.Dir(app.Folder), top, owner); err != nil {
		return err
	}
	// Nobody else may even look inside. A container can leave a program there that
	// runs with the rights of root.
	if err := onlyOwner(app.Folder, owner, 0o077); err != nil {
		return err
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

func checkAbove(folder, top string, owner uint32) error {
	if folder != top && folder != "/" {
		if err := checkAbove(filepath.Dir(folder), top, owner); err != nil {
			return err
		}
	}
	return onlyOwner(folder, owner, 0o022)
}

// onlyOwner refuses a link, a folder of somebody else, and these rights for others.
func onlyOwner(folder string, owner uint32, rights fs.FileMode) error {
	found, err := os.Lstat(folder)
	if err != nil {
		return missing(folder, err)
	}
	stat, ok := found.Sys().(*syscall.Stat_t)
	if !found.IsDir() || !ok || stat.Uid != owner || found.Mode().Perm()&rights != 0 {
		return refuse("folder", "%q has to be a real folder of root, without the rights %03o for others", folder, rights)
	}
	return nil
}

func missing(folder string, err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return refuse("folder", "%q is missing", folder)
	}
	return err
}
