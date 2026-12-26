package files

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

// accessList lets user 1 read and write, as setfacl would.
func accessList() []byte {
	list := binary.LittleEndian.AppendUint32(nil, 2)
	for _, e := range [][3]uint32{{1, 7, ^uint32(0)}, {2, 6, 1}, {4, 0, ^uint32(0)}, {16, 6, ^uint32(0)}, {32, 0, ^uint32(0)}} {
		list = binary.LittleEndian.AppendUint16(list, uint16(e[0]))
		list = binary.LittleEndian.AppendUint16(list, uint16(e[1]))
		list = binary.LittleEndian.AppendUint32(list, e[2])
	}
	return list
}

// Whoever may write in the shared folder can put something else in the place of acasa's own folders.
func TestTheTrashAndUploadsTrustNoFolder(t *testing.T) {
	uid := strconv.Itoa(os.Geteuid())
	withList := func(t *testing.T, name string) {
		t.Helper()
		if err := unix.Setxattr(name, "system.posix_acl_access", accessList(), 0); err != nil {
			t.Skipf("no access lists here: %v", err)
		}
		must(t, os.Chmod(name, 0o700)) // so that only the list tells
	}
	for name, c := range map[string]struct {
		prepare func(t *testing.T, base string)
		want    *Error
	}{
		"as acasa-hostd makes them": {func(t *testing.T, base string) {
			must(t, os.Chmod(base, 0o755))
			must(t, os.Mkdir(base+"/"+uid, 0o700))
		}, nil},
		"the group may write": {func(t *testing.T, base string) { must(t, os.Chmod(base, 0o770)) }, ErrNotPossible},
		"everybody may write": {func(t *testing.T, base string) { must(t, os.Chmod(base, 0o777|os.ModeSticky)) }, ErrNotPossible},
		"a list on it":        {withList, ErrNotPossible},
		"others may enter": {func(t *testing.T, base string) {
			must(t, os.Mkdir(base+"/"+uid, 0o700))
			must(t, os.Chmod(base+"/"+uid, 0o710))
		}, ErrNotPossible},
		"a list on the inner one": {func(t *testing.T, base string) {
			must(t, os.Mkdir(base+"/"+uid, 0o700))
			withList(t, base+"/"+uid)
		}, ErrNotPossible},
		"a link": {func(t *testing.T, base string) {
			must(t, os.Mkdir(base+"/real", 0o700))
			must(t, os.Symlink("real", base+"/"+uid))
		}, ErrNotPossible},
		"a file": {func(t *testing.T, base string) { write(t, base+"/"+uid, "") }, ErrNotPossible},
	} {
		t.Run(name, func(t *testing.T) {
			tr, dir := tree(t)
			write(t, dir+"/photo", "x")
			for _, base := range []string{trashDirName, uploadsDirName} {
				must(t, os.Mkdir(filepath.Join(dir, base), 0o700))
				c.prepare(t, filepath.Join(dir, base))
			}
			_, trashed := tr.Trash(t.Context(), "photo")
			_, created := tr.CreateUpload(t.Context(), "new", 1)
			if c.want == nil {
				must(t, trashed)
				must(t, created)
				return
			}
			wants(t, "trash", trashed, c.want)
			wants(t, "upload", created, c.want)
			reads(t, dir+"/photo", "x")
		})
	}
}

// The file is there. What is missing is acasa's own folder, in a folder that isn't this person's alone.
func TestAMissingFolderOfAcasaSaysSo(t *testing.T) {
	tr, dir := tree(t)
	write(t, dir+"/photo", "x")
	must(t, os.Chmod(dir, 0o770|os.ModeSetgid))
	_, err := tr.Trash(t.Context(), "photo")
	wants(t, "trash", err, ErrNotSetUp)
	_, err = tr.CreateUpload(t.Context(), "new", 1)
	wants(t, "upload", err, ErrNotSetUp)
	if items, _, err := tr.ListTrash(t.Context(), ""); err != nil || len(items) != 0 {
		t.Errorf("list: %v, %v", items, err)
	}
	reads(t, dir+"/photo", "x")
}
