// Package access holds the folder rights of each account. Members have none
// until an admin gives them some.
//
// See docs/architecture/accounts.md and docs/design/2026-12-24-access-and-linux-users.md.
package access

import (
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const (
	maxFolderPathLen = 512
	maxFolderSegLen  = 255 // Linux NAME_MAX
	maxFoldersPerUsr = 256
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
	// ErrGrantLimitReached is returned when a member exceeds per-account grant caps.
	ErrGrantLimitReached = errors.New("per-account access grant limit reached")

	// Matches crypto/rand.Text() account IDs used by internal/accounts and internal/hostd.
	accountIDRe = regexp.MustCompile(`^[A-Z2-7]{26}$`)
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
