package hostd

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// The numbers for the Linux users of people. systemd leaves them free: the ones
// below belong to its home folders, containers and login screens (60001 to
// 60705), the ones above to services with a temporary user (61184 to 65519).
// See https://systemd.io/UIDS-GIDS/. Changing them would leave files behind that
// belong to nobody.
const (
	firstLinuxID = 60706
	lastLinuxID  = 61183
)

const (
	// linuxUsersFile stays on this server. It is never copied or restored, so
	// an older copy of the other one can't bring an ID back.
	linuxUsersFile = "linux-users.json"
	// linuxUsersCopy is in the folder that a backup holds, for a new server.
	linuxUsersCopy = "state/linux-users.json"

	linuxHomes = "/var/lib/acasa/users"
	noLogin    = "/usr/sbin/nologin"
	// A name has at most 31 characters for systemd, and an account ID has 26.
	linuxNamePrefix = "ac-"
)

// Errors of LinuxUsers.
var (
	// ErrLinuxUsersDisagree means that two sources name different people for
	// one ID, or different IDs for one person. Going on could give somebody the
	// files of somebody else.
	ErrLinuxUsersDisagree = errors.New("the Linux users on this server don't match what acasa knows")
	// ErrLinuxUserGone means that the person was deleted. Their ID stays theirs.
	ErrLinuxUserGone = errors.New("this account's Linux user was given up")
	// ErrNoLinuxIDs means that every ID was given once.
	ErrNoLinuxIDs = errors.New("no ID for another Linux user is left")
)

// LinuxUser is the Linux user of one account. The group has the same name and ID.
type LinuxUser struct {
	Account string
	ID      uint32
}

// Name contains the whole account ID, so it can't collide, and the system's own
// list of users says whose ID it is.
func (u LinuxUser) Name() string { return linuxNamePrefix + strings.ToLower(u.Account) }

// Home is where the worker of this person starts.
func (u LinuxUser) Home() string { return linuxHomes + "/" + u.Name() }

// Socket is the unit that starts the worker.
func (u LinuxUser) Socket() string { return "acasa-filed@" + u.Name() + ".socket" }

// GroupAddArgs are the arguments for groupadd, which comes before useradd.
func (u LinuxUser) GroupAddArgs() []string {
	return []string{"--gid", u.number(), "--", u.Name()}
}

// UserAddArgs are the arguments for useradd.
func (u LinuxUser) UserAddArgs() []string {
	return []string{
		"--uid", u.number(), "--gid", u.number(), "--no-user-group",
		"--home-dir", u.Home(), "--no-create-home", "--shell", noLogin, "--", u.Name(),
	}
}

func (u LinuxUser) number() string { return strconv.FormatUint(uint64(u.ID), 10) }

// savedLinuxUsers is the content of both files. Nothing ever leaves it.
type savedLinuxUsers struct {
	Format int                       `json:"format"`
	People map[string]savedLinuxUser `json:"people"` // by account ID
	// Found are IDs that files belonged to when the list was lost.
	Found []uint32 `json:"found,omitempty"`
}

type savedLinuxUser struct {
	ID   uint32 `json:"id"`
	Gone bool   `json:"gone,omitempty"`
}

func (l savedLinuxUsers) check() error {
	if l.Format != fileFormat {
		return fmt.Errorf("format %d, this version knows %d", l.Format, fileFormat)
	}
	owners := map[uint32]bool{}
	for account, p := range l.People {
		if !accountID.MatchString(account) || !ourLinuxID(p.ID) || owners[p.ID] {
			return errors.New("a damaged or doubled entry")
		}
		owners[p.ID] = true
	}
	return nil
}

func ourLinuxID(id uint32) bool { return id >= firstLinuxID && id <= lastLinuxID }

// LinuxUsers gives every account with files a Linux user of its own. It is the
// only place that chooses such an ID, and never chooses one twice: files of a
// deleted person may still be somewhere, also in a backup or on a disk that is
// not connected.
type LinuxUsers struct {
	dir     string
	homes   string
	folders []string
	passwd  string
	group   string

	mu sync.Mutex
}

// NewLinuxUsers uses the files in dir. folders are all that hold files of
// people. They are searched for IDs when the list on this server is missing.
func NewLinuxUsers(dir string, folders ...string) *LinuxUsers {
	return &LinuxUsers{dir: dir, homes: linuxHomes, folders: folders, passwd: "/etc/passwd", group: "/etc/group"}
}

// Get returns the Linux user of an account, and chooses the ID the first time.
// The ID is saved before anybody learns it.
func (l *LinuxUsers) Get(account string) (LinuxUser, error) {
	if !accountID.MatchString(account) {
		return LinuxUser{}, errBadAccount()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	list, system, err := l.load()
	if err != nil {
		return LinuxUser{}, err
	}
	if p, ok := list.People[account]; ok {
		if p.Gone {
			return LinuxUser{}, ErrLinuxUserGone
		}
		return LinuxUser{Account: account, ID: p.ID}, nil
	}
	taken := map[uint32]bool{}
	for _, id := range list.Found {
		taken[id] = true
	}
	for _, p := range list.People {
		taken[p.ID] = true
	}
	for id := uint32(firstLinuxID); id <= lastLinuxID; id++ {
		if taken[id] || len(system.names[id]) > 0 {
			continue
		}
		list.People[account] = savedLinuxUser{ID: id}
		if err := l.save(list); err != nil {
			return LinuxUser{}, err
		}
		return LinuxUser{Account: account, ID: id}, nil
	}
	return LinuxUser{}, ErrNoLinuxIDs
}

// GiveUp is for a deleted account. Nobody gets its ID again, not even the same
// account.
func (l *LinuxUsers) GiveUp(account string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	list, _, err := l.load()
	if err != nil {
		return err
	}
	p, ok := list.People[account]
	if !ok || p.Gone {
		return nil
	}
	p.Gone = true
	list.People[account] = p
	return l.save(list)
}

// load puts together everything that knows about IDs. It reads the files each
// time, because the users of the system can change at any time.
func (l *LinuxUsers) load() (savedLinuxUsers, systemUsers, error) {
	system, err := l.readSystem()
	if err != nil {
		return savedLinuxUsers{}, system, err
	}
	list, err := readLinuxUsers(filepath.Join(l.dir, linuxUsersFile))
	lost := errors.Is(err, fs.ErrNotExist)
	if err != nil && !lost {
		return savedLinuxUsers{}, system, err
	}
	older, err := readLinuxUsers(filepath.Join(l.dir, linuxUsersCopy))
	switch {
	case err == nil || errors.Is(err, fs.ErrNotExist):
	case lost:
		return savedLinuxUsers{}, system, err
	default: // the next save replaces it
		slog.Warn("the copy of the Linux users for backups is damaged", "error", err)
	}

	changed := lost
	add := func(account string, p savedLinuxUser) error {
		for other, known := range list.People {
			if (other == account) != (known.ID == p.ID) {
				return fmt.Errorf("%w: ID %d is of account %s, ID %d of account %s", ErrLinuxUsersDisagree, known.ID, other, p.ID, account)
			}
		}
		if _, ok := list.People[account]; !ok {
			list.People[account], changed = p, true
		}
		return nil
	}
	for account, p := range older.People {
		if err := add(account, p); err != nil {
			return list, system, err
		}
	}
	for account, id := range system.people {
		if !ourLinuxID(id) {
			return list, system, fmt.Errorf("%w: %s has ID %d", ErrLinuxUsersDisagree, LinuxUser{Account: account}.Name(), id)
		}
		if err := add(account, savedLinuxUser{ID: id}); err != nil {
			return list, system, err
		}
	}
	for account, p := range list.People {
		name := LinuxUser{Account: account}.Name()
		if i := slices.IndexFunc(system.names[p.ID], func(n string) bool { return n != name }); i >= 0 {
			return list, system, fmt.Errorf("%w: ID %d is of account %s, but %q has it", ErrLinuxUsersDisagree, p.ID, account, system.names[p.ID][i])
		}
	}
	list.Found = append(list.Found, older.Found...)
	if lost {
		// People who came after the copy was made are only visible in their files.
		found, err := l.owners()
		if err != nil {
			return list, system, fmt.Errorf("the list of Linux users is missing, and the files can't say which IDs were given: %w", err)
		}
		list.Found = append(list.Found, found...)
	}
	slices.Sort(list.Found)
	list.Found = slices.Compact(list.Found)
	if changed {
		return list, system, l.save(list)
	}
	return list, system, nil
}

// save writes the list of this server first. A crash before the second file
// only leaves an older copy for backups.
func (l *LinuxUsers) save(list savedLinuxUsers) error {
	if err := list.check(); err != nil {
		return err
	}
	for _, name := range []string{linuxUsersFile, linuxUsersCopy} {
		path := filepath.Join(l.dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := replaceJSON(path, list); err != nil {
			return err
		}
		// replaceJSON only warns about this. An ID must not be used before.
		if err := syncFolder(filepath.Dir(path)); err != nil {
			return err
		}
	}
	return nil
}

func readLinuxUsers(path string) (savedLinuxUsers, error) {
	var list savedLinuxUsers
	err := readJSON(path, &list)
	if err == nil {
		err = list.check()
	}
	if err != nil {
		return savedLinuxUsers{People: map[string]savedLinuxUser{}, Format: fileFormat}, fmt.Errorf("read %s: %w", path, err)
	}
	if list.People == nil {
		list.People = map[string]savedLinuxUser{}
	}
	return list, nil
}

// systemUsers is what /etc/passwd and /etc/group say.
type systemUsers struct {
	names  map[uint32][]string // every user and group of an ID
	people map[string]uint32   // the ones that acasa made, by account ID
}

var linuxName = regexp.MustCompile(`^` + linuxNamePrefix + `[a-z2-7]{26}$`)

func (l *LinuxUsers) readSystem() (systemUsers, error) {
	s := systemUsers{names: map[uint32][]string{}, people: map[string]uint32{}}
	for path, fields := range map[string]int{l.passwd: 7, l.group: 4} {
		text, err := os.ReadFile(path) //nolint:gosec // one of two fixed names
		if err != nil {
			return s, err
		}
		for line := range strings.Lines(string(text)) {
			line = strings.TrimSpace(line)
			// A plus or minus asks another service for names, and holds no ID.
			if line == "" || strings.ContainsAny(line[:1], "#+-") {
				continue
			}
			f := strings.Split(line, ":")
			if len(f) != fields {
				return s, fmt.Errorf("%s has a line that can't be read", path)
			}
			id, err := strconv.ParseUint(f[2], 10, 32)
			if err != nil {
				return s, fmt.Errorf("%s has an ID that can't be read", path)
			}
			s.names[uint32(id)] = append(s.names[uint32(id)], f[0])
			if !linuxName.MatchString(f[0]) {
				continue
			}
			account := strings.ToUpper(strings.TrimPrefix(f[0], linuxNamePrefix))
			if known, ok := s.people[account]; ok && known != uint32(id) {
				return s, fmt.Errorf("%w: %s has the IDs %d and %d", ErrLinuxUsersDisagree, f[0], known, id)
			}
			s.people[account] = uint32(id)
		}
	}
	return s, nil
}

// owners searches all folders for our IDs: owners, groups and access lists. It
// follows no links. A folder that isn't there may be a disk that isn't
// connected, so nobody can say what it holds.
func (l *LinuxUsers) owners() ([]uint32, error) {
	found := map[uint32]bool{}
	note := func(id uint32) {
		if ourLinuxID(id) {
			found[id] = true
		}
	}
	for _, folder := range append([]string{l.homes}, l.folders...) {
		err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
			// The homes are on the disk of the system, and missing on a new one.
			if errors.Is(err, fs.ErrNotExist) && (path != folder || path == l.homes) {
				return nil
			}
			if err != nil {
				return err
			}
			info, err := d.Info()
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			user, group := fileOwner(info)
			note(user)
			note(group)
			for _, name := range []string{"system.posix_acl_access", "system.posix_acl_default"} {
				if err := listedIDs(path, name, note); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return slices.Sorted(maps.Keys(found)), nil
}

// fileOwner is a variable, because a test can't give files to other people.
var fileOwner = func(info fs.FileInfo) (user, group uint32) {
	st := info.Sys().(*syscall.Stat_t) // always, on Linux
	return st.Uid, st.Gid
}

// listedIDs reads one access list: 4 bytes for the version, then 8 for each
// entry, of which the last 4 are the ID of a named user or group.
func listedIDs(path, name string, note func(uint32)) error {
	list := make([]byte, 64<<10) // the most that Linux stores
	n, err := unix.Lgetxattr(path, name, list)
	switch {
	case errors.Is(err, unix.ENODATA), errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.ENOENT):
		return nil
	case err != nil:
		return fmt.Errorf("read the access list of %s: %w", path, err)
	}
	for entry := range slices.Chunk(list[min(4, n):n], 8) {
		if len(entry) == 8 {
			note(binary.LittleEndian.Uint32(entry[4:]))
		}
	}
	return nil
}
