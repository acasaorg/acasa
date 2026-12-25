package sharelinks_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/files/sharelinks"
)

func TestCreateRedeemExpiryRevokeAndRedaction(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	svc := sharelinks.New(func() time.Time { return now })

	created, err := svc.Create(ctx, sharelinks.CreateRequest{
		OwnerID: "usr-maria",
		Path:    "photos/2026/beach.jpg",
		Kind:    sharelinks.KindFile,
		TTL:     2 * time.Hour,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	rawTok := created.Token.Value()
	if len(rawTok) < 40 {
		t.Fatalf("token too short: %d", len(rawTok))
	}

	// SecretToken and CreatedLink MUST redact from fmt, GoString, MarshalText, slog, and JSON!
	if s := fmt.Sprintf("%s %v %+v %#v", created.Token, created.Token, created.Token, created.Token); strings.Contains(s, rawTok) {
		t.Fatalf("SecretToken leaked into fmt: %s", s)
	}
	if s := fmt.Sprintf("%+v %#v", created, created); strings.Contains(s, rawTok) {
		t.Fatalf("CreatedLink leaked into fmt: %s", s)
	}
	jBytes, err := json.Marshal(created)
	if err != nil || strings.Contains(string(jBytes), rawTok) {
		t.Fatalf("CreatedLink leaked into JSON: %s err=%v", string(jBytes), err)
	}
	tBytes, err := created.Token.MarshalText()
	if err != nil || strings.Contains(string(tBytes), rawTok) || string(tBytes) != "[redacted]" {
		t.Fatalf("MarshalText got %q err=%v", string(tBytes), err)
	}
	if strings.Contains(created.Token.LogValue().String(), rawTok) {
		t.Fatalf("SecretToken leaked into slog")
	}

	// Valid redeem succeeds and returns ShareRoot for realpath confinement; file link refuses subpath.
	res, err := svc.Redeem(ctx, rawTok, "", "", true)
	if err != nil || res.OwnerID != "usr-maria" || res.ShareRoot != "photos/2026/beach.jpg" || res.TargetPath != "photos/2026/beach.jpg" {
		t.Fatalf("Redeem got %+v err=%v", res, err)
	}
	if _, err := svc.Redeem(ctx, rawTok, "", "other.jpg", false); !errors.Is(err, sharelinks.ErrBadPath) {
		t.Fatalf("file link subpath got %v, want ErrBadPath", err)
	}

	// Another user cannot revoke Maria's link AND gets ErrInvalidLink (no ID existence oracle).
	if err := svc.Revoke("usr-ion", created.Link.ID); !errors.Is(err, sharelinks.ErrInvalidLink) {
		t.Fatalf("wrong owner Revoke got %v, want ErrInvalidLink", err)
	}
	if err := svc.Revoke("usr-maria", "nonexistent-id"); !errors.Is(err, sharelinks.ErrInvalidLink) {
		t.Fatalf("unknown ID Revoke got %v, want ErrInvalidLink", err)
	}

	// Owner Revoke succeeds, hides link, invalidates token, and double-revoke returns ErrInvalidLink.
	if err := svc.Revoke("usr-maria", created.Link.ID); err != nil {
		t.Fatalf("owner Revoke: %v", err)
	}
	if _, err := svc.Redeem(ctx, rawTok, "", "", false); !errors.Is(err, sharelinks.ErrInvalidLink) {
		t.Fatalf("revoked link got %v, want ErrInvalidLink", err)
	}
	if got := svc.ListForOwner("usr-maria"); len(got) != 0 {
		t.Fatalf("ListForOwner after revoke got %d, want 0", len(got))
	}
	if err := svc.Revoke("usr-maria", created.Link.ID); !errors.Is(err, sharelinks.ErrInvalidLink) {
		t.Fatalf("double Revoke got %v, want ErrInvalidLink", err)
	}

	// Expiry check & PruneExpired.
	created2, err := svc.Create(ctx, sharelinks.CreateRequest{
		OwnerID: "usr-maria",
		Path:    "photos/2026/lake.jpg",
		Kind:    sharelinks.KindFile,
		TTL:     sharelinks.MinTTL,
	})
	if err != nil {
		t.Fatalf("Create 2: %v", err)
	}
	now = now.Add(sharelinks.MinTTL)
	if n := svc.PruneExpired(); n != 1 {
		t.Fatalf("PruneExpired removed %d, want 1", n)
	}
	if _, err := svc.Redeem(ctx, created2.Token.Value(), "", "", true); !errors.Is(err, sharelinks.ErrInvalidLink) {
		t.Fatalf("expired link got %v, want ErrInvalidLink", err)
	}
}

func TestFolderSubpathConfinementAndBadPathsRefused(t *testing.T) {
	ctx := context.Background()
	svc := sharelinks.New(nil)

	longName := strings.Repeat("a", 256)
	badPaths := []string{
		"", ".", "..", "../secret", "/etc/passwd",
		".acasa-uploads/x", "a/.acasa-trash/x", ".ACASA-uploads/x",
		".acasa-uploads/../public.txt", "a/.acasa-trash/../b",
		"a/b/..", "a/./b", "beach.jpg/", "a//b",
		"a\\b", "a\x00b", "a\nb", "a\tb", "a\ufffdb",
		string([]byte{0xff, 0xfe}), longName,
	}
	for _, bad := range badPaths {
		if _, err := svc.Create(ctx, sharelinks.CreateRequest{
			OwnerID: "usr-1",
			Path:    bad,
			Kind:    sharelinks.KindFolder,
		}); !errors.Is(err, sharelinks.ErrBadPath) {
			t.Errorf("Create(%q) got %v, want ErrBadPath", bad, err)
		}
	}

	created, err := svc.Create(ctx, sharelinks.CreateRequest{
		OwnerID: "usr-1",
		Path:    "shared/holiday",
		Kind:    sharelinks.KindFolder,
	})
	if err != nil {
		t.Fatal(err)
	}
	tok := created.Token.Value()

	// Empty subPath resolves to ShareRoot itself.
	rootRes, err := svc.Redeem(ctx, tok, "", "", false)
	if err != nil || rootRes.ShareRoot != "shared/holiday" || rootRes.TargetPath != "shared/holiday" {
		t.Fatalf("folder root redeem got %+v err=%v", rootRes, err)
	}

	// Valid nested subpath works and preserves ShareRoot.
	res, err := svc.Redeem(ctx, tok, "", "day1/sunset.jpg", false)
	if err != nil || res.ShareRoot != "shared/holiday" || res.TargetPath != "shared/holiday/day1/sunset.jpg" {
		t.Fatalf("folder subpath got %+v err=%v", res, err)
	}

	// Traversal, collapsed dotdot, trailing slash, case-variant .acasa-*, and >4096 combined path refused!
	for _, badSub := range []string{
		"..", "../private.txt", "../holiday2/secret.txt", "/etc/passwd",
		".acasa-trash/1", ".ACASA-trash/1", ".acasa-uploads/../ok.txt",
		"a/../../escape", "a/./b", "day1/", "day1//a",
	} {
		if _, err := svc.Redeem(ctx, tok, "", badSub, false); !errors.Is(err, sharelinks.ErrBadPath) {
			t.Errorf("Redeem subpath(%q) got %v, want ErrBadPath", badSub, err)
		}
	}

	// Combined ShareRoot + subPath > 4096 bytes must fail even if each piece <= 4096.
	deepPart := strings.Repeat("d", 200)
	longRoot := strings.Join([]string{deepPart, deepPart, deepPart, deepPart, deepPart, deepPart, deepPart, deepPart, deepPart, deepPart, deepPart}, "/") // ~2210 bytes
	deepLink, err := svc.Create(ctx, sharelinks.CreateRequest{
		OwnerID: "usr-1",
		Path:    longRoot,
		Kind:    sharelinks.KindFolder,
	})
	if err != nil {
		t.Fatalf("Create longRoot: %v", err)
	}
	if _, err := svc.Redeem(ctx, deepLink.Token.Value(), "", longRoot, false); !errors.Is(err, sharelinks.ErrBadPath) {
		t.Fatalf("combined >4096 path got %v, want ErrBadPath", err)
	}
}

func TestPasswordProtectionLockoutConcurrencyAndNoOracle(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	svc := sharelinks.New(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})

	// Weak and oversized passwords rejected before Argon2id.
	weakPW := strings.Repeat("a", 5)
	if _, err := svc.Create(ctx, sharelinks.CreateRequest{
		OwnerID: "usr-1", Path: "secret.pdf", Kind: sharelinks.KindFile, Password: weakPW,
	}); !errors.Is(err, sharelinks.ErrBadInput) {
		t.Fatalf("weak password got %v, want ErrBadInput", err)
	}
	if _, err := svc.Create(ctx, sharelinks.CreateRequest{
		OwnerID: "usr-1", Path: "secret.pdf", Kind: sharelinks.KindFile, Password: strings.Repeat("A", 5000),
	}); !errors.Is(err, sharelinks.ErrBadInput) {
		t.Fatalf("oversized password got %v, want ErrBadInput", err)
	}

	pw := "autumn-lantern-7492-river"
	created, err := svc.Create(ctx, sharelinks.CreateRequest{
		OwnerID:      "usr-1",
		Path:         "secret.pdf",
		Kind:         sharelinks.KindFile,
		MaxDownloads: 1,
		Password:     pw,
	})
	if err != nil {
		t.Fatalf("Create with password: %v", err)
	}
	tok := created.Token.Value()

	// Error ordering: missing/wrong password on a file link with bad subPath MUST NOT reveal ErrBadPath!
	if _, err := svc.Redeem(ctx, tok, "", "bad/subpath", false); !errors.Is(err, sharelinks.ErrPasswordRequired) {
		t.Fatalf("missing password + bad subpath got %v, want ErrPasswordRequired", err)
	}

	// Oversized password counts as wrong without multi-MB NFC normalization.
	if _, err := svc.Redeem(ctx, tok, strings.Repeat("x", 10_000), "", false); !errors.Is(err, sharelinks.ErrWrongPassword) {
		t.Fatalf("oversized password got %v, want ErrWrongPassword", err)
	}

	// Correct password with bad subpath still resets failedTries (and returns ErrBadPath, not consuming download).
	if _, err := svc.Redeem(ctx, tok, pw, "bad/subpath", true); !errors.Is(err, sharelinks.ErrBadPath) {
		t.Fatalf("right pw + bad subpath got %v, want ErrBadPath", err)
	}
	// Correct password with consumeDownload=false succeeds without consuming MaxDownloads=1.
	if _, err := svc.Redeem(ctx, tok, pw, "", false); err != nil {
		t.Fatalf("consumeDownload=false got %v", err)
	}

	// Concurrent brute-force wave: 12 concurrent wrong guesses MUST trip lockout at 5,
	// so EXACTLY 5 return ErrWrongPassword and 7 return ErrTooManyAttempts (zero bypass!).
	var wrongCount, lockedCount atomic.Int32
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			_, err := svc.Redeem(ctx, tok, "wrong-password-123456", "", true)
			switch {
			case errors.Is(err, sharelinks.ErrWrongPassword):
				wrongCount.Add(1)
			case errors.Is(err, sharelinks.ErrTooManyAttempts):
				lockedCount.Add(1)
			default:
				t.Errorf("unexpected brute-force error: %v", err)
			}
		})
	}
	wg.Wait()
	if wrongCount.Load() != 5 || lockedCount.Load() != 7 {
		t.Fatalf("concurrent brute-force: wrong=%d locked=%d, want 5 and 7", wrongCount.Load(), lockedCount.Load())
	}

	// Even the RIGHT password is blocked during lockout.
	if _, err := svc.Redeem(ctx, tok, pw, "", true); !errors.Is(err, sharelinks.ErrTooManyAttempts) {
		t.Fatalf("locked link got %v, want ErrTooManyAttempts", err)
	}

	// Advance past first 15m lockout; trigger a second lockout to verify escalating backoff (30m).
	mu.Lock()
	now = now.Add(16 * time.Minute)
	mu.Unlock()
	for range 5 {
		if _, err := svc.Redeem(ctx, tok, "wrong-password-222222", "", true); !errors.Is(err, sharelinks.ErrWrongPassword) {
			t.Fatalf("second wave wrong password got %v, want ErrWrongPassword", err)
		}
	}
	mu.Lock()
	now = now.Add(20 * time.Minute) // still inside 30m escalated lockout!
	mu.Unlock()
	if _, err := svc.Redeem(ctx, tok, pw, "", true); !errors.Is(err, sharelinks.ErrTooManyAttempts) {
		t.Fatalf("escalated 30m lockout expired early: got %v, want ErrTooManyAttempts", err)
	}

	// Advance past 30m lockout: 10 concurrent correct downloaders race for MaxDownloads=1 -> EXACTLY 1 wins!
	mu.Lock()
	now = now.Add(15 * time.Minute)
	mu.Unlock()

	var wins, invalid atomic.Int32
	for range 10 {
		wg.Go(func() {
			_, err := svc.Redeem(ctx, tok, pw, "", true)
			switch {
			case err == nil:
				wins.Add(1)
			case errors.Is(err, sharelinks.ErrInvalidLink):
				invalid.Add(1)
			default:
				t.Errorf("unexpected race error: %v", err)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 || invalid.Load() != 9 {
		t.Fatalf("MaxDownloads=1 race: wins=%d invalid=%d, want 1 and 9", wins.Load(), invalid.Load())
	}

	// Exhausted password-protected link returns ErrInvalidLink (NOT ErrPasswordRequired!).
	if _, err := svc.Redeem(ctx, tok, "", "", false); !errors.Is(err, sharelinks.ErrInvalidLink) {
		t.Fatalf("exhausted link without password got %v, want ErrInvalidLink", err)
	}
}

func TestValidationQuotaExhaustedCapacityAndOwnerIsolation(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	svc := sharelinks.New(func() time.Time { return now })

	// Invalid inputs: OwnerID, Kind, TTL, MaxDownloads, bad tokens.
	for _, req := range []sharelinks.CreateRequest{
		{OwnerID: "", Path: "a.txt", Kind: sharelinks.KindFile},
		{OwnerID: " usr-1 ", Path: "a.txt", Kind: sharelinks.KindFile},
		{OwnerID: "usr\n1", Path: "a.txt", Kind: sharelinks.KindFile},
		{OwnerID: strings.Repeat("u", 129), Path: "a.txt", Kind: sharelinks.KindFile},
		{OwnerID: "usr-1", Path: "a.txt", Kind: sharelinks.Kind("symlink")},
		{OwnerID: "usr-1", Path: "a.txt", Kind: sharelinks.KindFile, TTL: time.Minute},
		{OwnerID: "usr-1", Path: "a.txt", Kind: sharelinks.KindFile, TTL: sharelinks.MaxTTL + time.Second},
		{OwnerID: "usr-1", Path: "a.txt", Kind: sharelinks.KindFile, MaxDownloads: -1},
		{OwnerID: "usr-1", Path: "a.txt", Kind: sharelinks.KindFile, MaxDownloads: sharelinks.MaxDownloadsCap + 1},
	} {
		if _, err := svc.Create(ctx, req); !errors.Is(err, sharelinks.ErrBadInput) {
			t.Errorf("Create(%+v) got %v, want ErrBadInput", req, err)
		}
	}
	for _, badTok := range []string{"", "   ", strings.Repeat("t", 129), "unknown-valid-looking-token"} {
		if _, err := svc.Redeem(ctx, badTok, "", "", false); !errors.Is(err, sharelinks.ErrInvalidLink) {
			t.Errorf("Redeem(%q) got %v, want ErrInvalidLink", badTok, err)
		}
	}

	// Fill owner quota to MaxLinksPerOwner (200), verify 201st fails with ErrTooManyLinks,
	// then exhaust 1 link and verify capacity is freed immediately!
	var firstTok string
	for i := range sharelinks.MaxLinksPerOwner {
		c, err := svc.Create(ctx, sharelinks.CreateRequest{
			OwnerID:      "usr-quota",
			Path:         fmt.Sprintf("file-%03d.txt", i),
			Kind:         sharelinks.KindFile,
			MaxDownloads: 1,
		})
		if err != nil {
			t.Fatalf("Create %d: %v", i, err)
		}
		if i == 0 {
			firstTok = c.Token.Value()
		}
	}
	if _, err := svc.Create(ctx, sharelinks.CreateRequest{
		OwnerID: "usr-quota", Path: "overflow.txt", Kind: sharelinks.KindFile,
	}); !errors.Is(err, sharelinks.ErrTooManyLinks) {
		t.Fatalf("201st link got %v, want ErrTooManyLinks", err)
	}
	// Exhaust link 0 -> frees 1 slot immediately AND disappears from ListForOwner.
	if _, err := svc.Redeem(ctx, firstTok, "", "", true); err != nil {
		t.Fatalf("exhaust link 0: %v", err)
	}
	if got := len(svc.ListForOwner("usr-quota")); got != sharelinks.MaxLinksPerOwner-1 {
		t.Fatalf("ListForOwner after exhaustion got %d, want %d", got, sharelinks.MaxLinksPerOwner-1)
	}
	if _, err := svc.Create(ctx, sharelinks.CreateRequest{
		OwnerID: "usr-quota", Path: "replacement.txt", Kind: sharelinks.KindFile,
	}); err != nil {
		t.Fatalf("Create after exhaustion should succeed: %v", err)
	}

	// Multi-owner isolation & newest-first ordering in ListForOwner.
	c1, err := svc.Create(ctx, sharelinks.CreateRequest{OwnerID: "usr-sort", Path: "old.txt", Kind: sharelinks.KindFile})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	c2, err := svc.Create(ctx, sharelinks.CreateRequest{OwnerID: "usr-sort", Path: "new.txt", Kind: sharelinks.KindFile, TTL: sharelinks.MaxTTL})
	if err != nil {
		t.Fatal(err)
	}
	list := svc.ListForOwner("usr-sort")
	if len(list) != 2 || list[0].ID != c2.Link.ID || list[1].ID != c1.Link.ID {
		t.Fatalf("ListForOwner order/isolation wrong: %+v", list)
	}
	if c1.Link.ExpiresAt.Sub(c1.Link.CreatedAt) != sharelinks.DefaultTTL {
		t.Fatalf("default TTL got %v, want %v", c1.Link.ExpiresAt.Sub(c1.Link.CreatedAt), sharelinks.DefaultTTL)
	}

	// Expire c1 (24h default) while c2 (30d) remains active; RevokeAllForOwner counts ONLY active (1).
	now = now.Add(sharelinks.DefaultTTL + time.Second)
	if n := svc.RevokeAllForOwner("usr-sort"); n != 1 {
		t.Fatalf("RevokeAllForOwner counted %d active links, want 1", n)
	}
	if _, err := svc.Redeem(ctx, c2.Token.Value(), "", "", false); !errors.Is(err, sharelinks.ErrInvalidLink) {
		t.Fatalf("revoked c2 still valid: %v", err)
	}
}
