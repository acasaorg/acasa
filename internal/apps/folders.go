package apps

import (
	"path"
	"regexp"
	"strings"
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
