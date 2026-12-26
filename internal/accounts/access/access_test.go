package access

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testAdmin1ID  = "AAAAAAAAAAAAAAAAAAAAAAAAAA"
	testAdmin2ID  = "BBBBBBBBBBBBBBBBBBBBBBBBBB"
	testMember1ID = "CCCCCCCCCCCCCCCCCCCCCCCCCC"
	testMember2ID = "DDDDDDDDDDDDDDDDDDDDDDDDDD"
	testMember3ID = "EEEEEEEEEEEEEEEEEEEEEEEEEE"
	testPlanID    = "plan_1234567890"
)

func TestDenyByDefaultAppAndFolderACLsAndLongestPrefixSpecificity(t *testing.T) {
	admin := AccountInfo{ID: testAdmin1ID, Role: RoleAdmin, HasPassword: true}
	member := AccountInfo{ID: testMember1ID, Role: RoleMember, HasPassword: true}
	tempMember := AccountInfo{ID: testMember1ID, Role: RoleMember, HasPassword: true, MustChangePassword: true}
	tempAdmin := AccountInfo{ID: testAdmin1ID, Role: RoleAdmin, HasPassword: true, MustChangePassword: true}

	pol := NewPolicy()

	// Member sees nothing by default; active admin sees everything valid.
	if pol.CanAccessApp(member, "immich") {
		t.Fatalf("member should not access ungranted app")
	}
	if !pol.CanAccessApp(admin, "immich") {
		t.Fatalf("admin should access valid app")
	}
	if pol.CanAccessApp(AccountInfo{ID: "", Role: RoleAdmin}, "immich") {
		t.Fatalf("invalid admin ID must be denied")
	}
	if pol.CanAccessApp(tempAdmin, "immich") {
		t.Fatalf("admin with MustChangePassword must be denied")
	}
	if pol.CanAccessFolder(member, "photos", PermRead) {
		t.Fatalf("member should not access ungranted folder")
	}

	// Non-admin or MustChangePassword admin CANNOT mutate policy.
	if err := pol.GrantApp(member, member.ID, "immich"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member GrantApp err = %v, want ErrForbidden", err)
	}
	if err := pol.GrantApp(tempAdmin, member.ID, "immich"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("tempAdmin GrantApp err = %v, want ErrForbidden", err)
	}
	if err := pol.GrantFolder(member, member.ID, "photos", PermWrite); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member GrantFolder err = %v, want ErrForbidden", err)
	}
	if err := pol.ClearAccount(member, member.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member ClearAccount err = %v, want ErrForbidden", err)
	}

	// Admin grants immich + overlapping folder permissions in BOTH directions:
	//   "photos" (read) + "photos/holiday" (write) => holiday is writable
	//   "shared" (write) + "shared/archive" (read) => archive is read-only!
	if err := pol.GrantApp(admin, member.ID, "immich"); err != nil {
		t.Fatalf("GrantApp: %v", err)
	}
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

	if !pol.CanAccessApp(member, "immich") || pol.CanAccessApp(member, "jellyfin") {
		t.Fatalf("app grants mismatch")
	}
	if pol.CanAccessApp(tempMember, "immich") || pol.CanAccessFolder(tempMember, "photos", PermRead) {
		t.Fatalf("member with MustChangePassword must be denied all apps and folders")
	}
	if got := pol.AllowedApps(member.ID); !slices.Equal(got, []string{"immich"}) {
		t.Fatalf("AllowedApps = %v, want [immich]", got)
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

	// RevokeFolder and RevokeApp validate inputs (no silent no-op on trailing slash).
	if err := pol.RevokeFolder(admin, member.ID, "photos/"); !errors.Is(err, ErrInvalidFolder) {
		t.Fatalf("RevokeFolder trailing slash err = %v, want ErrInvalidFolder", err)
	}
	if err := pol.RevokeApp(admin, member.ID, "BAD_APP"); !errors.Is(err, ErrInvalidAppID) {
		t.Fatalf("RevokeApp invalid app err = %v, want ErrInvalidAppID", err)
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
	if pol.CanAccessApp(member, "immich") || pol.CanAccessFolder(member, "photos", PermRead) {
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
	admin := AccountInfo{ID: testAdmin1ID, Role: RoleAdmin, HasPassword: true}
	pol := NewPolicy()
	for i := range maxAppsPerUser {
		if err := pol.GrantApp(admin, testMember1ID, fmt.Sprintf("app-%03d", i)); err != nil {
			t.Fatalf("GrantApp %d: %v", i, err)
		}
	}
	if err := pol.GrantApp(admin, testMember1ID, "app-overflow"); !errors.Is(err, ErrGrantLimitReached) {
		t.Fatalf("overflow GrantApp err = %v, want ErrGrantLimitReached", err)
	}
	for i := range maxFoldersPerUsr {
		if err := pol.GrantFolder(admin, testMember1ID, fmt.Sprintf("dir-%03d", i), PermRead); err != nil {
			t.Fatalf("GrantFolder %d: %v", i, err)
		}
	}
	if err := pol.GrantFolder(admin, testMember1ID, "dir-overflow", PermRead); !errors.Is(err, ErrGrantLimitReached) {
		t.Fatalf("overflow GrantFolder err = %v, want ErrGrantLimitReached", err)
	}
}

func TestRolePromotionAndDemotionGuards(t *testing.T) {
	now := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	exp := now.Add(5 * time.Minute)

	admin1 := AccountInfo{ID: testAdmin1ID, Role: RoleAdmin, HasPassword: true}
	admin2 := AccountInfo{ID: testAdmin2ID, Role: RoleAdmin, HasPassword: true}
	memberNoPW := AccountInfo{ID: testMember1ID, Role: RoleMember, HasPassword: false}
	memberTempPW := AccountInfo{ID: testMember1ID, Role: RoleMember, HasPassword: true, MustChangePassword: true}
	memberPW := AccountInfo{ID: testMember1ID, Role: RoleMember, HasPassword: true}
	bogusTarget := AccountInfo{ID: testMember1ID, Role: Role("super"), HasPassword: true}

	promoteProof, err := NewVerifiedStepUpProof(testPlanID, ActionPromote, admin1.ID, memberPW.ID, exp)
	if err != nil {
		t.Fatalf("NewVerifiedStepUpProof: %v", err)
	}

	// Missing, expired, cross-actor, cross-target, or cross-action proof MUST fail.
	if err := ValidatePromotion(admin1, memberPW, StepUpProof{}, now); !errors.Is(err, ErrStepUpRequired) {
		t.Fatalf("unverified proof err = %v, want ErrStepUpRequired", err)
	}
	if err := ValidatePromotion(admin1, memberPW, promoteProof, exp.Add(time.Second)); !errors.Is(err, ErrStepUpExpired) {
		t.Fatalf("expired proof err = %v, want ErrStepUpExpired", err)
	}
	if err := ValidatePromotion(admin2, memberPW, promoteProof, now); !errors.Is(err, ErrStepUpRequired) {
		t.Fatalf("wrong actor proof err = %v, want ErrStepUpRequired", err)
	}
	otherMember := AccountInfo{ID: testMember2ID, Role: RoleMember, HasPassword: true}
	if err := ValidatePromotion(admin1, otherMember, promoteProof, now); !errors.Is(err, ErrStepUpRequired) {
		t.Fatalf("wrong target proof err = %v, want ErrStepUpRequired", err)
	}
	if err := ValidatePromotion(memberPW, memberPW, promoteProof, now); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-admin actor err = %v, want ErrForbidden", err)
	}

	// Cannot promote passwordless member, temporary-password member, existing admin, or unknown role.
	if err := ValidatePromotion(admin1, memberNoPW, promoteProof, now); !errors.Is(err, ErrPasswordRequiredForAdmin) {
		t.Fatalf("passwordless promotion err = %v, want ErrPasswordRequiredForAdmin", err)
	}
	if err := ValidatePromotion(admin1, memberTempPW, promoteProof, now); !errors.Is(err, ErrMustChangePassword) {
		t.Fatalf("temp-password promotion err = %v, want ErrMustChangePassword", err)
	}
	if err := ValidatePromotion(admin1, bogusTarget, promoteProof, now); !errors.Is(err, ErrInvalidRole) {
		t.Fatalf("bogus role promotion err = %v, want ErrInvalidRole", err)
	}
	admin2PromoteProof, _ := NewVerifiedStepUpProof(testPlanID, ActionPromote, admin1.ID, admin2.ID, exp)
	if err := ValidatePromotion(admin1, admin2, admin2PromoteProof, now); !errors.Is(err, ErrAlreadyAdmin) {
		t.Fatalf("already-admin promotion err = %v, want ErrAlreadyAdmin", err)
	}

	// Valid promotion succeeds.
	if err := ValidatePromotion(admin1, memberPW, promoteProof, now); err != nil {
		t.Fatalf("valid promotion failed: %v", err)
	}

	// Demotion checks: cross-action proof refused, self-demotion refused, last credentialed admin refused.
	demoteAdmin2Proof, err := NewVerifiedStepUpProof("plan_demote_01", ActionDemote, admin1.ID, admin2.ID, exp)
	if err != nil {
		t.Fatalf("NewVerifiedStepUpProof demote: %v", err)
	}
	if err := ValidateDemotion(admin1, admin2, []string{admin1.ID, admin2.ID}, admin2PromoteProof, now); !errors.Is(err, ErrStepUpRequired) {
		t.Fatalf("promote proof reused for demote err = %v, want ErrStepUpRequired", err)
	}
	selfDemoteProof, _ := NewVerifiedStepUpProof("plan_demote_self", ActionDemote, admin1.ID, admin1.ID, exp)
	if err := ValidateDemotion(admin1, admin1, []string{admin1.ID, admin2.ID}, selfDemoteProof, now); !errors.Is(err, ErrSelfDemotion) {
		t.Fatalf("self demotion err = %v, want ErrSelfDemotion", err)
	}
	// Zombie admin check: if only admin2 has credentials (actor missing), forbidden; if only target is in list, ErrLastAdmin.
	if err := ValidateDemotion(admin1, admin2, []string{admin2.ID}, demoteAdmin2Proof, now); !errors.Is(err, ErrForbidden) {
		t.Fatalf("actor missing from credentialed admins err = %v, want ErrForbidden", err)
	}
	// Demoting member returns ErrNotAdmin.
	demoteMemberProof, _ := NewVerifiedStepUpProof("plan_demote_mem", ActionDemote, admin1.ID, memberPW.ID, exp)
	if err := ValidateDemotion(admin1, memberPW, []string{admin1.ID, admin2.ID}, demoteMemberProof, now); !errors.Is(err, ErrNotAdmin) {
		t.Fatalf("demote member err = %v, want ErrNotAdmin", err)
	}
	// Valid demotion of admin2 by admin1 succeeds when both are credentialed admins.
	if err := ValidateDemotion(admin1, admin2, []string{admin1.ID, admin2.ID}, demoteAdmin2Proof, now); err != nil {
		t.Fatalf("valid demotion failed: %v", err)
	}
}

func TestLinuxUserAllocatorSystemdSafeBoundsPersistenceAndArgs(t *testing.T) {
	// Unsafe ranges overlapping systemd-homed (60001..60513) or DynamicUser (61184..65519) MUST fail!
	if _, err := NewLinuxUserAllocator(60000, 60999, nil, nil); !errors.Is(err, ErrInvalidUIDRange) {
		t.Fatalf("systemd-homed overlap err = %v, want ErrInvalidUIDRange", err)
	}
	if _, err := NewLinuxUserAllocator(60600, 61200, nil, nil); !errors.Is(err, ErrInvalidUIDRange) {
		t.Fatalf("DynamicUser overlap err = %v, want ErrInvalidUIDRange", err)
	}
	// Malformed /etc/passwd or /etc/group MUST fail closed!
	if _, err := NewLinuxUserAllocator(60600, 60610, []byte("broken:line\n"), nil); !errors.Is(err, ErrInvalidSystemFile) {
		t.Fatalf("malformed passwd err = %v, want ErrInvalidSystemFile", err)
	}
	if _, err := NewLinuxUserAllocator(60600, 60610, nil, []byte("grp:x:notanumber:\n")); !errors.Is(err, ErrInvalidSystemFile) {
		t.Fatalf("malformed group err = %v, want ErrInvalidSystemFile", err)
	}
	// Oversized (>64 KiB) valid /etc/group line must be parsed without dropping entries after it!
	bigGroup := "biggrp:x:100:" + strings.Repeat("u,", 40000) + "last\n" +
		"othergrp:x:60601:\n"
	passwd := []byte("existing:x:60600:60600::/nonexistent:/usr/sbin/nologin\n")

	alloc, err := NewLinuxUserAllocator(60600, 60603, passwd, []byte(bigGroup))
	if err != nil {
		t.Fatalf("NewLinuxUserAllocator: %v", err)
	}

	// Skips 60600 (passwd) and 60601 (group after >64KiB line), assigns 60602.
	u1, err := alloc.Allocate(testMember1ID)
	if err != nil {
		t.Fatalf("Allocate(u1): %v", err)
	}
	if u1.UID != 60602 || u1.GID != 60602 || u1.Shell != NoLoginShell || u1.SocketUnit != "acasa-filed@"+u1.Username+".socket" {
		t.Fatalf("unexpected u1: %+v", u1)
	}
	// Idempotent Allocate and Lookup.
	if u1Again, err := alloc.Allocate(testMember1ID); err != nil || u1Again != u1 {
		t.Fatalf("idempotent Allocate mismatch: %+v, err=%v", u1Again, err)
	}
	if got, ok := alloc.Lookup(testMember1ID); !ok || got != u1 {
		t.Fatalf("Lookup mismatch: %+v, ok=%v", got, ok)
	}

	// UserAddArgs and GroupAddArgs include "--" and validate spec (blocking CLI flag injection).
	uArgs, err := u1.UserAddArgs()
	if err != nil || !slices.Contains(uArgs, "--") || !slices.Contains(uArgs, "--no-user-group") || slices.Contains(uArgs, "--system") {
		t.Fatalf("unexpected UserAddArgs: %v, err=%v", uArgs, err)
	}
	gArgs, err := u1.GroupAddArgs()
	if err != nil || !slices.Contains(gArgs, "--") {
		t.Fatalf("unexpected GroupAddArgs: %v, err=%v", gArgs, err)
	}
	evil := u1
	evil.Username = "--root=/tmp"
	if _, err := evil.UserAddArgs(); !errors.Is(err, ErrInvalidUserSpec) {
		t.Fatalf("flag injection UserAddArgs err = %v, want ErrInvalidUserSpec", err)
	}
	if _, err := evil.GroupAddArgs(); !errors.Is(err, ErrInvalidUserSpec) {
		t.Fatalf("flag injection GroupAddArgs err = %v, want ErrInvalidUserSpec", err)
	}

	// Retire u1, take Snapshot, simulate daemon restart with EMPTY /etc/passwd (userdel ran!).
	// Restored allocator MUST NOT reuse retired UID 60602, and must preserve active bindings!
	alloc.Retire(testMember1ID)
	u2, err := alloc.Allocate(testMember2ID)
	if err != nil {
		t.Fatalf("Allocate(u2): %v", err)
	}
	if u2.UID != 60603 {
		t.Fatalf("u2.UID = %d, want 60603", u2.UID)
	}
	snap := alloc.Snapshot()

	restored, err := RestoreLinuxUserAllocator(60600, 60605, snap, nil, nil)
	if err != nil {
		t.Fatalf("RestoreLinuxUserAllocator: %v", err)
	}
	// Active member2 keeps its exact UID 60603 without double-allocating!
	if got, err := restored.Allocate(testMember2ID); err != nil || got != u2 {
		t.Fatalf("restored active Allocate mismatch: %+v, err=%v", got, err)
	}
	// New member3 gets 60604 (NEVER 60600/60601/60602)!
	u3, err := restored.Allocate(testMember3ID)
	if err != nil {
		t.Fatalf("restored Allocate(u3): %v", err)
	}
	if u3.UID != 60604 {
		t.Fatalf("u3.UID = %d, want 60604 (must respect HighWaterUID across restart)", u3.UID)
	}

	// Username collision fallback when two account IDs share the same 12-char prefix.
	prefixA := "AAAAAAAAAAAA22222222222222"
	prefixB := "AAAAAAAAAAAA33333333333333"
	alloc2, err := NewLinuxUserAllocator(60600, 60610, nil, nil)
	if err != nil {
		t.Fatalf("alloc2: %v", err)
	}
	aSpec, err := alloc2.Allocate(prefixA)
	if err != nil {
		t.Fatalf("Allocate(prefixA): %v", err)
	}
	bSpec, err := alloc2.Allocate(prefixB)
	if err != nil {
		t.Fatalf("Allocate(prefixB): %v", err)
	}
	if aSpec.Username == bSpec.Username {
		t.Fatalf("colliding usernames: %q", aSpec.Username)
	}
}

func TestPolicyAndAllocatorConcurrency(t *testing.T) {
	admin := AccountInfo{ID: testAdmin1ID, Role: RoleAdmin, HasPassword: true}
	member := AccountInfo{ID: testMember1ID, Role: RoleMember, HasPassword: true}
	pol := NewPolicy()
	alloc, err := NewLinuxUserAllocator(DefaultMinUID, DefaultMaxUID, nil, nil)
	if err != nil {
		t.Fatalf("NewLinuxUserAllocator: %v", err)
	}

	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			app := fmt.Sprintf("app-%02d", n)
			dir := fmt.Sprintf("dir-%02d", n)
			_ = pol.GrantApp(admin, member.ID, app)
			_ = pol.CanAccessApp(member, app)
			_ = pol.GrantFolder(admin, member.ID, dir, PermRead)
			_ = pol.CanAccessFolder(member, dir+"/file.txt", PermRead)
			_ = pol.FolderGrants(member.ID)
			_ = pol.RevokeFolder(admin, member.ID, dir)
			_ = pol.RevokeApp(admin, member.ID, app)

			id := fmt.Sprintf("AAAAAAAAAAAAAAAAAAAAAAAA%c%c", 'A'+rune(n/7), '2'+rune(n%6))
			if _, err := alloc.Allocate(id); err != nil {
				t.Errorf("concurrent Allocate(%s): %v", id, err)
			}
			_ = alloc.Snapshot()
		}(i)
	}
	wg.Wait()
}
