package mfa

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRFC6238TestVectorAndPre1970Guard(t *testing.T) {
	secret := []byte("12345678901234567890")
	if got := GenerateTOTPCode(secret, time.Unix(59, 0).UTC()); got != "287082" {
		t.Fatalf("RFC 6238 T=59 code = %q, want 287082", got)
	}
	if got := GenerateTOTPCode(secret, time.Unix(1111111109, 0).UTC()); got != "081804" {
		t.Fatalf("RFC 6238 T=1111111109 code = %q, want 081804", got)
	}
	if got := GenerateTOTPCode(secret, time.Unix(-10, 0).UTC()); got != "" {
		t.Fatalf("pre-1970 GenerateTOTPCode = %q, want empty", got)
	}
}

func TestTOTPEnrollmentBruteForceCapReplayExponentialLockoutRecoveryAndRedaction(t *testing.T) {
	now := time.Date(2026, 12, 24, 16, 0, 0, 0, time.UTC)
	mgr := NewTOTPManager(func() time.Time { return now })

	// Colon in accountName MUST be percent-escaped (%3A) in otpauth URI!
	enrColon, err := mgr.StartEnrollment("acct-1", "evil:alice")
	if err != nil {
		t.Fatalf("StartEnrollment(colon): %v", err)
	}
	if strings.Contains(enrColon.URI(), "evil:alice") || !strings.Contains(enrColon.URI(), "evil%3Aalice") {
		t.Fatalf("otpauth URI failed to escape colon: %s", enrColon.URI())
	}

	// 5 wrong confirmation attempts MUST wipe pending enrollment and return ErrRateLimited!
	for i := range MaxFailedAttempts - 1 {
		if _, err := mgr.ConfirmEnrollment("acct-1", "000000"); !errors.Is(err, ErrInvalidCode) {
			t.Fatalf("confirm attempt %d err = %v, want ErrInvalidCode", i, err)
		}
	}
	if _, err := mgr.ConfirmEnrollment("acct-1", "000000"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("5th confirm attempt err = %v, want ErrRateLimited", err)
	}
	if _, err := mgr.ConfirmEnrollment("acct-1", "000000"); !errors.Is(err, ErrEnrollmentNotFound) {
		t.Fatalf("pending enrollment not wiped after lockout: %v", err)
	}

	// Start fresh enrollment and verify all redaction surfaces (String, GoString, slog, JSON, Text).
	enr, err := mgr.StartEnrollment("acct-1", "Vlad")
	if err != nil {
		t.Fatalf("StartEnrollment: %v", err)
	}
	if strings.Contains(enr.String(), enr.Secret()) || strings.Contains(enr.GoString(), enr.Secret()) {
		t.Fatalf("Enrollment leaked secret in formatting")
	}
	if _, err := json.Marshal(enr); err == nil {
		t.Fatalf("expected json.Marshal(Enrollment) to fail")
	}
	if _, err := enr.MarshalText(); err == nil {
		t.Fatalf("expected Enrollment.MarshalText to fail")
	}
	var logBuf bytes.Buffer
	slog.New(slog.NewJSONHandler(&logBuf, nil)).Info("enroll", "enrollment", enr)
	if strings.Contains(logBuf.String(), enr.Secret()) {
		t.Fatalf("slog.JSONHandler leaked TOTP secret")
	}

	rawSecret, err := base32NoPad.DecodeString(enr.Secret())
	if err != nil {
		t.Fatalf("DecodeString: %v", err)
	}
	code0 := GenerateTOTPCode(rawSecret, now)
	recovery, err := mgr.ConfirmEnrollment("acct-1", code0)
	if err != nil {
		t.Fatalf("ConfirmEnrollment: %v", err)
	}
	codes := recovery.Codes()
	if len(codes) != RecoveryCodeCount {
		t.Fatalf("got %d recovery codes, want %d", len(codes), RecoveryCodeCount)
	}
	if _, err := recovery.MarshalText(); err == nil {
		t.Fatalf("expected RecoveryCodes.MarshalText to fail")
	}

	// Replaying confirmation code MUST fail with ErrCodeReplayed.
	if err := mgr.VerifyCode("acct-1", code0); !errors.Is(err, ErrCodeReplayed) {
		t.Fatalf("replay confirmation code err = %v, want ErrCodeReplayed", err)
	}

	// Advance +30s: code1 succeeds, replay fails.
	now = now.Add(30 * time.Second)
	code1 := GenerateTOTPCode(rawSecret, now)
	if err := mgr.VerifyCode("acct-1", code1); err != nil {
		t.Fatalf("VerifyCode(step+1): %v", err)
	}
	if err := mgr.VerifyCode("acct-1", code1); !errors.Is(err, ErrCodeReplayed) {
		t.Fatalf("replay step+1 err = %v, want ErrCodeReplayed", err)
	}

	// Clock skew: step+1 code accepted ahead of time, then current step (older than accepted) rejected!
	now = now.Add(30 * time.Second)
	futureCode := GenerateTOTPCode(rawSecret, now.Add(30*time.Second))
	curCode := GenerateTOTPCode(rawSecret, now)
	if err := mgr.VerifyCode("acct-1", futureCode); err != nil {
		t.Fatalf("VerifyCode(skew +1): %v", err)
	}
	if err := mgr.VerifyCode("acct-1", curCode); !errors.Is(err, ErrCodeReplayed) {
		t.Fatalf("older step after +1 accepted err = %v, want ErrCodeReplayed", err)
	}

	// Recovery code works once (even uppercase/without dashes), then fails permanently.
	if err := mgr.VerifyRecoveryCode("acct-1", strings.ToUpper(strings.ReplaceAll(codes[0], "-", " "))); err != nil {
		t.Fatalf("VerifyRecoveryCode: %v", err)
	}
	if err := mgr.VerifyRecoveryCode("acct-1", codes[0]); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("reuse recovery code err = %v, want ErrInvalidCode", err)
	}

	// Exponential lockout: 1st lockout = 1m, 2nd consecutive lockout = 2m!
	for range MaxFailedAttempts {
		_ = mgr.VerifyCode("acct-1", "000000")
	}
	now = now.Add(30 * time.Second)
	if err := mgr.VerifyCode("acct-1", GenerateTOTPCode(rawSecret, now)); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected 1st lockout active at +30s, got %v", err)
	}
	now = now.Add(35 * time.Second) // past 1m lockout
	for range MaxFailedAttempts {
		_ = mgr.VerifyCode("acct-1", "000000")
	}
	// At +90s into 2nd lockout (2m duration), MUST still be locked!
	now = now.Add(90 * time.Second)
	if err := mgr.VerifyCode("acct-1", GenerateTOTPCode(rawSecret, now)); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected 2nd exponential lockout (2m) active at +90s, got %v", err)
	}
	now = now.Add(40 * time.Second) // past 2m
	if err := mgr.VerifyCode("acct-1", GenerateTOTPCode(rawSecret, now)); err != nil {
		t.Fatalf("VerifyCode after 2nd lockout expired: %v", err)
	}

	// RegenerateRecoveryCodes requires account-bound CredentialProof.
	wrongProof, _ := NewVerifiedCredentialProof("acct-other")
	if _, err := mgr.RegenerateRecoveryCodes("acct-1", wrongProof); !errors.Is(err, ErrProofRequired) {
		t.Fatalf("wrong-account proof err = %v, want ErrProofRequired", err)
	}
	goodProof, _ := NewVerifiedCredentialProof("acct-1")
	regen, err := mgr.RegenerateRecoveryCodes("acct-1", goodProof)
	if err != nil {
		t.Fatalf("RegenerateRecoveryCodes: %v", err)
	}
	// Old recovery code MUST no longer work after regeneration.
	if err := mgr.VerifyRecoveryCode("acct-1", codes[1]); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("old recovery code worked after regeneration: %v", err)
	}
	if err := mgr.VerifyRecoveryCode("acct-1", regen.Codes()[0]); err != nil {
		t.Fatalf("regenerated recovery code failed: %v", err)
	}

	// Disable requires matching CredentialProof.
	if err := mgr.Disable("acct-1", CredentialProof{}); !errors.Is(err, ErrProofRequired) {
		t.Fatalf("Disable empty proof err = %v, want ErrProofRequired", err)
	}
	if err := mgr.Disable("acct-1", goodProof); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	if mgr.IsEnabled("acct-1") {
		t.Fatalf("TOTP still enabled after Disable")
	}
}

func TestConcurrentTOTPReplayAndRecoveryDoubleSpendRace(t *testing.T) {
	now := time.Date(2026, 12, 24, 16, 0, 0, 0, time.UTC)
	mgr := NewTOTPManager(func() time.Time { return now })
	enr, _ := mgr.StartEnrollment("acct-race", "Vlad")
	rawSecret, _ := base32NoPad.DecodeString(enr.Secret())
	rec, err := mgr.ConfirmEnrollment("acct-race", GenerateTOTPCode(rawSecret, now))
	if err != nil {
		t.Fatalf("ConfirmEnrollment: %v", err)
	}

	// 16 goroutines submit the SAME next-step TOTP code simultaneously: ONLY 1 may succeed!
	now = now.Add(30 * time.Second)
	code := GenerateTOTPCode(rawSecret, now)
	var (
		wg        sync.WaitGroup
		totpOK    atomic.Int32
		recCodeOK atomic.Int32
	)
	for range 16 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if err := mgr.VerifyCode("acct-race", code); err == nil {
				totpOK.Add(1)
			}
		}()
		go func() {
			defer wg.Done()
			if err := mgr.VerifyRecoveryCode("acct-race", rec.Codes()[0]); err == nil {
				recCodeOK.Add(1)
			}
		}()
	}
	wg.Wait()

	if totpOK.Load() != 1 {
		t.Fatalf("concurrent TOTP replay: %d succeeded, want 1", totpOK.Load())
	}
	if recCodeOK.Load() != 1 {
		t.Fatalf("concurrent recovery double-spend: %d succeeded, want 1", recCodeOK.Load())
	}
}

func TestScopedAPITokensFailClosedNegativeLifetimeRedactionAndRace(t *testing.T) {
	now := time.Date(2026, 12, 24, 16, 0, 0, 0, time.UTC)
	store := NewTokenStore(func() time.Time { return now })

	// Unknown scope and negative lifetime MUST be rejected.
	if _, err := store.Create("acct-1", "Bad", []Scope{"admin:all"}, 24*time.Hour); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("unknown scope err = %v, want ErrInvalidScope", err)
	}
	if _, err := store.Create("acct-1", "Past", []Scope{ScopeStatusRead}, -time.Minute); !errors.Is(err, ErrInvalidLifetime) {
		t.Fatalf("negative lifetime err = %v, want ErrInvalidLifetime", err)
	}

	issued, err := store.Create("acct-1", "Backup Script", []Scope{ScopeStatusRead, ScopeBackupsRun}, 7*24*time.Hour)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if issued.Meta().IsStepUpEligible() {
		t.Fatalf("API token must NEVER be step-up eligible")
	}
	if strings.Contains(issued.String(), issued.RawToken()) || strings.Contains(issued.GoString(), issued.RawToken()) {
		t.Fatalf("IssuedAPIToken leaked raw token")
	}
	if _, err := json.Marshal(issued); err == nil {
		t.Fatalf("expected json.Marshal(IssuedAPIToken) to fail")
	}
	if _, err := issued.MarshalText(); err == nil {
		t.Fatalf("expected IssuedAPIToken.MarshalText to fail")
	}

	// Empty requiredScope MUST fail closed with ErrInvalidScope!
	if _, err := store.Validate(issued.RawToken(), ""); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("Validate(empty scope) err = %v, want ErrInvalidScope", err)
	}
	if _, err := store.Validate(issued.RawToken(), ScopeBackupsRun); err != nil {
		t.Fatalf("Validate(granted scope): %v", err)
	}
	if _, err := store.Validate(issued.RawToken(), ScopeFilesWrite); !errors.Is(err, ErrInsufficientScope) {
		t.Fatalf("Validate(ungranted scope) err = %v, want ErrInsufficientScope", err)
	}

	// Concurrent Create/Validate/List/Revoke under -race.
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			tok, err := store.Create("acct-race", "Worker", []Scope{ScopeFilesRead}, 0)
			if err != nil {
				t.Errorf("concurrent Create %d: %v", idx, err)
				return
			}
			_, _ = store.Validate(tok.RawToken(), ScopeFilesRead)
			_ = store.ListForAccount("acct-race")
			_ = store.Revoke("acct-race", tok.Meta().ID)
		}(i)
	}
	wg.Wait()

	// Exact expiry boundary (now == ExpiresAt) MUST fail.
	now = now.Add(7 * 24 * time.Hour)
	if _, err := store.Validate(issued.RawToken(), ScopeStatusRead); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("Validate at exact expiry err = %v, want ErrInvalidToken", err)
	}
}
