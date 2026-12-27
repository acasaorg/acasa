package access

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

const (
	testAdmin1ID  = "AAAAAAAAAAAAAAAAAAAAAAAAAA"
	testMember1ID = "CCCCCCCCCCCCCCCCCCCCCCCCCC"
)

func TestDenyByDefaultFolderACLsAndLongestPrefixSpecificity(t *testing.T) {
	admin := AccountInfo{ID: testAdmin1ID, Role: RoleAdmin}
	member := AccountInfo{ID: testMember1ID, Role: RoleMember}
	tempMember := AccountInfo{ID: testMember1ID, Role: RoleMember, MustChangePassword: true}
	tempAdmin := AccountInfo{ID: testAdmin1ID, Role: RoleAdmin, MustChangePassword: true}

	pol := NewPolicy()

	// Member sees nothing by default; active admin sees everything valid.
	if !pol.CanAccessFolder(admin, "photos", PermWrite) {
		t.Fatalf("admin should access a valid folder")
	}
	if pol.CanAccessFolder(AccountInfo{ID: "", Role: RoleAdmin}, "photos", PermRead) {
		t.Fatalf("invalid admin ID must be denied")
	}
	if pol.CanAccessFolder(tempAdmin, "photos", PermRead) {
		t.Fatalf("admin with MustChangePassword must be denied")
	}
	if pol.CanAccessFolder(member, "photos", PermRead) {
		t.Fatalf("member should not access ungranted folder")
	}

	// Non-admin or MustChangePassword admin CANNOT mutate policy.
	if err := pol.RevokeFolder(member, member.ID, "photos"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member RevokeFolder err = %v, want ErrForbidden", err)
	}
	if err := pol.GrantFolder(tempAdmin, member.ID, "photos", PermRead); !errors.Is(err, ErrForbidden) {
		t.Fatalf("tempAdmin GrantFolder err = %v, want ErrForbidden", err)
	}
	if err := pol.GrantFolder(member, member.ID, "photos", PermWrite); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member GrantFolder err = %v, want ErrForbidden", err)
	}
	if err := pol.ClearAccount(member, member.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member ClearAccount err = %v, want ErrForbidden", err)
	}

	// Admin grants overlapping folder permissions in BOTH directions:
	//   "photos" (read) + "photos/holiday" (write) => holiday is writable
	//   "shared" (write) + "shared/archive" (read) => archive is read-only!
	if err := pol.GrantFolder(admin, member.ID, "photos", PermRead); err != nil {
		t.Fatalf("GrantFolder(photos): %v", err)
	}
	if err := pol.GrantFolder(admin, member.ID, "photos/holiday", PermWrite); err != nil {
		t.Fatalf("GrantFolder(photos/holiday): %v", err)
	}
	if err := pol.GrantFolder(admin, member.ID, "shared", PermWrite); err != nil {
		t.Fatalf("GrantFolder(shared): %v", err)
	}
	if err := pol.GrantFolder(admin, member.ID, "shared/archive", PermRead); err != nil {
		t.Fatalf("GrantFolder(shared/archive): %v", err)
	}

	if pol.CanAccessFolder(tempMember, "photos", PermRead) {
		t.Fatalf("member with MustChangePassword must be denied all folders")
	}

	// Segment boundary check: "photos" MUST NOT grant "photos-private"!
	if pol.CanAccessFolder(member, "photos-private", PermRead) {
		t.Fatalf("sibling prefix leak: photos granted photos-private")
	}
	// Read grant on "photos" allows read on child, denies write.
	if !pol.CanAccessFolder(member, "photos/2026/a.jpg", PermRead) {
		t.Fatalf("expected read under photos")
	}
	if pol.CanAccessFolder(member, "photos/2026/a.jpg", PermWrite) {
		t.Fatalf("read-only folder should deny write")
	}
	// Deeper write grant on "photos/holiday" grants write inside it.
	if !pol.CanAccessFolder(member, "photos/holiday/beach.jpg", PermWrite) {
		t.Fatalf("expected write under photos/holiday")
	}
	// Longest-prefix restriction: "shared/archive" (read) restricts parent "shared" (write)!
	if !pol.CanAccessFolder(member, "shared/notes.txt", PermWrite) {
		t.Fatalf("expected write under shared")
	}
	if !pol.CanAccessFolder(member, "shared/archive/tax.pdf", PermRead) {
		t.Fatalf("expected read under shared/archive")
	}
	if pol.CanAccessFolder(member, "shared/archive/tax.pdf", PermWrite) {
		t.Fatalf("child PermRead under parent PermWrite MUST deny write!")
	}

	// RevokeFolder validates inputs (no silent no-op on trailing slash).
	if err := pol.RevokeFolder(admin, member.ID, "photos/"); !errors.Is(err, ErrInvalidFolder) {
		t.Fatalf("RevokeFolder trailing slash err = %v, want ErrInvalidFolder", err)
	}
	if err := pol.RevokeFolder(admin, member.ID, "photos/holiday"); err != nil {
		t.Fatalf("RevokeFolder: %v", err)
	}
	if pol.CanAccessFolder(member, "photos/holiday/beach.jpg", PermWrite) {
		t.Fatalf("revoked write grant should fall back to parent read")
	}
	if !pol.CanAccessFolder(member, "photos/holiday/beach.jpg", PermRead) {
		t.Fatalf("parent read grant should still apply")
	}

	// FolderGrants sorted check & ClearAccount.
	if got := pol.FolderGrants(member.ID); len(got) != 3 || got[0].Path != "photos" || got[1].Path != "shared" || got[2].Path != "shared/archive" {
		t.Fatalf("unexpected FolderGrants: %+v", got)
	}
	if err := pol.ClearAccount(admin, member.ID); err != nil {
		t.Fatalf("ClearAccount: %v", err)
	}
	if pol.CanAccessFolder(member, "photos", PermRead) {
		t.Fatalf("ClearAccount did not remove all grants")
	}
}

func TestValidateFolderPathHardening(t *testing.T) {
	bad := []string{
		"", ".", "..", "../secret", "/photos", "photos/", "photos//sub",
		"photos\\sub", "photos\x00x",
		".acasa", ".acasa-uploads", ".acasa-trash", "photos/.ACASA-uploads/1002",
		"cafe\u0301",                  // NFD instead of NFC
		"photos/\u202esecret",         // BiDi Cf
		"photos/\u2028line",           // Line Separator Zl
		"photos/\u2029para",           // Paragraph Separator Zp
		" .acasa-uploads",             // leading space
		"photos ",                     // trailing space
		"photos/sub.",                 // trailing dot (SMB hazard)
		strings.Repeat("a", 256),      // > 255 byte segment
		strings.Repeat("a/b/c/", 100), // > 512 byte path
	}
	for _, p := range bad {
		if err := ValidateFolderPath(p); !errors.Is(err, ErrInvalidFolder) {
			t.Fatalf("ValidateFolderPath(%q) = %v, want ErrInvalidFolder", p, err)
		}
	}
	good := []string{"photos", "photos/2026/caf\u00e9", "family/shared-docs"}
	for _, p := range good {
		if err := ValidateFolderPath(p); err != nil {
			t.Fatalf("ValidateFolderPath(%q) unexpected err: %v", p, err)
		}
	}
}

func TestGrantLimitReached(t *testing.T) {
	admin := AccountInfo{ID: testAdmin1ID, Role: RoleAdmin}
	pol := NewPolicy()
	for i := range maxFoldersPerUsr {
		if err := pol.GrantFolder(admin, testMember1ID, fmt.Sprintf("dir-%03d", i), PermRead); err != nil {
			t.Fatalf("GrantFolder %d: %v", i, err)
		}
	}
	if err := pol.GrantFolder(admin, testMember1ID, "dir-overflow", PermRead); !errors.Is(err, ErrGrantLimitReached) {
		t.Fatalf("overflow GrantFolder err = %v, want ErrGrantLimitReached", err)
	}
}

func TestPolicyConcurrency(t *testing.T) {
	admin := AccountInfo{ID: testAdmin1ID, Role: RoleAdmin}
	member := AccountInfo{ID: testMember1ID, Role: RoleMember}
	pol := NewPolicy()
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			dir := fmt.Sprintf("dir-%02d", n)
			_ = pol.GrantFolder(admin, member.ID, dir, PermRead)
			_ = pol.CanAccessFolder(member, dir+"/file.txt", PermRead)
			_ = pol.FolderGrants(member.ID)
			_ = pol.RevokeFolder(admin, member.ID, dir)
		}(i)
	}
	wg.Wait()
}
