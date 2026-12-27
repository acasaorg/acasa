package hostd

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

const plainPasswd = "root:x:0:0:root:/root:/bin/bash\nnobody:x:65534:65534::/:/usr/sbin/nologin\n"

type linuxServer struct {
	*LinuxUsers
	t     *testing.T
	files string // where people have their files
}

func newLinuxServer(t *testing.T) *linuxServer {
	t.Helper()
	dir := t.TempDir()
	s := &linuxServer{t: t, files: filepath.Join(dir, "files")}
	s.LinuxUsers = NewLinuxUsers(filepath.Join(dir, "hostd"), s.files)
	s.homes = filepath.Join(dir, "homes")
	s.passwd, s.group = filepath.Join(dir, "passwd"), filepath.Join(dir, "group")
	s.write(s.passwd, plainPasswd)
	s.write(s.group, "root:x:0:\nnogroup:x:65534:\n")
	if err := os.MkdirAll(s.files, 0o755); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *linuxServer) write(path, text string) {
	s.t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *linuxServer) read(path string) string {
	s.t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		s.t.Fatal(err)
	}
	return string(text)
}

func (s *linuxServer) get(account string) LinuxUser {
	s.t.Helper()
	u, err := s.Get(account)
	if err != nil {
		s.t.Fatal(err)
	}
	return u
}

func (s *linuxServer) remove(names ...string) {
	s.t.Helper()
	for _, name := range names {
		if err := os.Remove(filepath.Join(s.dir, name)); err != nil {
			s.t.Fatal(err)
		}
	}
}

// add does what useradd and groupadd would do.
func (s *linuxServer) add(name, id string) {
	s.t.Helper()
	s.write(s.passwd, s.read(s.passwd)+name+":x:"+id+":"+id+"::/:/usr/sbin/nologin\n")
	s.write(s.group, s.read(s.group)+name+":x:"+id+":\n")
}

// These ranges are in the table of https://systemd.io/UIDS-GIDS/.
func TestLinuxIDsBelongToNobodyElse(t *testing.T) {
	for what, r := range map[string][2]uint32{
		"people": {1000, 60000}, "homed": {60001, 60513}, "containers": {60514, 60577},
		"login screens": {60578, 60705}, "services": {61184, 65519},
	} {
		if firstLinuxID <= r[1] && lastLinuxID >= r[0] {
			t.Errorf("the IDs of acasa overlap with those of %s", what)
		}
	}
	if u := newLinuxServer(t).get(rand.Text()); u.ID != firstLinuxID {
		t.Errorf("the first ID is %d", u.ID)
	}
}

func TestLinuxUserStaysTheSame(t *testing.T) {
	s := newLinuxServer(t)
	a, b := rand.Text(), rand.Text()
	first, second := s.get(a), s.get(b)
	if first.ID == second.ID {
		t.Fatal("two people share an ID")
	}
	s.add(first.Name(), first.number())
	if s.get(a) != first || s.get(b) != second {
		t.Error("an ID changed")
	}
}

func TestLinuxIDIsNeverGivenAgain(t *testing.T) {
	gone, stays, later := rand.Text(), rand.Text(), rand.Text()
	// Each case loses or brings back something, after gone has left the system.
	for name, lose := range map[string]func(s *linuxServer, old string){
		"nothing lost":      func(*linuxServer, string) {},
		"old copy restored": func(s *linuxServer, old string) { s.write(filepath.Join(s.dir, linuxUsersCopy), old) },
		"copy lost":         func(s *linuxServer, _ string) { s.remove(linuxUsersCopy) },
		"copy damaged":      func(s *linuxServer, _ string) { s.write(filepath.Join(s.dir, linuxUsersCopy), "{") },
		"list lost":         func(s *linuxServer, _ string) { s.remove(linuxUsersFile) },
	} {
		t.Run(name, func(t *testing.T) {
			s := newLinuxServer(t)
			kept := s.get(stays)
			old := s.read(filepath.Join(s.dir, linuxUsersCopy))
			used := s.get(gone)
			if err := s.GiveUp(gone); err != nil {
				t.Fatal(err)
			}
			lose(s, old)
			if u := s.get(later); u.ID == used.ID || u.ID == kept.ID {
				t.Errorf("ID %d was given a second time", u.ID)
			}
			if s.get(stays) != kept {
				t.Error("somebody lost their ID")
			}
			if _, err := s.Get(gone); !errors.Is(err, ErrLinuxUserGone) {
				t.Errorf("the deleted account got an ID again: %v", err)
			}
		})
	}
}

func TestLostListIsFoundInTheSystemAndTheFiles(t *testing.T) {
	s := newLinuxServer(t)
	stays := rand.Text()
	kept, owned, grouped, named := s.get(stays), s.get(rand.Text()), s.get(rand.Text()), s.get(rand.Text())
	s.add(kept.Name(), kept.number())

	// Three people are gone from the system. One still owns a file, one is only
	// its group, and one is only named in the access list of a folder.
	file, folder := filepath.Join(s.files, "a", "file"), filepath.Join(s.files, "b")
	for _, dir := range []string{filepath.Dir(file), folder} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s.write(file, "")
	defer func(before func(fs.FileInfo) (uint32, uint32)) { fileOwner = before }(fileOwner)
	realOwner := fileOwner
	fileOwner = func(info fs.FileInfo) (uint32, uint32) {
		if info.Name() == "file" {
			return owned.ID, grouped.ID
		}
		return realOwner(info)
	}
	acl := []byte{2, 0, 0, 0}
	for _, e := range [][3]uint32{{1, 7, ^uint32(0)}, {2, 7, named.ID}, {4, 5, ^uint32(0)}, {0x10, 7, ^uint32(0)}, {0x20, 5, ^uint32(0)}} {
		acl = binary.LittleEndian.AppendUint16(acl, uint16(e[0]))
		acl = binary.LittleEndian.AppendUint16(acl, uint16(e[1]))
		acl = binary.LittleEndian.AppendUint32(acl, e[2])
	}
	if err := unix.Lsetxattr(folder, "system.posix_acl_default", acl, 0); err != nil {
		t.Skipf("this disk has no access lists: %v", err)
	}

	s.remove(linuxUsersFile, linuxUsersCopy)
	next := s.get(rand.Text())
	if slices.Contains([]uint32{kept.ID, owned.ID, grouped.ID, named.ID}, next.ID) {
		t.Errorf("ID %d was given a second time", next.ID)
	}
	if s.get(stays) != kept {
		t.Error("somebody lost their ID")
	}
	// What was found is saved, also in the copy, and stays after the files are gone.
	if err := errors.Join(os.RemoveAll(s.files), os.Mkdir(s.files, 0o755)); err != nil {
		t.Fatal(err)
	}
	s.remove(linuxUsersFile)
	if u := s.get(rand.Text()); slices.Contains([]uint32{owned.ID, grouped.ID, named.ID}, u.ID) {
		t.Errorf("ID %d was given a second time", u.ID)
	}
}

func TestLostListWaitsForMissingDisk(t *testing.T) {
	s := newLinuxServer(t)
	if err := os.Remove(s.files); err != nil {
		t.Fatal(err)
	}
	if u, err := s.Get(rand.Text()); err == nil {
		t.Errorf("gave ID %d without knowing what the missing disk holds", u.ID)
	}
}

func TestLinuxUsersRefuseWhatDoesNotMatch(t *testing.T) {
	account := rand.Text()
	for name, change := range map[string]func(s *linuxServer, u LinuxUser){
		"somebody else has the ID": func(s *linuxServer, u LinuxUser) { s.add("maria", u.number()) },
		"a group has the ID": func(s *linuxServer, u LinuxUser) {
			s.write(s.group, s.read(s.group)+"family:x:"+u.number()+":\n")
		},
		"the user has another ID":       func(s *linuxServer, u LinuxUser) { s.add(u.Name(), "61000") },
		"the user has an ID of a login": func(s *linuxServer, u LinuxUser) { s.add(u.Name(), "1000") },
		"the copy of another server": func(s *linuxServer, _ LinuxUser) {
			s.write(filepath.Join(s.dir, linuxUsersCopy), strings.ReplaceAll(s.read(filepath.Join(s.dir, linuxUsersCopy)), account, rand.Text()))
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newLinuxServer(t)
			change(s, s.get(account))
			for _, who := range []string{account, rand.Text()} {
				if u, err := s.Get(who); !errors.Is(err, ErrLinuxUsersDisagree) {
					t.Errorf("Get returned %d and %v", u.ID, err)
				}
			}
		})
	}
	for name, text := range map[string]string{
		"not JSON": "{", "another format": `{"format":2,"people":{}}`,
		"an ID outside": `{"format":1,"people":{"` + account + `":{"id":1000}}}`,
		"an ID twice":   `{"format":1,"people":{"` + account + `":{"id":60706},"` + rand.Text() + `":{"id":60706}}}`,
		"no account":    `{"format":1,"people":{"root":{"id":60706}}}`,
	} {
		t.Run("damaged list: "+name, func(t *testing.T) {
			s := newLinuxServer(t)
			s.get(account)
			s.write(filepath.Join(s.dir, linuxUsersFile), text)
			if u, err := s.Get(rand.Text()); err == nil {
				t.Errorf("gave ID %d with a damaged list", u.ID)
			}
		})
	}
	t.Run("damaged copy and no list", func(t *testing.T) {
		s := newLinuxServer(t)
		s.get(account)
		s.remove(linuxUsersFile)
		s.write(filepath.Join(s.dir, linuxUsersCopy), "{")
		if u, err := s.Get(rand.Text()); err == nil {
			t.Errorf("gave ID %d without a list", u.ID)
		}
	})
	t.Run("damaged system file", func(t *testing.T) {
		s := newLinuxServer(t)
		s.write(s.passwd, "root:x\n")
		if _, err := s.Get(account); err == nil {
			t.Error("gave an ID without knowing the users of the system")
		}
	})
}

func TestLinuxIDIsSavedBeforeItIsUsed(t *testing.T) {
	s := newLinuxServer(t)
	defer func(before func(string) error) { syncFolder = before }(syncFolder)
	syncFolder = func(string) error { return errors.New("the disk is broken") }
	if u, err := s.Get(rand.Text()); err == nil {
		t.Errorf("gave ID %d, which a power cut would forget", u.ID)
	}
}

func TestLinuxIDsSkipOthersAndEnd(t *testing.T) {
	s := newLinuxServer(t)
	s.add("somebody", "60706")
	s.write(s.passwd, s.read(s.passwd)+"+::::::\n# a remark\n")
	if u := s.get(rand.Text()); u.ID != 60707 {
		t.Errorf("got ID %d", u.ID)
	}
	list := savedLinuxUsers{Format: fileFormat, People: map[string]savedLinuxUser{}}
	for id := uint32(firstLinuxID); id <= lastLinuxID; id++ {
		if id != 60706 {
			list.People[rand.Text()] = savedLinuxUser{ID: id, Gone: true}
		}
	}
	s.remove(linuxUsersCopy)
	if err := replaceJSON(filepath.Join(s.dir, linuxUsersFile), list); err != nil {
		t.Fatal(err)
	}
	if u, err := s.Get(rand.Text()); !errors.Is(err, ErrNoLinuxIDs) {
		t.Errorf("Get returned %d and %v", u.ID, err)
	}
}

func TestLinuxUserArguments(t *testing.T) {
	account := strings.Repeat("AZ", 13)
	u := LinuxUser{Account: account, ID: 60706}
	if n := len(u.Name()); n > 31 {
		t.Errorf("systemd refuses a name with %d characters", n)
	}
	user := "--uid 60706 --gid 60706 --no-user-group --home-dir /var/lib/acasa/users/ac-azazazazazazazazazazazazaz " +
		"--no-create-home --shell /usr/sbin/nologin -- ac-azazazazazazazazazazazazaz"
	if got := strings.Join(u.UserAddArgs(), " "); got != user {
		t.Errorf("useradd gets %s", got)
	}
	if got := strings.Join(u.GroupAddArgs(), " "); got != "--gid 60706 -- ac-azazazazazazazazazazazazaz" {
		t.Errorf("groupadd gets %s", got)
	}
	for _, bad := range []string{"", "--root=/tmp", strings.ToLower(account), account + "A"} {
		if _, err := newLinuxServer(t).Get(bad); err == nil {
			t.Errorf("%q was taken as an account", bad)
		}
	}
}
