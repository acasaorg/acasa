// Package access implements per-account folder authorization (deny by
// default for members) and reserved monotonic Linux UID/GID allocation for
// socket-activated acasa-filed users.
//
// Root-boundary rule (docs/architecture/root-boundary.md):
//   - LinuxUserAllocator, AllocatorState, UserAddArgs, and GroupAddArgs belong
//     exclusively inside acasa-hostd. acasad sends only account_id and never
//     chooses UIDs, usernames, home paths, or useradd arguments for acasa-hostd.
//
// See docs/architecture/accounts.md and docs/design/2026-12-24-access-and-linux-users.md.
package access

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const (
	// AllowedMinUID and AllowedMaxUID bound the systemd-safe Linux UID/GID
	// window: strictly above Debian/Ubuntu regular users (1000..59999) and
	// systemd-homed (60001..60513), and strictly below systemd DynamicUser
	// (61184..65519).
	AllowedMinUID uint32 = 60514
	// AllowedMaxUID is the inclusive upper bound below systemd DynamicUser.
	AllowedMaxUID uint32 = 61183

	// DefaultMinUID and DefaultMaxUID define acasa's default reserved Linux
	// UID/GID range inside AllowedMinUID..AllowedMaxUID.
	DefaultMinUID uint32 = 60600
	// DefaultMaxUID is the inclusive upper bound of acasa's default UID/GID range.
	DefaultMaxUID uint32 = 61099

	// NoLoginShell is the mandatory non-interactive shell for acasa file users.
	NoLoginShell = "/usr/sbin/nologin"

	// UserHomeRoot is the parent directory under /var/lib/acasa for user homes.
	UserHomeRoot = "/var/lib/acasa/users"

	maxFolderPathLen   = 512
	maxFolderSegLen    = 255 // Linux NAME_MAX
	maxFoldersPerUsr   = 256
	maxLinuxUserLen    = 32
	maxSystemFileLineB = 4 * 1024 * 1024 // 4 MiB line cap for /etc/passwd & /etc/group
)

var (
	// ErrForbidden is returned when a non-admin or restricted account attempts an admin-only action.
	ErrForbidden = errors.New("admin role is required for this action")
	// ErrInvalidAccountID is returned for malformed account IDs.
	ErrInvalidAccountID = errors.New("invalid account ID")
	// ErrInvalidFolder is returned for invalid, traversing, non-NFC, or internal .acasa* folder paths.
	ErrInvalidFolder = errors.New("invalid folder path")
	// ErrInvalidPermission is returned for unknown folder permission modes.
	ErrInvalidPermission = errors.New("invalid folder permission")
	// ErrNoFreeUIDs is returned when the reserved Linux UID/GID range is exhausted.
	ErrNoFreeUIDs = errors.New("no free UIDs available in the reserved acasa range")
	// ErrInvalidUIDRange is returned when a configured UID range is unsafe or inverted.
	ErrInvalidUIDRange = errors.New("invalid reserved UID range")
	// ErrInvalidUserSpec is returned when a LinuxUserSpec fails safety validation.
	ErrInvalidUserSpec = errors.New("invalid Linux user spec")
	// ErrInvalidSystemFile is returned when /etc/passwd or /etc/group cannot be safely parsed.
	ErrInvalidSystemFile = errors.New("invalid system account file")
	// ErrGrantLimitReached is returned when a member exceeds per-account grant caps.
	ErrGrantLimitReached = errors.New("per-account access grant limit reached")

	// Matches crypto/rand.Text() account IDs used by internal/accounts and internal/hostd.
	accountIDRe = regexp.MustCompile(`^[A-Z2-7]{26}$`)
	linuxUserRe = regexp.MustCompile(`^acasa-u-[a-z0-9]+(-[a-z0-9]+)*$`)
)

// Role mirrors acasa's two account roles ("admin" and "member"). Kept local to
// internal/accounts/access to avoid import cycles if internal/accounts imports
// this subpackage.
type Role string

const (
	// RoleAdmin grants full server administration and access to all apps and folders.
	RoleAdmin Role = "admin"
	// RoleMember denies all apps and folders by default until explicitly granted by an admin.
	RoleMember Role = "member"
)

// FolderPerm is the access level granted on a folder path.
type FolderPerm string

const (
	// PermNone denies access.
	PermNone FolderPerm = ""
	// PermRead grants read/browse/download access.
	PermRead FolderPerm = "read"
	// PermWrite grants read plus upload/rename/trash access.
	PermWrite FolderPerm = "write"
)

// AccountInfo describes the minimal account facts needed for folder rights.
type AccountInfo struct {
	ID                 string
	Role               Role
	MustChangePassword bool
}

// FolderGrant records one folder permission granted to a member account.
type FolderGrant struct {
	Path string     `json:"path"`
	Perm FolderPerm `json:"perm"`
}

// Policy stores per-account folder grants with deny-by-default
// semantics for members, strict path-segment boundaries, and longest-prefix
// specificity for overlapping folder grants.
type Policy struct {
	mu      sync.RWMutex
	folders map[string]map[string]FolderPerm // accountID -> folderPath -> perm
}

// NewPolicy creates an empty deny-by-default authorization policy.
func NewPolicy() *Policy {
	return &Policy{
		folders: make(map[string]map[string]FolderPerm),
	}
}

// GrantFolder grants accountID read or write access to a clean relative NFC
// folder path inside acasa's data root (rejecting traversal and internal
// .acasa* paths).
func (p *Policy) GrantFolder(actor AccountInfo, accountID, folderPath string, perm FolderPerm) error {
	if err := validateAdminActor(actor); err != nil {
		return err
	}
	if err := validateAccountID(accountID); err != nil {
		return err
	}
	if perm != PermRead && perm != PermWrite {
		return fmt.Errorf("%w: %q", ErrInvalidPermission, perm)
	}
	if err := ValidateFolderPath(folderPath); err != nil {
		return err
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.folders[accountID] == nil {
		p.folders[accountID] = make(map[string]FolderPerm)
	}
	if _, exists := p.folders[accountID][folderPath]; !exists && len(p.folders[accountID]) >= maxFoldersPerUsr {
		return ErrGrantLimitReached
	}
	p.folders[accountID][folderPath] = perm
	return nil
}

// RevokeFolder removes folderPath from accountID's folder grants. Validates
// accountID and folderPath so unnormalized inputs like "photos/" never silently
// leave "photos" granted.
func (p *Policy) RevokeFolder(actor AccountInfo, accountID, folderPath string) error {
	if err := validateAdminActor(actor); err != nil {
		return err
	}
	if err := validateAccountID(accountID); err != nil {
		return err
	}
	if err := ValidateFolderPath(folderPath); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if m, ok := p.folders[accountID]; ok {
		delete(m, folderPath)
		if len(m) == 0 {
			delete(p.folders, accountID)
		}
	}
	return nil
}

// ClearAccount removes all folder grants for accountID. Call on account
// deletion and on role promotion/demotion so stale grants never resurface.
func (p *Policy) ClearAccount(actor AccountInfo, accountID string) error {
	if err := validateAdminActor(actor); err != nil {
		return err
	}
	if err := validateAccountID(accountID); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.folders, accountID)
	return nil
}

// FolderPermission returns the effective permission of acct on targetPath,
// using strict path-segment boundaries and longest-prefix specificity:
//   - Granting "photos" NEVER matches "photos-private".
//   - Hidden .acasa* internal paths are always denied.
//   - Overlapping grants resolve by deepest matching path, so "shared" (write)
//   - "shared/archive" (read) restricts "shared/archive/*" to PermRead, and
//     "photos" (read) + "photos/holiday" (write) allows PermWrite under holiday.
func (p *Policy) FolderPermission(acct AccountInfo, targetPath string) FolderPerm {
	if err := validateAccountID(acct.ID); err != nil {
		return PermNone
	}
	if acct.MustChangePassword {
		return PermNone
	}
	if err := ValidateFolderPath(targetPath); err != nil {
		return PermNone
	}
	if acct.Role == RoleAdmin {
		return PermWrite
	}
	if acct.Role != RoleMember {
		return PermNone
	}

	p.mu.RLock()
	defer p.mu.RUnlock()
	best := PermNone
	bestLen := -1
	for granted, perm := range p.folders[acct.ID] {
		if pathMatchesGrant(targetPath, granted) && len(granted) > bestLen {
			best = perm
			bestLen = len(granted)
		}
	}
	return best
}

// CanAccessFolder reports whether acct has at least need (PermRead or PermWrite) on targetPath.
func (p *Policy) CanAccessFolder(acct AccountInfo, targetPath string, need FolderPerm) bool {
	if need != PermRead && need != PermWrite {
		return false
	}
	got := p.FolderPermission(acct, targetPath)
	if need == PermRead {
		return got == PermRead || got == PermWrite
	}
	return got == PermWrite
}

// FolderGrants returns all explicit folder grants for accountID sorted by path.
func (p *Policy) FolderGrants(accountID string) []FolderGrant {
	if err := validateAccountID(accountID); err != nil {
		return nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	m := p.folders[accountID]
	out := make([]FolderGrant, 0, len(m))
	for k, v := range m {
		out = append(out, FolderGrant{Path: k, Perm: v})
	}
	slices.SortFunc(out, func(a, b FolderGrant) int {
		return strings.Compare(a.Path, b.Path)
	})
	return out
}

// ValidateFolderPath checks that rel is a clean, NFC-normalized relative POSIX
// path inside the data root with no traversal, no leading/trailing slashes, no
// non-printable/BiDi chars, no leading/trailing segment whitespace or trailing
// dots, segment lengths <= 255 bytes, and no internal .acasa* segments.
// Paths are POSIX case-sensitive.
func ValidateFolderPath(rel string) error {
	if rel == "" || rel == "." || len(rel) > maxFolderPathLen || strings.ContainsAny(rel, "\\\x00") || !utf8.ValidString(rel) || !fs.ValidPath(rel) || !norm.NFC.IsNormalString(rel) {
		return ErrInvalidFolder
	}
	for _, r := range rel {
		if !unicode.IsPrint(r) || unicode.Is(unicode.Cf, r) {
			return ErrInvalidFolder
		}
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || len(seg) > maxFolderSegLen || seg != strings.TrimSpace(seg) || strings.HasSuffix(seg, ".") || strings.HasPrefix(strings.ToLower(seg), ".acasa") {
			return ErrInvalidFolder
		}
	}
	return nil
}

func pathMatchesGrant(target, grant string) bool {
	return target == grant || strings.HasPrefix(target, grant+"/")
}

// ---- Reserved Linux User & UID/GID Allocator (acasa-hostd ONLY) ----

// LinuxUserSpec describes the Linux user/group created by acasa-hostd for an
// account with file access, along with its socket-activated acasa-filed unit.
type LinuxUserSpec struct {
	AccountID  string `json:"account_id"`
	Username   string `json:"username"`
	UID        uint32 `json:"uid"`
	GID        uint32 `json:"gid"`
	HomeDir    string `json:"home_dir"`
	Shell      string `json:"shell"`
	SocketUnit string `json:"socket_unit"`
}

// Validate checks every field of LinuxUserSpec against acasa's safety invariants
// before passing arguments to groupadd/useradd or loading persisted state.
func (u LinuxUserSpec) Validate() error {
	if err := validateAccountID(u.AccountID); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidUserSpec, err)
	}
	if len(u.Username) > maxLinuxUserLen || !linuxUserRe.MatchString(u.Username) {
		return fmt.Errorf("%w: invalid username %q", ErrInvalidUserSpec, u.Username)
	}
	if u.UID < AllowedMinUID || u.UID > AllowedMaxUID || u.GID != u.UID {
		return fmt.Errorf("%w: uid=%d gid=%d outside %d..%d or mismatched", ErrInvalidUserSpec, u.UID, u.GID, AllowedMinUID, AllowedMaxUID)
	}
	if u.HomeDir != UserHomeRoot+"/"+u.Username {
		return fmt.Errorf("%w: unexpected home dir %q", ErrInvalidUserSpec, u.HomeDir)
	}
	if u.Shell != NoLoginShell {
		return fmt.Errorf("%w: shell must be %s", ErrInvalidUserSpec, NoLoginShell)
	}
	if u.SocketUnit != "acasa-filed@"+u.Username+".socket" {
		return fmt.Errorf("%w: unexpected socket unit %q", ErrInvalidUserSpec, u.SocketUnit)
	}
	return nil
}

// UserAddArgs validates u and returns the exact argument list (never through a
// shell, with "--" terminating options) for `useradd` inside acasa-hostd.
func (u LinuxUserSpec) UserAddArgs() ([]string, error) {
	if err := u.Validate(); err != nil {
		return nil, err
	}
	return []string{
		"--no-user-group",
		"--uid", strconv.FormatUint(uint64(u.UID), 10),
		"--gid", strconv.FormatUint(uint64(u.GID), 10),
		"--home-dir", u.HomeDir,
		"--no-create-home",
		"--shell", u.Shell,
		"--",
		u.Username,
	}, nil
}

// GroupAddArgs validates u and returns the exact argument list (with "--"
// terminating options) for `groupadd` inside acasa-hostd.
func (u LinuxUserSpec) GroupAddArgs() ([]string, error) {
	if err := u.Validate(); err != nil {
		return nil, err
	}
	return []string{
		"--gid", strconv.FormatUint(uint64(u.GID), 10),
		"--",
		u.Username,
	}, nil
}

// AllocatorState is the serializable snapshot persisted atomically by
// acasa-hostd under /var/lib/acasa/hostd/state/ so active account bindings and
// retired UIDs/usernames survive daemon restarts without ever reusing a UID.
type AllocatorState struct {
	HighWaterUID uint32          `json:"high_water_uid"`
	Active       []LinuxUserSpec `json:"active"`
	RetiredUIDs  []uint32        `json:"retired_uids"`
	RetiredNames []string        `json:"retired_names"`
}

// LinuxUserAllocator assigns deterministic, collision-free, non-reused Linux
// UIDs and GIDs inside [minUID, maxUID] for accounts with file access.
// Must run ONLY inside acasa-hostd (never in acasad). Before executing
// groupadd/useradd, acasa-hostd should also check NSS (os/user.LookupId /
// LookupGroupId) for non-file NSS backends.
type LinuxUserAllocator struct {
	mu           sync.Mutex
	minUID       uint32
	maxUID       uint32
	nextUID      uint32
	highWaterUID uint32
	byAccount    map[string]LinuxUserSpec
	usedNames    map[string]bool
	usedOrPastID map[uint32]bool // Active, host-occupied, OR retired IDs (never reused!).
	retiredUIDs  map[uint32]bool
	retiredNames map[string]bool
}

// NewLinuxUserAllocator creates a fresh allocator for [minUID, maxUID], seeding
// occupied UIDs, GIDs, and usernames from host /etc/passwd and /etc/group bytes
// (either may be nil in tests). Enforces systemd-safe bounds AllowedMinUID..AllowedMaxUID
// and fails closed on malformed or oversized system account lines.
func NewLinuxUserAllocator(minUID, maxUID uint32, etcPasswd, etcGroup []byte) (*LinuxUserAllocator, error) {
	return RestoreLinuxUserAllocator(minUID, maxUID, AllocatorState{}, etcPasswd, etcGroup)
}

// RestoreLinuxUserAllocator restores an allocator from persisted acasa-hostd
// state plus current host /etc/passwd and /etc/group bytes.
func RestoreLinuxUserAllocator(minUID, maxUID uint32, state AllocatorState, etcPasswd, etcGroup []byte) (*LinuxUserAllocator, error) {
	if minUID < AllowedMinUID || maxUID > AllowedMaxUID || minUID > maxUID {
		return nil, fmt.Errorf("%w: [%d, %d] must be within %d..%d (systemd-safe window)", ErrInvalidUIDRange, minUID, maxUID, AllowedMinUID, AllowedMaxUID)
	}
	a := &LinuxUserAllocator{
		minUID:       minUID,
		maxUID:       maxUID,
		nextUID:      minUID,
		byAccount:    make(map[string]LinuxUserSpec),
		usedNames:    make(map[string]bool),
		usedOrPastID: make(map[uint32]bool),
		retiredUIDs:  make(map[uint32]bool),
		retiredNames: make(map[string]bool),
	}
	if err := a.seedPasswd(etcPasswd); err != nil {
		return nil, err
	}
	if err := a.seedGroup(etcGroup); err != nil {
		return nil, err
	}
	if state.HighWaterUID > 0 {
		if state.HighWaterUID < AllowedMinUID || state.HighWaterUID > AllowedMaxUID {
			return nil, fmt.Errorf("%w: persisted high_water_uid %d outside %d..%d", ErrInvalidUIDRange, state.HighWaterUID, AllowedMinUID, AllowedMaxUID)
		}
		a.advanceHighWaterLocked(state.HighWaterUID)
	}
	for _, uid := range state.RetiredUIDs {
		a.retiredUIDs[uid] = true
		a.usedOrPastID[uid] = true
		if uid >= minUID && uid <= maxUID {
			a.advanceHighWaterLocked(uid)
		}
	}
	for _, name := range state.RetiredNames {
		if name != "" {
			a.retiredNames[name] = true
			a.usedNames[name] = true
		}
	}
	seenActiveUID := make(map[uint32]bool, len(state.Active))
	seenActiveName := make(map[string]bool, len(state.Active))
	for _, spec := range state.Active {
		if err := spec.Validate(); err != nil {
			return nil, err
		}
		if spec.UID < minUID || spec.UID > maxUID {
			return nil, fmt.Errorf("%w: active spec uid %d outside [%d, %d]", ErrInvalidUserSpec, spec.UID, minUID, maxUID)
		}
		if _, dup := a.byAccount[spec.AccountID]; dup {
			return nil, fmt.Errorf("%w: duplicate active account %s", ErrInvalidUserSpec, spec.AccountID)
		}
		if seenActiveUID[spec.UID] || a.retiredUIDs[spec.UID] {
			return nil, fmt.Errorf("%w: conflicting active uid %d", ErrInvalidUserSpec, spec.UID)
		}
		if seenActiveName[spec.Username] || a.retiredNames[spec.Username] {
			return nil, fmt.Errorf("%w: conflicting active username %q", ErrInvalidUserSpec, spec.Username)
		}
		seenActiveUID[spec.UID] = true
		seenActiveName[spec.Username] = true
		a.byAccount[spec.AccountID] = spec
		a.usedNames[spec.Username] = true
		a.usedOrPastID[spec.UID] = true
		a.advanceHighWaterLocked(spec.UID)
	}
	return a, nil
}

func (a *LinuxUserAllocator) advanceHighWaterLocked(uid uint32) {
	if uid > a.highWaterUID {
		a.highWaterUID = uid
	}
	if uid >= a.nextUID {
		a.nextUID = uid + 1
	}
}

// Snapshot returns a deterministic, deep-copied AllocatorState suitable for
// atomic persistence by acasa-hostd.
func (a *LinuxUserAllocator) Snapshot() AllocatorState {
	a.mu.Lock()
	defer a.mu.Unlock()
	active := make([]LinuxUserSpec, 0, len(a.byAccount))
	for _, spec := range a.byAccount {
		active = append(active, spec)
	}
	slices.SortFunc(active, func(x, y LinuxUserSpec) int {
		return strings.Compare(x.AccountID, y.AccountID)
	})
	retiredUIDs := make([]uint32, 0, len(a.retiredUIDs))
	for uid := range a.retiredUIDs {
		retiredUIDs = append(retiredUIDs, uid)
	}
	slices.Sort(retiredUIDs)
	retiredNames := make([]string, 0, len(a.retiredNames))
	for name := range a.retiredNames {
		retiredNames = append(retiredNames, name)
	}
	slices.Sort(retiredNames)
	return AllocatorState{
		HighWaterUID: a.highWaterUID,
		Active:       active,
		RetiredUIDs:  retiredUIDs,
		RetiredNames: retiredNames,
	}
}

// Allocate returns the existing LinuxUserSpec for accountID or allocates the
// next unused monotonic UID/GID (UID == GID) and POSIX username.
func (a *LinuxUserAllocator) Allocate(accountID string) (LinuxUserSpec, error) {
	if err := validateAccountID(accountID); err != nil {
		return LinuxUserSpec{}, err
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if existing, ok := a.byAccount[accountID]; ok {
		return existing, nil
	}

	var chosen uint32
	found := false
	for cand := a.nextUID; cand <= a.maxUID; cand++ {
		if !a.usedOrPastID[cand] {
			chosen = cand
			found = true
			break
		}
	}
	if !found {
		return LinuxUserSpec{}, ErrNoFreeUIDs
	}

	uname, err := a.pickUsernameLocked(accountID, chosen)
	if err != nil {
		return LinuxUserSpec{}, err
	}

	spec := LinuxUserSpec{
		AccountID:  accountID,
		Username:   uname,
		UID:        chosen,
		GID:        chosen,
		HomeDir:    UserHomeRoot + "/" + uname,
		Shell:      NoLoginShell,
		SocketUnit: "acasa-filed@" + uname + ".socket",
	}
	if err := spec.Validate(); err != nil {
		return LinuxUserSpec{}, err
	}
	a.byAccount[accountID] = spec
	a.usedNames[uname] = true
	a.usedOrPastID[chosen] = true
	a.advanceHighWaterLocked(chosen)
	return spec, nil
}

// Retire removes the active account mapping while PERMANENTLY keeping its UID,
// GID, and username reserved so a newly created user can never inherit leftover
// files or permissions belonging to a deleted account.
func (a *LinuxUserAllocator) Retire(accountID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if spec, ok := a.byAccount[accountID]; ok {
		a.usedOrPastID[spec.UID] = true
		a.usedOrPastID[spec.GID] = true
		a.usedNames[spec.Username] = true
		a.retiredUIDs[spec.UID] = true
		a.retiredNames[spec.Username] = true
		a.advanceHighWaterLocked(spec.UID)
		delete(a.byAccount, accountID)
	}
}

// Lookup returns the allocated LinuxUserSpec for accountID, if any.
func (a *LinuxUserAllocator) Lookup(accountID string) (LinuxUserSpec, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	spec, ok := a.byAccount[accountID]
	return spec, ok
}

func (a *LinuxUserAllocator) pickUsernameLocked(accountID string, uid uint32) (string, error) {
	slug := strings.ToLower(accountID)
	if len(slug) > 12 {
		slug = slug[:12]
	}
	cand := "acasa-u-" + slug
	if !a.usedNames[cand] && len(cand) <= maxLinuxUserLen && linuxUserRe.MatchString(cand) {
		return cand, nil
	}
	base := fmt.Sprintf("acasa-u-uid%d", uid)
	if !a.usedNames[base] && len(base) <= maxLinuxUserLen && linuxUserRe.MatchString(base) {
		return base, nil
	}
	for n := 1; n <= 999; n++ {
		alt := fmt.Sprintf("%s-%d", base, n)
		if !a.usedNames[alt] && len(alt) <= maxLinuxUserLen && linuxUserRe.MatchString(alt) {
			return alt, nil
		}
	}
	return "", errors.New("could not pick unique Linux username")
}

func (a *LinuxUserAllocator) seedPasswd(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), maxSystemFileLineB)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) != 7 || fields[0] == "" || fields[0] != strings.TrimSpace(fields[0]) {
			return fmt.Errorf("%w: /etc/passwd line %d malformed", ErrInvalidSystemFile, lineNo)
		}
		uid, err := strconv.ParseUint(fields[2], 10, 32)
		if err != nil {
			return fmt.Errorf("%w: /etc/passwd line %d invalid UID", ErrInvalidSystemFile, lineNo)
		}
		gid, err := strconv.ParseUint(fields[3], 10, 32)
		if err != nil {
			return fmt.Errorf("%w: /etc/passwd line %d invalid GID", ErrInvalidSystemFile, lineNo)
		}
		a.usedNames[fields[0]] = true
		a.usedOrPastID[uint32(uid)] = true
		a.usedOrPastID[uint32(gid)] = true
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("%w: scanning /etc/passwd: %w", ErrInvalidSystemFile, err)
	}
	return nil
}

func (a *LinuxUserAllocator) seedGroup(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), maxSystemFileLineB)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) != 4 || fields[0] == "" || fields[0] != strings.TrimSpace(fields[0]) {
			return fmt.Errorf("%w: /etc/group line %d malformed", ErrInvalidSystemFile, lineNo)
		}
		gid, err := strconv.ParseUint(fields[2], 10, 32)
		if err != nil {
			return fmt.Errorf("%w: /etc/group line %d invalid GID", ErrInvalidSystemFile, lineNo)
		}
		a.usedNames[fields[0]] = true
		a.usedOrPastID[uint32(gid)] = true
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("%w: scanning /etc/group: %w", ErrInvalidSystemFile, err)
	}
	return nil
}

func validateAdminActor(actor AccountInfo) error {
	if err := validateAccountID(actor.ID); err != nil {
		return err
	}
	if actor.Role != RoleAdmin || actor.MustChangePassword {
		return ErrForbidden
	}
	return nil
}

func validateAccountID(id string) error {
	if !accountIDRe.MatchString(id) {
		return ErrInvalidAccountID
	}
	return nil
}
