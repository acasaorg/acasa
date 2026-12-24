// Package mfa implements optional RFC 6238 TOTP authenticator codes (with
// enrollment attempt caps, monotonic replay protection, exponential lockout,
// salted 80-bit single-use Crockford recovery codes, and recovery regeneration)
// and narrowly scoped fail-closed revocable API tokens for acasa accounts.
//
// Security boundaries:
//   - Callers MUST invoke TOTP verification only after verifying the account's
//     primary credential so unauthenticated strangers cannot trigger lockouts.
//   - Callers MUST enforce current account role/app/folder permissions both when
//     minting API token scopes and when authorizing validated API token requests.
//   - For admin accounts, CredentialProof for Disable / RegenerateRecoveryCodes
//     must be backed by acasa-hostd step-up proof (docs/architecture/root-boundary.md).
//
// See docs/architecture/accounts.md and docs/design/2026-12-24-totp-and-api-tokens.md.
package mfa

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 / RFC 4226 TOTP standard interoperability with authenticator apps
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/acasaorg/acasa/internal/brand"
)

const (
	// TOTPPeriod is the standard 30-second RFC 6238 time step.
	TOTPPeriod = 30 * time.Second
	// TOTPDigits is the standard 6-digit authenticator code length.
	TOTPDigits = 6
	// TOTPSecretBytes is the 160-bit (20-byte) secret size recommended by RFC 4226.
	TOTPSecretBytes = 20
	// EnrollmentTTL bounds how long an unconfirmed TOTP enrollment remains valid.
	EnrollmentTTL = 10 * time.Minute
	// RecoveryCodeCount is the number of single-use backup codes generated on activation.
	RecoveryCodeCount = 8
	// MaxFailedAttempts locks out TOTP verification (or wipes a pending enrollment)
	// after 5 consecutive failed attempts.
	MaxFailedAttempts = 5
	// BaseLockoutDuration is the first lockout window (1m); consecutive lockouts
	// escalate exponentially up to MaxLockoutDuration (30m).
	BaseLockoutDuration = 1 * time.Minute
	// MaxLockoutDuration caps the exponential TOTP lockout window at 30 minutes.
	MaxLockoutDuration = 30 * time.Minute

	// MaxPendingEnrollments bounds unconfirmed TOTP enrollments in memory.
	MaxPendingEnrollments = 1024
	// MaxTokensPerAccount caps active scoped API tokens per account.
	MaxTokensPerAccount = 32
	// MaxTotalTokens caps total API tokens across all accounts in memory.
	MaxTotalTokens = 10000
	// DefaultTokenLifetime is used when TokenStore.Create receives lifetime == 0.
	DefaultTokenLifetime = 90 * 24 * time.Hour
	// MaxTokenLifetime caps scoped API token expiration (1 year).
	MaxTokenLifetime = 365 * 24 * time.Hour

	maxLabelLen     = 64
	maxAccountIDLen = 128
	recoveryDomain  = "acasa-recovery-v1:"
)

var (
	// ErrInvalidAccountID is returned when an account ID is empty, untrimmed, or too long.
	ErrInvalidAccountID = errors.New("invalid account ID")
	// ErrInvalidCode is returned when a TOTP or recovery code is wrong or malformed.
	ErrInvalidCode = errors.New("authenticator or recovery code is invalid")
	// ErrCodeReplayed is returned when a TOTP code for an already-used or older time step is submitted.
	ErrCodeReplayed = errors.New("authenticator code was already used")
	// ErrRateLimited is returned when an account has too many consecutive failed TOTP attempts.
	ErrRateLimited = errors.New("too many wrong authenticator codes; try again later")
	// ErrNotEnrolled is returned when an account does not have active TOTP enabled.
	ErrNotEnrolled = errors.New("authenticator is not enabled for this account")
	// ErrAlreadyEnrolled is returned when starting enrollment while TOTP is already active.
	ErrAlreadyEnrolled = errors.New("authenticator is already enabled for this account")
	// ErrEnrollmentNotFound is returned when no pending enrollment exists or it expired.
	ErrEnrollmentNotFound = errors.New("no active authenticator enrollment found")
	// ErrEnrollmentLimitReached is returned when too many unconfirmed enrollments are pending.
	ErrEnrollmentLimitReached = errors.New("pending authenticator enrollment limit reached")
	// ErrProofRequired is returned when disabling TOTP or regenerating recovery codes without an account-bound CredentialProof.
	ErrProofRequired = errors.New("current credential confirmation is required")
	// ErrInvalidScope is returned when an API token requests or validates an unknown or empty scope.
	ErrInvalidScope = errors.New("invalid API token scope")
	// ErrInvalidLifetime is returned when a token lifetime is negative or exceeds MaxTokenLifetime.
	ErrInvalidLifetime = errors.New("invalid API token lifetime")
	// ErrInvalidToken is returned when an API token is unknown, expired, or revoked.
	ErrInvalidToken = errors.New("API token is invalid or expired")
	// ErrInsufficientScope is returned when an API token lacks the required scope.
	ErrInsufficientScope = errors.New("API token does not grant the required scope")
	// ErrTokenLimitReached is returned when an account or server token cap is reached.
	ErrTokenLimitReached = errors.New("API token limit reached")
	// ErrInvalidLabel is returned when a token label or account label is malformed.
	ErrInvalidLabel = errors.New("invalid label")

	base32NoPad      = base32.StdEncoding.WithPadding(base32.NoPadding)
	crockfordCharset = "0123456789abcdefghjkmnpqrstvwxyz"
)

// CredentialProof attests that the caller verified accountID's current password
// or passkey (and for admins, verified step-up proof with acasa-hostd).
// Using a typed, account-bound struct prevents accidental bare-boolean errors.
type CredentialProof struct {
	accountID string
	verified  bool
}

// NewVerifiedCredentialProof constructs a CredentialProof bound to accountID
// after the caller has verified the account's current password/passkey (or hostd proof).
func NewVerifiedCredentialProof(accountID string) (CredentialProof, error) {
	if err := validateAccountID(accountID); err != nil {
		return CredentialProof{}, err
	}
	return CredentialProof{accountID: accountID, verified: true}, nil
}

func (p CredentialProof) matches(accountID string) bool {
	return p.verified && p.accountID != "" && p.accountID == accountID
}

// Enrollment holds the one-time secret and otpauth:// URI returned during
// StartEnrollment. Raw secrets are unexported and accessed via explicit getters;
// fmt, slog, JSON, and text marshaling refuse or redact all secret material.
type Enrollment struct {
	accountID string
	secret    string
	uri       string
	expiresAt time.Time
}

// AccountID returns the enrolling account ID.
func (e Enrollment) AccountID() string { return e.accountID }

// Secret returns the base32-encoded 160-bit TOTP secret for one-time manual setup.
func (e Enrollment) Secret() string { return e.secret }

// URI returns the otpauth:// QR provisioning URI for one-time setup.
func (e Enrollment) URI() string { return e.uri }

// ExpiresAt returns when the unconfirmed enrollment expires.
func (e Enrollment) ExpiresAt() time.Time { return e.expiresAt }

// String redacts secret and URI.
func (e Enrollment) String() string {
	return fmt.Sprintf("Enrollment{AccountID:%q, ExpiresAt:%s, Secret:<redacted>}", e.accountID, e.expiresAt.Format(time.RFC3339))
}

// GoString redacts secret and URI.
func (e Enrollment) GoString() string { return e.String() }

// LogValue redacts secret and URI for slog.
func (e Enrollment) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("account_id", e.accountID),
		slog.Time("expires_at", e.expiresAt),
	)
}

// MarshalJSON refuses to serialize Enrollment secret material.
func (Enrollment) MarshalJSON() ([]byte, error) {
	return nil, errors.New("refusing to serialize TOTP Enrollment secret to JSON")
}

// MarshalText refuses to serialize Enrollment secret material.
func (Enrollment) MarshalText() ([]byte, error) {
	return nil, errors.New("refusing to serialize TOTP Enrollment secret to text")
}

// RecoveryCodes holds the one-time plaintext single-use recovery codes returned
// once upon TOTP activation or regeneration.
type RecoveryCodes struct {
	codes []string
}

// Codes returns a fresh copy of the one-time plaintext recovery codes.
func (r RecoveryCodes) Codes() []string { return slices.Clone(r.codes) }

// String redacts recovery codes.
func (r RecoveryCodes) String() string {
	return fmt.Sprintf("RecoveryCodes{count:%d, codes:<redacted>}", len(r.codes))
}

// GoString redacts recovery codes.
func (r RecoveryCodes) GoString() string { return r.String() }

// LogValue redacts recovery codes for slog.
func (r RecoveryCodes) LogValue() slog.Value {
	return slog.GroupValue(slog.Int("recovery_code_count", len(r.codes)))
}

// MarshalJSON refuses to serialize recovery codes.
func (RecoveryCodes) MarshalJSON() ([]byte, error) {
	return nil, errors.New("refusing to serialize RecoveryCodes to JSON")
}

// MarshalText refuses to serialize recovery codes.
func (RecoveryCodes) MarshalText() ([]byte, error) {
	return nil, errors.New("refusing to serialize RecoveryCodes to text")
}

type pendingEnrollment struct {
	secret         []byte
	expiresAt      time.Time
	failedAttempts int
}

type saltedRecoveryHash struct {
	salt [16]byte
	hash [32]byte
}

type activeTOTP struct {
	secret              []byte
	enabledAt           time.Time
	lastAcceptedStep    int64
	hasAcceptedStep     bool
	recovery            []saltedRecoveryHash
	failedAttempts      int
	consecutiveLockouts int
	lockedUntil         time.Time
}

// TOTPManager manages optional RFC 6238 authenticator enrollment, verification,
// replay prevention, exponential rate limiting, and salted recovery codes.
type TOTPManager struct {
	mu      sync.Mutex
	now     func() time.Time
	pending map[string]*pendingEnrollment
	active  map[string]*activeTOTP
}

// NewTOTPManager creates a TOTPManager. If now is nil, time.Now is used.
func NewTOTPManager(now func() time.Time) *TOTPManager {
	if now == nil {
		now = time.Now
	}
	return &TOTPManager{
		now:     now,
		pending: make(map[string]*pendingEnrollment),
		active:  make(map[string]*activeTOTP),
	}
}

// StartEnrollment generates a fresh 160-bit TOTP secret and otpauth:// URI for
// accountID. TOTP does not become active until ConfirmEnrollment verifies a code.
func (m *TOTPManager) StartEnrollment(accountID, accountName string) (Enrollment, error) {
	if err := validateAccountID(accountID); err != nil {
		return Enrollment{}, err
	}
	cleanName, err := sanitizeLabel(accountName)
	if err != nil {
		return Enrollment{}, err
	}

	rawSecret := make([]byte, TOTPSecretBytes)
	if _, err := rand.Read(rawSecret); err != nil {
		return Enrollment{}, err
	}
	b32Secret := base32NoPad.EncodeToString(rawSecret)
	uri := buildOTPAuthURI(brand.Name, cleanName, b32Secret)

	m.mu.Lock()
	defer m.mu.Unlock()
	if _, already := m.active[accountID]; already {
		clear(rawSecret)
		return Enrollment{}, ErrAlreadyEnrolled
	}
	now := m.now().UTC()
	m.sweepPendingLocked(now)
	if old, existed := m.pending[accountID]; existed {
		clear(old.secret)
		delete(m.pending, accountID)
	}
	if len(m.pending) >= MaxPendingEnrollments {
		clear(rawSecret)
		return Enrollment{}, ErrEnrollmentLimitReached
	}

	exp := now.Add(EnrollmentTTL)
	m.pending[accountID] = &pendingEnrollment{
		secret:    rawSecret,
		expiresAt: exp,
	}
	return Enrollment{
		accountID: accountID,
		secret:    b32Secret,
		uri:       uri,
		expiresAt: exp,
	}, nil
}

// ConfirmEnrollment verifies a 6-digit code against the pending enrollment,
// activates TOTP with monotonic replay tracking starting at the confirmed step,
// and returns 8 one-time single-use salted Crockford recovery codes.
// After MaxFailedAttempts wrong confirmation guesses, the pending enrollment is
// wiped and deleted to defeat online 6-digit brute force during enrollment.
func (m *TOTPManager) ConfirmEnrollment(accountID, code string) (RecoveryCodes, error) {
	if err := validateAccountID(accountID); err != nil {
		return RecoveryCodes{}, err
	}
	digits, validFmt := cleanDigits(code)

	m.mu.Lock()
	defer m.mu.Unlock()
	if _, already := m.active[accountID]; already {
		return RecoveryCodes{}, ErrAlreadyEnrolled
	}
	pend, exists := m.pending[accountID]
	if !exists {
		return RecoveryCodes{}, ErrEnrollmentNotFound
	}
	now := m.now().UTC()
	if !now.Before(pend.expiresAt) {
		clear(pend.secret)
		delete(m.pending, accountID)
		return RecoveryCodes{}, ErrEnrollmentNotFound
	}

	if !validFmt {
		return RecoveryCodes{}, m.recordPendingFailureLocked(accountID, pend)
	}

	matchedStep, matched, _ := matchTOTPWindow(pend.secret, digits, now, false, 0)
	if !matched {
		return RecoveryCodes{}, m.recordPendingFailureLocked(accountID, pend)
	}

	plainCodes, salted, err := generateRecoveryCodes(accountID, RecoveryCodeCount)
	if err != nil {
		return RecoveryCodes{}, err
	}

	secretCopy := slices.Clone(pend.secret)
	clear(pend.secret)
	delete(m.pending, accountID)

	m.active[accountID] = &activeTOTP{
		secret:           secretCopy,
		enabledAt:        now,
		lastAcceptedStep: matchedStep,
		hasAcceptedStep:  true,
		recovery:         salted,
	}
	return RecoveryCodes{codes: plainCodes}, nil
}

func (m *TOTPManager) recordPendingFailureLocked(accountID string, pend *pendingEnrollment) error {
	pend.failedAttempts++
	if pend.failedAttempts >= MaxFailedAttempts {
		clear(pend.secret)
		delete(m.pending, accountID)
		return ErrRateLimited
	}
	return ErrInvalidCode
}

// VerifyCode verifies a 6-digit TOTP code for accountID within a ±1 time-step
// clock-skew window, choosing the earliest fresh matching step strictly greater
// than lastAcceptedStep, rejecting replayed/older steps, and applying
// exponential per-account lockout after 5 consecutive failures.
//
// Callers MUST only invoke VerifyCode after primary credential verification.
func (m *TOTPManager) VerifyCode(accountID, code string) error {
	if err := validateAccountID(accountID); err != nil {
		return err
	}
	digits, validFmt := cleanDigits(code)

	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.active[accountID]
	if !ok {
		return ErrNotEnrolled
	}
	now := m.now().UTC()
	if !st.lockedUntil.IsZero() && now.Before(st.lockedUntil) {
		return ErrRateLimited
	}
	if !validFmt {
		m.recordFailureLocked(st, now)
		return ErrInvalidCode
	}

	matchedStep, matchedFresh, matchedReplayed := matchTOTPWindow(st.secret, digits, now, st.hasAcceptedStep, st.lastAcceptedStep)
	if !matchedFresh {
		m.recordFailureLocked(st, now)
		if matchedReplayed {
			return ErrCodeReplayed
		}
		return ErrInvalidCode
	}

	st.lastAcceptedStep = matchedStep
	st.hasAcceptedStep = true
	st.failedAttempts = 0
	st.consecutiveLockouts = 0
	st.lockedUntil = time.Time{}
	return nil
}

// VerifyRecoveryCode verifies and consumes one single-use salted Crockford
// recovery code in constant time across all stored recovery hashes, sharing the
// account's exponential rate limit.
func (m *TOTPManager) VerifyRecoveryCode(accountID, code string) error {
	if err := validateAccountID(accountID); err != nil {
		return err
	}
	normCode := normalizeRecoveryCode(code)

	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.active[accountID]
	if !ok {
		return ErrNotEnrolled
	}
	now := m.now().UTC()
	if !st.lockedUntil.IsZero() && now.Before(st.lockedUntil) {
		return ErrRateLimited
	}
	if len(normCode) != 16 {
		m.recordFailureLocked(st, now)
		return ErrInvalidCode
	}

	matchIdx := -1
	// Evaluate every remaining salted recovery hash without early return.
	for i := range st.recovery {
		cand := hashRecoveryCode(accountID, st.recovery[i].salt, normCode)
		if subtle.ConstantTimeCompare(cand[:], st.recovery[i].hash[:]) == 1 {
			matchIdx = i
		}
	}
	if matchIdx < 0 {
		m.recordFailureLocked(st, now)
		return ErrInvalidCode
	}

	// Zero and remove consumed recovery code permanently.
	st.recovery[matchIdx] = saltedRecoveryHash{}
	st.recovery = slices.Delete(st.recovery, matchIdx, matchIdx+1)
	st.failedAttempts = 0
	st.consecutiveLockouts = 0
	st.lockedUntil = time.Time{}
	return nil
}

// RegenerateRecoveryCodes replaces all existing recovery codes for an active
// TOTP account with 8 fresh salted 80-bit Crockford codes, preserving replay
// and lockout state. Requires an account-bound CredentialProof.
func (m *TOTPManager) RegenerateRecoveryCodes(accountID string, proof CredentialProof) (RecoveryCodes, error) {
	if !proof.matches(accountID) {
		return RecoveryCodes{}, ErrProofRequired
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.active[accountID]
	if !ok {
		return RecoveryCodes{}, ErrNotEnrolled
	}
	plain, salted, err := generateRecoveryCodes(accountID, RecoveryCodeCount)
	if err != nil {
		return RecoveryCodes{}, err
	}
	clear(st.recovery)
	st.recovery = salted
	return RecoveryCodes{codes: plain}, nil
}

// Disable turns off TOTP and wipes both the secret and all recovery hashes for
// accountID. Requires an account-bound CredentialProof.
func (m *TOTPManager) Disable(accountID string, proof CredentialProof) error {
	if !proof.matches(accountID) {
		return ErrProofRequired
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if st, ok := m.active[accountID]; ok {
		clear(st.secret)
		clear(st.recovery)
		delete(m.active, accountID)
	}
	if pend, ok := m.pending[accountID]; ok {
		clear(pend.secret)
		delete(m.pending, accountID)
	}
	return nil
}

// IsEnabled reports whether TOTP is currently active for accountID.
func (m *TOTPManager) IsEnabled(accountID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.active[accountID]
	return ok
}

// RemainingRecoveryCodes returns how many unused recovery codes remain for accountID.
func (m *TOTPManager) RemainingRecoveryCodes(accountID string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.active[accountID]
	if !ok {
		return 0
	}
	return len(st.recovery)
}

func (m *TOTPManager) sweepPendingLocked(now time.Time) {
	for id, pend := range m.pending {
		if !now.Before(pend.expiresAt) {
			clear(pend.secret)
			delete(m.pending, id)
		}
	}
}

func (m *TOTPManager) recordFailureLocked(st *activeTOTP, now time.Time) {
	st.failedAttempts++
	if st.failedAttempts >= MaxFailedAttempts {
		st.failedAttempts = 0
		shift := min(st.consecutiveLockouts, 5)
		dur := min(BaseLockoutDuration<<shift, MaxLockoutDuration)
		st.lockedUntil = now.Add(dur)
		st.consecutiveLockouts++
	}
}

// GenerateTOTPCode computes the 6-digit RFC 6238 HMAC-SHA1 TOTP code for secret
// at timestamp t (returns "" for pre-1970 timestamps).
func GenerateTOTPCode(secret []byte, t time.Time) string {
	unixSec := t.UTC().Unix()
	if unixSec < 0 {
		return ""
	}
	step := unixSec / int64(TOTPPeriod/time.Second)
	return hotpCode(secret, step)
}

func hotpCode(secret []byte, counter int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(counter)) //nolint:gosec // counter >= 0 guaranteed by callers
	mac := hmac.New(sha1.New, secret)
	_, _ = mac.Write(msg[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	code := (uint32(sum[offset]&0x7f) << 24) |
		(uint32(sum[offset+1]) << 16) |
		(uint32(sum[offset+2]) << 8) |
		uint32(sum[offset+3])
	return fmt.Sprintf("%06d", code%1_000_000)
}

// matchTOTPWindow evaluates delta in {-1, 0, +1} in constant time without early
// exit. When hasAccepted is true, it picks the smallest matching step strictly
// greater than lastAccepted (preventing premature step advancement on adjacent
// code collisions); for enrollment (hasAccepted == false), it prefers delta=0,
// then -1, then +1.
func matchTOTPWindow(secret []byte, candidate string, now time.Time, hasAccepted bool, lastAccepted int64) (matchedStep int64, matchedFresh, matchedReplayed bool) {
	unixSec := now.UTC().Unix()
	if unixSec < 0 {
		return 0, false, false
	}
	baseStep := unixSec / int64(TOTPPeriod/time.Second)
	candBytes := []byte(candidate)

	var matches [3]bool // index 0 -> delta -1, index 1 -> delta 0, index 2 -> delta +1
	for i, delta := range []int64{-1, 0, 1} {
		step := baseStep + delta
		if step < 0 {
			continue
		}
		expected := []byte(hotpCode(secret, step))
		if subtle.ConstantTimeCompare(candBytes, expected) == 1 {
			matches[i] = true
		}
	}

	if hasAccepted {
		for i, delta := range []int64{-1, 0, 1} {
			if !matches[i] {
				continue
			}
			step := baseStep + delta
			if step > lastAccepted {
				return step, true, false
			}
			matchedReplayed = true
		}
		return 0, false, matchedReplayed
	}

	// Enrollment preference: current step (0), then previous (-1), then next (+1).
	for _, pref := range []struct {
		idx   int
		delta int64
	}{{1, 0}, {0, -1}, {2, 1}} {
		if matches[pref.idx] {
			return baseStep + pref.delta, true, false
		}
	}
	return 0, false, false
}

func cleanDigits(s string) (string, bool) {
	cleaned := strings.ReplaceAll(strings.TrimSpace(s), " ", "")
	cleaned = strings.ReplaceAll(cleaned, "-", "")
	if len(cleaned) != TOTPDigits {
		return "", false
	}
	for i := range len(cleaned) {
		if cleaned[i] < '0' || cleaned[i] > '9' {
			return "", false
		}
	}
	return cleaned, true
}

func generateRecoveryCodes(accountID string, count int) ([]string, []saltedRecoveryHash, error) {
	plain := make([]string, 0, count)
	hashes := make([]saltedRecoveryHash, 0, count)
	for range count {
		// 16 Crockford base32 characters = 80 bits of entropy (no ambiguous 0/O/1/I/L).
		rawBytes := make([]byte, 16)
		if _, err := rand.Read(rawBytes); err != nil {
			return nil, nil, err
		}
		var b strings.Builder
		b.Grow(16)
		for _, v := range rawBytes {
			b.WriteByte(crockfordCharset[int(v)&31]) // 32-char power-of-2 alphabet: zero modulo bias!
		}
		raw := b.String()
		formatted := raw[0:4] + "-" + raw[4:8] + "-" + raw[8:12] + "-" + raw[12:16]

		var salt [16]byte
		if _, err := rand.Read(salt[:]); err != nil {
			return nil, nil, err
		}
		plain = append(plain, formatted)
		hashes = append(hashes, saltedRecoveryHash{
			salt: salt,
			hash: hashRecoveryCode(accountID, salt, raw),
		})
	}
	return plain, hashes, nil
}

func hashRecoveryCode(accountID string, salt [16]byte, normalizedCode string) [32]byte {
	h := sha256.New()
	_, _ = h.Write([]byte(recoveryDomain))
	_, _ = h.Write([]byte(accountID))
	_, _ = h.Write([]byte(":"))
	_, _ = h.Write(salt[:])
	_, _ = h.Write([]byte(":"))
	_, _ = h.Write([]byte(normalizedCode))
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

func normalizeRecoveryCode(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "-", "")
	s = strings.ReplaceAll(s, " ", "")
	// Crockford tolerant canonicalization: O->0, I/L->1.
	s = strings.ReplaceAll(s, "o", "0")
	s = strings.ReplaceAll(s, "i", "1")
	s = strings.ReplaceAll(s, "l", "1")
	return s
}

func escapeOTPAuthSegment(s string) string {
	escaped := url.PathEscape(s)
	// Google Authenticator Key URI forbids literal ':' inside issuer or accountname.
	return strings.ReplaceAll(escaped, ":", "%3A")
}

func buildOTPAuthURI(issuer, accountName, base32Secret string) string {
	label := escapeOTPAuthSegment(issuer) + ":" + escapeOTPAuthSegment(accountName)
	q := url.Values{}
	q.Set("secret", base32Secret)
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", "6")
	q.Set("period", "30")
	encodedQuery := strings.ReplaceAll(q.Encode(), "+", "%20")
	return "otpauth://totp/" + label + "?" + encodedQuery
}

// ---- Scoped API Tokens ----

// Scope identifies a narrowly bounded permission granted to an API token.
// Administrative credential changes and root step-up are intentionally absent.
type Scope string

const (
	// ScopeStatusRead grants read-only access to server/system status and health.
	ScopeStatusRead Scope = "read:status"
	// ScopeFilesRead grants read-only access to the account's own files.
	ScopeFilesRead Scope = "read:files"
	// ScopeFilesWrite grants write/upload access to the account's own files.
	ScopeFilesWrite Scope = "write:files"
	// ScopeAppsRead grants read-only access to the account's visible apps.
	ScopeAppsRead Scope = "read:apps"
	// ScopeBackupsRead grants read-only access to backup status.
	ScopeBackupsRead Scope = "read:backups"
	// ScopeBackupsRun grants permission to trigger a scheduled backup run (never restore/key change).
	ScopeBackupsRun Scope = "run:backups"
)

var allowedScopes = map[Scope]bool{
	ScopeStatusRead:  true,
	ScopeFilesRead:   true,
	ScopeFilesWrite:  true,
	ScopeAppsRead:    true,
	ScopeBackupsRead: true,
	ScopeBackupsRun:  true,
}

// APIToken describes the non-secret metadata of a scoped API token.
type APIToken struct {
	ID         string    `json:"id"`
	AccountID  string    `json:"account_id"`
	Label      string    `json:"label"`
	Scopes     []Scope   `json:"scopes"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at,omitempty"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// IsStepUpEligible always returns false: API tokens can never satisfy admin
// password/passkey step-up verification.
func (APIToken) IsStepUpEligible() bool { return false }

// HasScope reports whether required is a valid known scope granted by the token.
func (t APIToken) HasScope(required Scope) bool {
	if required == "" || !allowedScopes[required] {
		return false
	}
	return slices.Contains(t.Scopes, required)
}

// IssuedAPIToken pairs token metadata with the one-time raw bearer secret.
// Raw secret is unexported behind RawToken(); JSON/text/fmt/slog all redact or refuse.
type IssuedAPIToken struct {
	meta     APIToken
	rawToken string
}

// Meta returns a cloned copy of the token metadata.
func (i IssuedAPIToken) Meta() APIToken { return cloneToken(i.meta) }

// RawToken returns the one-time bearer secret to show the user once upon creation.
func (i IssuedAPIToken) RawToken() string { return i.rawToken }

// String redacts RawToken.
func (i IssuedAPIToken) String() string {
	return fmt.Sprintf("IssuedAPIToken{ID:%q, AccountID:%q, Label:%q, RawToken:<redacted>}",
		i.meta.ID, i.meta.AccountID, i.meta.Label)
}

// GoString redacts RawToken.
func (i IssuedAPIToken) GoString() string { return i.String() }

// LogValue redacts RawToken for slog.
func (i IssuedAPIToken) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("token_id", i.meta.ID),
		slog.String("account_id", i.meta.AccountID),
		slog.String("label", i.meta.Label),
	)
}

// MarshalJSON refuses to serialize IssuedAPIToken raw secrets directly.
func (IssuedAPIToken) MarshalJSON() ([]byte, error) {
	return nil, errors.New("refusing to serialize IssuedAPIToken raw secret to JSON")
}

// MarshalText refuses to serialize IssuedAPIToken raw secrets directly.
func (IssuedAPIToken) MarshalText() ([]byte, error) {
	return nil, errors.New("refusing to serialize IssuedAPIToken raw secret to text")
}

type storedToken struct {
	meta      APIToken
	tokenHash [32]byte
}

// TokenStore manages creation, fail-closed scoped verification, expiration, and
// revocation of hashed API tokens.
type TokenStore struct {
	mu        sync.RWMutex
	now       func() time.Time
	byID      map[string]*storedToken
	byHash    map[[32]byte]string
	byAccount map[string]map[string]struct{}
}

// NewTokenStore creates a TokenStore. If now is nil, time.Now is used.
func NewTokenStore(now func() time.Time) *TokenStore {
	if now == nil {
		now = time.Now
	}
	return &TokenStore{
		now:       now,
		byID:      make(map[string]*storedToken),
		byHash:    make(map[[32]byte]string),
		byAccount: make(map[string]map[string]struct{}),
	}
}

// Create generates a 256-bit scoped API token for accountID, storing only its
// SHA-256 hash. Negative lifetimes are rejected with ErrInvalidLifetime;
// lifetime == 0 defaults to DefaultTokenLifetime (90 days), capped at MaxTokenLifetime.
func (s *TokenStore) Create(accountID, label string, scopes []Scope, lifetime time.Duration) (IssuedAPIToken, error) {
	if err := validateAccountID(accountID); err != nil {
		return IssuedAPIToken{}, err
	}
	cleanLabel, err := sanitizeLabel(label)
	if err != nil {
		return IssuedAPIToken{}, err
	}
	normScopes, err := validateScopes(scopes)
	if err != nil {
		return IssuedAPIToken{}, err
	}
	if lifetime < 0 || lifetime > MaxTokenLifetime {
		return IssuedAPIToken{}, fmt.Errorf("%w: must be 0..%s", ErrInvalidLifetime, MaxTokenLifetime)
	}
	if lifetime == 0 {
		lifetime = DefaultTokenLifetime
	}

	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return IssuedAPIToken{}, err
	}
	id := hex.EncodeToString(idBytes)
	rawToken := strings.ToLower(brand.Name) + "_tok_" + rand.Text() + rand.Text()
	hash := sha256.Sum256([]byte(rawToken))

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UTC()
	s.sweepExpiredLocked(now)

	if len(s.byID) >= MaxTotalTokens || len(s.byAccount[accountID]) >= MaxTokensPerAccount {
		return IssuedAPIToken{}, ErrTokenLimitReached
	}

	meta := APIToken{
		ID:        id,
		AccountID: accountID,
		Label:     cleanLabel,
		Scopes:    normScopes,
		CreatedAt: now,
		ExpiresAt: now.Add(lifetime),
	}
	s.byID[id] = &storedToken{meta: meta, tokenHash: hash}
	s.byHash[hash] = id
	if s.byAccount[accountID] == nil {
		s.byAccount[accountID] = make(map[string]struct{})
	}
	s.byAccount[accountID][id] = struct{}{}
	return IssuedAPIToken{meta: cloneToken(meta), rawToken: rawToken}, nil
}

// Validate checks a raw bearer API token, enforces expiry, and fails closed
// unless requiredScope is a valid known scope granted by the token.
func (s *TokenStore) Validate(rawToken string, requiredScope Scope) (APIToken, error) {
	if requiredScope == "" || !allowedScopes[requiredScope] {
		return APIToken{}, ErrInvalidScope
	}
	if rawToken == "" {
		return APIToken{}, ErrInvalidToken
	}
	h := sha256.Sum256([]byte(rawToken))

	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.byHash[h]
	if !ok {
		return APIToken{}, ErrInvalidToken
	}
	st, ok := s.byID[id]
	if !ok {
		delete(s.byHash, h)
		return APIToken{}, ErrInvalidToken
	}
	now := s.now().UTC()
	if !now.Before(st.meta.ExpiresAt) {
		s.deleteTokenLocked(id, st)
		return APIToken{}, ErrInvalidToken
	}
	if !st.meta.HasScope(requiredScope) {
		return APIToken{}, ErrInsufficientScope
	}
	st.meta.LastUsedAt = now
	return cloneToken(st.meta), nil
}

// Revoke deletes one token belonging to accountID.
func (s *TokenStore) Revoke(accountID, tokenID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.byID[tokenID]
	if !ok || st.meta.AccountID != accountID {
		return ErrInvalidToken
	}
	s.deleteTokenLocked(tokenID, st)
	return nil
}

// RevokeAllForAccount revokes every API token belonging to accountID.
func (s *TokenStore) RevokeAllForAccount(accountID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := s.byAccount[accountID]
	removed := 0
	for id := range ids {
		if st, ok := s.byID[id]; ok {
			delete(s.byHash, st.tokenHash)
			delete(s.byID, id)
			removed++
		}
	}
	delete(s.byAccount, accountID)
	return removed
}

// ListForAccount returns all non-expired API token metadata rows for accountID.
func (s *TokenStore) ListForAccount(accountID string) []APIToken {
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := s.now().UTC()
	var out []APIToken
	for id := range s.byAccount[accountID] {
		if st, ok := s.byID[id]; ok && now.Before(st.meta.ExpiresAt) {
			out = append(out, cloneToken(st.meta))
		}
	}
	slices.SortFunc(out, func(a, b APIToken) int {
		if a.CreatedAt.Before(b.CreatedAt) {
			return -1
		}
		if a.CreatedAt.After(b.CreatedAt) {
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

func (s *TokenStore) deleteTokenLocked(id string, st *storedToken) {
	delete(s.byHash, st.tokenHash)
	delete(s.byID, id)
	if set, ok := s.byAccount[st.meta.AccountID]; ok {
		delete(set, id)
		if len(set) == 0 {
			delete(s.byAccount, st.meta.AccountID)
		}
	}
}

func (s *TokenStore) sweepExpiredLocked(now time.Time) {
	for id, st := range s.byID {
		if !now.Before(st.meta.ExpiresAt) {
			s.deleteTokenLocked(id, st)
		}
	}
}

func validateAccountID(id string) error {
	if id == "" || len(id) > maxAccountIDLen || id != strings.TrimSpace(id) || !utf8.ValidString(id) {
		return ErrInvalidAccountID
	}
	for _, r := range id {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ErrInvalidAccountID
		}
	}
	return nil
}

func validateScopes(scopes []Scope) ([]Scope, error) {
	if len(scopes) == 0 {
		return nil, fmt.Errorf("%w: at least one scope is required", ErrInvalidScope)
	}
	seen := make(map[Scope]bool, len(scopes))
	out := make([]Scope, 0, len(scopes))
	for _, sc := range scopes {
		if !allowedScopes[sc] {
			return nil, fmt.Errorf("%w: %q", ErrInvalidScope, sc)
		}
		if !seen[sc] {
			seen[sc] = true
			out = append(out, sc)
		}
	}
	slices.Sort(out)
	return out, nil
}

func cloneToken(t APIToken) APIToken {
	t.Scopes = slices.Clone(t.Scopes)
	return t
}

func sanitizeLabel(s string) (string, error) {
	if len(s) > maxLabelLen*4 || !utf8.ValidString(s) {
		return "", ErrInvalidLabel
	}
	trimmed := norm.NFC.String(strings.TrimSpace(s))
	if trimmed == "" || utf8.RuneCountInString(trimmed) > maxLabelLen {
		return "", ErrInvalidLabel
	}
	for _, r := range trimmed {
		if !unicode.IsPrint(r) || unicode.Is(unicode.Cf, r) {
			return "", ErrInvalidLabel
		}
	}
	return trimmed, nil
}
