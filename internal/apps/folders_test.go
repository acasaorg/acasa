package apps

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckFolders(t *testing.T) {
	// The app folder holds one real folder, a file and two links.
	folder := filepath.Join(t.TempDir(), "some-app")
	must(t, os.MkdirAll(filepath.Join(folder, "db"), 0o700))
	must(t, os.WriteFile(filepath.Join(folder, "file"), nil, 0o600))
	must(t, os.Symlink("/etc", filepath.Join(folder, "link")))
	must(t, os.Symlink("/nothing", filepath.Join(folder, "link-to-nothing")))
	must(t, os.Symlink(folder, folder+"-link"))
	open := folder + "-open"
	must(t, os.MkdirAll(filepath.Join(open, "db"), 0o700))
	must(t, os.Chmod(open, 0o770)) //nolint:gosec // the mistake that has to be found

	for _, c := range []struct{ name, folder, data, want string }{
		{"a real folder", folder, "db", ""},
		{"a data folder that became a link", folder, "link", "folder"},
		{"a link to nothing", folder, "link-to-nothing", "folder"},
		{"a file in place of a folder", folder, "file", "folder"},
		{"a missing data folder", folder, "other", "folder"},
		{"a way out", folder, "..", "folder"},
		{"a missing app folder", folder + "-missing", "db", "folder"},
		{"an app folder that is a link", folder + "-link", "db", "folder"},
		{"an app folder that others can change", open, "db", "folder"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := CheckFolders(App{Folder: c.folder, Data: []string{c.data}}); code(err) != c.want {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
