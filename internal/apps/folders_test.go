package apps

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckFolders(t *testing.T) {
	// The app folder holds one real folder, a file and two links.
	top := filepath.Join(t.TempDir(), "top")
	folder := filepath.Join(top, "apps", "some-app")
	must(t, os.MkdirAll(filepath.Join(folder, "db"), 0o700))
	must(t, os.WriteFile(filepath.Join(folder, "file"), nil, 0o600))
	must(t, os.Symlink("/etc", filepath.Join(folder, "link")))
	must(t, os.Symlink("/nothing", filepath.Join(folder, "link-to-nothing")))
	must(t, os.Symlink(folder, folder+"-link"))
	must(t, os.Symlink(filepath.Join(top, "apps"), filepath.Join(top, "apps-link")))
	// with makes another app folder, and gives one folder of its path other rights.
	with := func(name, changed string, rights os.FileMode) string {
		folder := filepath.Join(top, name, "apps", "some-app")
		must(t, os.MkdirAll(filepath.Join(folder, "db"), 0o700))
		must(t, os.Chmod(filepath.Join(top, name, changed), rights))
		return folder
	}
	me := uint32(os.Getuid()) //nolint:gosec // never negative on Linux

	for _, c := range []struct {
		name, folder, data, want string
		owner                    uint32
	}{
		{"a real folder", folder, "db", "", me},
		{"a folder above that everybody can enter", with("a", "apps", 0o755), "db", "", me},
		{"a data folder that became a link", folder, "link", "folder", me},
		{"a link to nothing", folder, "link-to-nothing", "folder", me},
		{"a file in place of a folder", folder, "file", "folder", me},
		{"a missing data folder", folder, "other", "folder", me},
		{"a way out", folder, "..", "folder", me},
		{"a file in place of the app folder", filepath.Join(folder, "file"), "db", "folder", me},
		{"a missing app folder", folder + "-missing", "db", "folder", me},
		{"a part of a path", "some-app", "db", "folder", me},
		{"a way back through a link", top + "/apps-link/../apps/some-app", "db", "folder", me},
		{"an app folder that is a link", folder + "-link", "db", "folder", me},
		{"a link above the app folder", filepath.Join(top, "apps-link", "some-app"), "db", "folder", me},
		{"an app folder of somebody else", folder, "db", "folder", me + 1},
		{"an app folder that a group can change", with("b", "apps/some-app", 0o720), "db", "folder", me},
		{"an app folder that everybody can enter", with("c", "apps/some-app", 0o701), "db", "folder", me},
		{"a folder above that a group can change", with("d", "apps", 0o770), "db", "folder", me},
		{"a folder far above that everybody can change", with("e", "", 0o777), "db", "folder", me},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := checkFolders(App{Folder: c.folder, Data: []string{c.data}}, top, c.owner); code(err) != c.want {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}

	// The real one starts at the top of the server, which belongs to root. It stops
	// long before the app folder: at /tmp, which everybody can change, or at a folder
	// of somebody else.
	err := CheckFolders(App{Folder: folder, Data: []string{"db"}})
	if code(err) != "folder" || strings.Contains(err.Error(), top) || strings.Contains(err.Error(), `"/"`) {
		t.Errorf("got %v", err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
