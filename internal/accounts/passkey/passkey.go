// Package passkey implements acasa's WebAuthn/Passkey credential store,
// per-address HTTPS origin & RP-ID enforcement ("Passkeys belong to one
// address"), real ES256/EdDSA assertion verification, and single-use
// plan-bound step-up challenges for acasa-hostd.
//
// Persistence ordering: callers (acasad / acasa-hostd) that require crash-safe
// signCount monotonicity across power cuts must atomically persist Snapshot()
// to disk before acknowledging or committing the verified action.
//
// See docs/architecture/accounts.md, docs/architecture/root-boundary.md,
// and docs/design/2026-12-24-passkeys-and-plan-signing.md.
package passkey

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// SignInChallengeTTL is the lifetime of a sign-in passkey challenge.
	SignInChallengeTTL = 2 * time.Minute
	// StepUpChallengeTTL matches acasa-hostd's 5-minute admin plan lifetime.
	StepUpChallengeTTL = 5 * time.Minute

	// MaxPasskeysPerAccount bounds registered passkeys per account.
	MaxPasskeysPerAccount = 16
	// MaxSignInChallengesPerAccount bounds concurrent sign-in challenges per
	// account (oldest evicted within that account only so one account can never
	// starve another account or admin step-up).
	MaxSignInChallengesPerAccount = 8
	// MaxPendingSignInChallenges bounds total global in-flight sign-in challenges.
	MaxPendingSignInChallenges = 1024
	// MaxPendingStepUpChallenges isolates admin plan-signing challenges from
	// sign-in floods, matching acasa-hostd's 16-plan ceiling.
	MaxPendingStepUpChallenges = 16

	maxClientDataBytes = 16 * 1024
	maxAuthDataBytes   = 16 * 1024
	maxSignatureBytes  = 512
	maxCredIDRawBytes  = 1023 // WebAuthn Level 2/3 maximum raw credential ID bytes
	maxCredIDB64Len    = 1364 // base64url(1023 bytes) without padding
	maxLabelLen        = 64
	maxJSONKeys        = 64
	maxJSONDepth       = 8

	flagUserPresent    = 0x01
	flagUserVerified   = 0x04
	flagBackupEligible = 0x08
	flagBackupState    = 0x10
	flagAttestedData   = 0x40
	flagExtensionData  = 0x80
)

// COSEAlgorithm identifies the cryptographic signature algorithm of a passkey.
type COSEAlgorithm int

const (
	// AlgES256 is ECDSA w/ SHA-256 over NIST P-256 (COSE -7).
	AlgES256 COSEAlgorithm = -7
	// AlgEdDSA is Ed25519 (COSE -8).
	AlgEdDSA COSEAlgorithm = -8
)

// CeremonyKind distinguishes sign-in assertions from plan-bound admin step-up assertions.
type CeremonyKind string

const (
	// CeremonySignIn authenticates a user session on one HTTPS origin.
	CeremonySignIn CeremonyKind = "sign_in"
	// CeremonyStepUpPlan cryptographically signs ONE specific acasa-hostd plan.
	CeremonyStepUpPlan CeremonyKind = "step_up_plan"
)

var (
	// ErrInvalidAccountID is returned for malformed account IDs.
	ErrInvalidAccountID = errors.New("invalid account ID")
	// ErrInvalidRPID is returned when an RP ID is not a valid HTTPS public/tailnet DNS domain.
	ErrInvalidRPID = errors.New("invalid passkey RP ID")
	// ErrInvalidOrigin is returned when an origin is not canonical HTTPS matching RP ID.
	ErrInvalidOrigin = errors.New("invalid passkey HTTPS origin")
	// ErrOriginMismatch is returned when a passkey registered on one address is used on another.
	ErrOriginMismatch = errors.New("passkey belongs to a different address")
	// ErrInvalidCredential is returned for malformed credential IDs, keys, algorithms, or labels.
	ErrInvalidCredential = errors.New("invalid passkey credential")
	// ErrCredentialExists is returned when a credential ID is already registered.
	ErrCredentialExists = errors.New("passkey credential ID already exists")
	// ErrCredentialNotFound is returned when a credential ID is unknown or does not belong to the account.
	ErrCredentialNotFound = errors.New("passkey credential not found")
	// ErrLimitReached is returned when per-account passkey or pending challenge limits are reached.
	ErrLimitReached = errors.New("passkey limit reached")
	// ErrChallengeInvalid is returned for unknown, consumed, mismatched, duplicate-plan, or expired challenges.
	ErrChallengeInvalid = errors.New("passkey challenge is invalid or expired")
	// ErrInvalidAssertion is returned when clientDataJSON, authenticatorData, flags, or signature fail checks.
	ErrInvalidAssertion = errors.New("passkey assertion verification failed")
	// ErrUserVerificationRequired is returned when UV flag is missing on a step-up ceremony.
	ErrUserVerificationRequired = errors.New("passkey user verification (UV) is required")
	// ErrSignCountRollback is returned when authenticator signCount fails to increase (possible cloned key).
	ErrSignCountRollback = errors.New("passkey signature counter rollback detected")
	// ErrLastAuthMethod is returned when deleting a passkey would leave an account with no sign-in method.
	ErrLastAuthMethod = errors.New("cannot remove the last sign-in method")

	accountIDRe = regexp.MustCompile(`^[A-Z2-7]{26}$`)
	planIDRe    = regexp.MustCompile(`^[A-Za-z0-9_-]{8,128}$`)
	dnsLabelRe  = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	alphaTLDRe  = regexp.MustCompile(`^[a-z]{2,63}$`)
	punyTLDRe   = regexp.MustCompile(`^xn--[a-z0-9-]{2,59}$`)

	// Edwards25519 curve parameters: p = 2^255 - 19, d = -121665/121666 mod p.
	ed25519P      *big.Int
	ed25519D      *big.Int
	ed25519SqrtM1 *big.Int
	ed25519Exp    *big.Int // (p + 3) / 8
)

func init() {
	ed25519P = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 255), big.NewInt(19))
	inv121666 := new(big.Int).ModInverse(big.NewInt(121666), ed25519P)
	ed25519D = new(big.Int).Mul(big.NewInt(-121665), inv121666)
	ed25519D.Mod(ed25519D, ed25519P)
	// sqrt(-1) = 2^((p-1)/4) mod p
	pMinus1Div4 := new(big.Int).Rsh(new(big.Int).Sub(ed25519P, big.NewInt(1)), 2)
	ed25519SqrtM1 = new(big.Int).Exp(big.NewInt(2), pMinus1Div4, ed25519P)
	// (p + 3) / 8
	ed25519Exp = new(big.Int).Rsh(new(big.Int).Add(ed25519P, big.NewInt(3)), 3)
}

// Credential stores one registered passkey bound to a single HTTPS address.
type Credential struct {
	ID          string        `json:"id"` // Canonical base64url (no padding) credential ID
	AccountID   string        `json:"account_id"`
	Label       string        `json:"label"`
	RPID        string        `json:"rp_id"`
	Origin      string        `json:"origin"`
	Algorithm   COSEAlgorithm `json:"algorithm"`
	PublicKey   []byte        `json:"public_key"` // 65B uncompressed P-256 for ES256, 32B canonical Ed25519 for EdDSA
	SignCount   uint32        `json:"sign_count"`
	CreatedAt   time.Time     `json:"created_at"`
	LastUsedAt  time.Time     `json:"last_used_at,omitempty"`
	BackupState bool          `json:"backup_state,omitempty"`
	BackupElig  bool          `json:"backup_eligible,omitempty"`
}

// Availability tells the UI whether a stored passkey works on the user's
// current address or belongs to another address (docs/architecture/accounts.md).
type Availability struct {
	Credential    Credential
	WorksOnOrigin bool
}

// Challenge represents one pending, single-use WebAuthn ceremony challenge.
type Challenge struct {
	ID           string       `json:"id"`
	Kind         CeremonyKind `json:"kind"`
	AccountID    string       `json:"account_id"`
	RPID         string       `json:"rp_id"`
	Origin       string       `json:"origin"`
	ChallengeB64 string       `json:"challenge"` // base64url (no padding) passed to navigator.credentials.get
	RequireUV    bool         `json:"require_uv"`
	PlanID       string       `json:"plan_id,omitempty"`
	PlanDigest   [32]byte     `json:"-"`
	CreatedAt    time.Time    `json:"created_at"`
	ExpiresAt    time.Time    `json:"expires_at"`
}

// Assertion carries the browser's WebAuthn assertion response for verification.
type Assertion struct {
	ChallengeID       string
	CredentialID      string
	ClientDataJSON    []byte
	AuthenticatorData []byte
	Signature         []byte
}

// VerifiedAssertion summarizes a cryptographically verified passkey assertion.
type VerifiedAssertion struct {
	Kind         CeremonyKind
	AccountID    string
	CredentialID string
	RPID         string
	Origin       string
	PlanID       string
	PlanDigest   [32]byte
	UserVerified bool
	NewSignCount uint32
}

// StoreSnapshot is the serializable credential state persisted across restarts
// so signCount monotonicity and registered passkeys survive restarts.
type StoreSnapshot struct {
	Credentials []Credential `json:"credentials"`
}

// Store manages registered passkeys and isolated single-use sign-in and
// plan-signing challenges.
type Store struct {
	mu               sync.Mutex
	now              func() time.Time
	credsByID        map[string]*Credential
	byAccount        map[string][]string
	signInChallenges map[string]*Challenge
	stepUpChallenges map[string]*Challenge
	stepUpByPlanID   map[string]string // planID -> challengeID (at most 1 active challenge per plan)
}

// NewStore creates an empty passkey Store. If now is nil, time.Now is used.
func NewStore(now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{
		now:              now,
		credsByID:        make(map[string]*Credential),
		byAccount:        make(map[string][]string),
		signInChallenges: make(map[string]*Challenge),
		stepUpChallenges: make(map[string]*Challenge),
		stepUpByPlanID:   make(map[string]string),
	}
}

// RestoreStore rebuilds a Store from persisted StoreSnapshot after validating
// every credential's account ID, origin, RP ID, backup flags, and cryptographic
// public key.
func RestoreStore(snap StoreSnapshot, now func() time.Time) (*Store, error) {
	s := NewStore(now)
	for _, c := range snap.Credentials {
		if err := s.Register(c); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Snapshot returns a deterministic deep copy of all stored credentials.
func (s *Store) Snapshot() StoreSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Credential, 0, len(s.credsByID))
	for _, c := range s.credsByID {
		out = append(out, cloneCred(*c))
	}
	slices.SortFunc(out, func(a, b Credential) int {
		if c := strings.Compare(a.AccountID, b.AccountID); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return StoreSnapshot{Credentials: out}
}

// Register validates and stores a new passkey credential bound to one HTTPS origin.
func (s *Store) Register(c Credential) error {
	if err := validateCredential(c); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.credsByID[c.ID]; exists {
		return ErrCredentialExists
	}
	if len(s.byAccount[c.AccountID]) >= MaxPasskeysPerAccount {
		return ErrLimitReached
	}
	cp := cloneCred(c)
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = s.now().UTC()
	}
	s.credsByID[cp.ID] = &cp
	s.byAccount[cp.AccountID] = append(s.byAccount[cp.AccountID], cp.ID)
	return nil
}

// Remove deletes credentialID owned by accountID. Refuses to remove the last
// passkey when hasOtherAuthMethod is false (preventing account lockout).
func (s *Store) Remove(accountID, credentialID string, hasOtherAuthMethod bool) error {
	if !accountIDRe.MatchString(accountID) {
		return ErrInvalidAccountID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.credsByID[credentialID]
	if !ok || c.AccountID != accountID {
		return ErrCredentialNotFound
	}
	if !hasOtherAuthMethod && len(s.byAccount[accountID]) <= 1 {
		return ErrLastAuthMethod
	}
	delete(s.credsByID, credentialID)
	s.byAccount[accountID] = slices.DeleteFunc(s.byAccount[accountID], func(id string) bool { return id == credentialID })
	if len(s.byAccount[accountID]) == 0 {
		delete(s.byAccount, accountID)
	}
	return nil
}

// RemoveAccount deletes all passkeys and pending challenges belonging to
// accountID (call when an account is deleted).
func (s *Store) RemoveAccount(accountID string) error {
	if !accountIDRe.MatchString(accountID) {
		return ErrInvalidAccountID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, cid := range s.byAccount[accountID] {
		delete(s.credsByID, cid)
	}
	delete(s.byAccount, accountID)
	for id, ch := range s.signInChallenges {
		if ch.AccountID == accountID {
			delete(s.signInChallenges, id)
		}
	}
	for id, ch := range s.stepUpChallenges {
		if ch.AccountID == accountID {
			delete(s.stepUpByPlanID, ch.PlanID)
			delete(s.stepUpChallenges, id)
		}
	}
	return nil
}

// CheckOriginPasskeys lists all passkeys for accountID and flags which ones
// work on currentOrigin vs belong to a different address.
func (s *Store) CheckOriginPasskeys(accountID, currentOrigin string) ([]Availability, error) {
	if !accountIDRe.MatchString(accountID) {
		return nil, ErrInvalidAccountID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := s.byAccount[accountID]
	out := make([]Availability, 0, len(ids))
	for _, id := range ids {
		if c, ok := s.credsByID[id]; ok {
			out = append(out, Availability{
				Credential:    cloneCred(*c),
				WorksOnOrigin: c.Origin == currentOrigin,
			})
		}
	}
	slices.SortFunc(out, func(a, b Availability) int {
		return strings.Compare(a.Credential.ID, b.Credential.ID)
	})
	return out, nil
}

// BeginSignIn creates a single-use, 2-minute WebAuthn sign-in challenge for
// accountID on (rpID, origin). Uses an isolated sign-in challenge pool with
// per-account oldest-challenge eviction so flooding one account can never
// starve another account or admin step-up.
func (s *Store) BeginSignIn(accountID, rpID, origin string, requireUV bool) (Challenge, error) {
	if !accountIDRe.MatchString(accountID) {
		return Challenge{}, ErrInvalidAccountID
	}
	if err := ValidateOrigin(origin, rpID); err != nil {
		return Challenge{}, err
	}
	rawChal := make([]byte, 32)
	if _, err := rand.Read(rawChal); err != nil {
		return Challenge{}, err
	}
	id, err := randomHex(16)
	if err != nil {
		return Challenge{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasCredentialForOriginLocked(accountID, rpID, origin) {
		return Challenge{}, ErrOriginMismatch
	}
	now := s.now().UTC()
	s.sweepExpiredLocked(now)

	// Evict oldest sign-in challenge FOR THIS ACCOUNT ONLY if at per-account cap.
	var acctChals []*Challenge
	for _, ch := range s.signInChallenges {
		if ch.AccountID == accountID {
			acctChals = append(acctChals, ch)
		}
	}
	if len(acctChals) >= MaxSignInChallengesPerAccount {
		slices.SortFunc(acctChals, func(a, b *Challenge) int {
			if a.CreatedAt.Before(b.CreatedAt) {
				return -1
			}
			if a.CreatedAt.After(b.CreatedAt) {
				return 1
			}
			return strings.Compare(a.ID, b.ID)
		})
		for i := 0; i <= len(acctChals)-MaxSignInChallengesPerAccount; i++ {
			delete(s.signInChallenges, acctChals[i].ID)
		}
	}
	if len(s.signInChallenges) >= MaxPendingSignInChallenges {
		return Challenge{}, ErrLimitReached
	}

	ch := &Challenge{
		ID:           id,
		Kind:         CeremonySignIn,
		AccountID:    accountID,
		RPID:         rpID,
		Origin:       origin,
		ChallengeB64: base64.RawURLEncoding.EncodeToString(rawChal),
		RequireUV:    requireUV,
		CreatedAt:    now,
		ExpiresAt:    now.Add(SignInChallengeTTL),
	}
	s.signInChallenges[id] = ch
	return *ch, nil
}

// BeginStepUpPlan creates a single-use, 5-minute, UV-mandatory challenge
// cryptographically bound to ONE specific acasa-hostd plan (planID + planDigest).
// Uses an isolated 16-slot pool (matching acasa-hostd) and allows at most ONE
// active challenge per planID so a failed attempt ends the plan cleanly.
func (s *Store) BeginStepUpPlan(accountID, rpID, origin, planID string, planDigest [32]byte) (Challenge, error) {
	if !accountIDRe.MatchString(accountID) {
		return Challenge{}, ErrInvalidAccountID
	}
	if err := ValidateOrigin(origin, rpID); err != nil {
		return Challenge{}, err
	}
	if !planIDRe.MatchString(planID) {
		return Challenge{}, fmt.Errorf("%w: invalid plan ID", ErrChallengeInvalid)
	}
	if planDigest == ([32]byte{}) {
		return Challenge{}, fmt.Errorf("%w: empty plan digest", ErrChallengeInvalid)
	}
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return Challenge{}, err
	}
	h := sha256.New()
	_, _ = h.Write([]byte("acasa-stepup-plan-v1:"))
	_, _ = h.Write([]byte(planID))
	_, _ = h.Write([]byte(":"))
	_, _ = h.Write([]byte(hex.EncodeToString(planDigest[:])))
	_, _ = h.Write([]byte(":"))
	_, _ = h.Write(nonce)
	boundChal := h.Sum(nil)

	id, err := randomHex(16)
	if err != nil {
		return Challenge{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasCredentialForOriginLocked(accountID, rpID, origin) {
		return Challenge{}, ErrOriginMismatch
	}
	now := s.now().UTC()
	s.sweepExpiredLocked(now)
	if _, dupPlan := s.stepUpByPlanID[planID]; dupPlan {
		return Challenge{}, fmt.Errorf("%w: challenge already issued for plan %s", ErrChallengeInvalid, planID)
	}
	if len(s.stepUpChallenges) >= MaxPendingStepUpChallenges {
		return Challenge{}, ErrLimitReached
	}
	ch := &Challenge{
		ID:           id,
		Kind:         CeremonyStepUpPlan,
		AccountID:    accountID,
		RPID:         rpID,
		Origin:       origin,
		ChallengeB64: base64.RawURLEncoding.EncodeToString(boundChal),
		RequireUV:    true,
		PlanID:       planID,
		PlanDigest:   planDigest,
		CreatedAt:    now,
		ExpiresAt:    now.Add(StepUpChallengeTTL),
	}
	s.stepUpChallenges[id] = ch
	s.stepUpByPlanID[planID] = id
	return *ch, nil
}

// VerifySignIn consumes and verifies a sign-in assertion bound specifically to
// (expectedAccountID, expectedRPID, expectedOrigin). Cross-ceremony substitution
// (passing a step-up challenge ID here or vice versa) fails closed.
func (s *Store) VerifySignIn(a Assertion, expectedAccountID, expectedRPID, expectedOrigin string) (VerifiedAssertion, error) {
	return s.verifyAssertion(a, CeremonySignIn, expectedAccountID, expectedRPID, expectedOrigin, "", [32]byte{})
}

// VerifyStepUpPlan consumes and verifies a UV-mandatory step-up assertion bound
// specifically to (expectedAccountID, expectedRPID, expectedOrigin, expectedPlanID,
// expectedPlanDigest). Cross-ceremony or cross-plan substitution fails closed
// and burns the challenge immediately.
func (s *Store) VerifyStepUpPlan(a Assertion, expectedAccountID, expectedRPID, expectedOrigin, expectedPlanID string, expectedPlanDigest [32]byte) (VerifiedAssertion, error) {
	if !planIDRe.MatchString(expectedPlanID) || expectedPlanDigest == ([32]byte{}) {
		s.consumeChallenge(CeremonyStepUpPlan, a.ChallengeID)
		return VerifiedAssertion{}, ErrChallengeInvalid
	}
	return s.verifyAssertion(a, CeremonyStepUpPlan, expectedAccountID, expectedRPID, expectedOrigin, expectedPlanID, expectedPlanDigest)
}

func (s *Store) verifyAssertion(a Assertion, expectedKind CeremonyKind, expectedAccountID, expectedRPID, expectedOrigin, expectedPlanID string, expectedPlanDigest [32]byte) (VerifiedAssertion, error) {
	if len(a.ClientDataJSON) == 0 || len(a.ClientDataJSON) > maxClientDataBytes ||
		len(a.AuthenticatorData) < 37 || len(a.AuthenticatorData) > maxAuthDataBytes ||
		len(a.Signature) == 0 || len(a.Signature) > maxSignatureBytes {
		s.consumeChallenge(expectedKind, a.ChallengeID)
		return VerifiedAssertion{}, ErrInvalidAssertion
	}

	s.mu.Lock()
	var (
		ch *Challenge
		ok bool
	)
	if expectedKind == CeremonySignIn {
		ch, ok = s.signInChallenges[a.ChallengeID]
		if ok {
			delete(s.signInChallenges, a.ChallengeID)
		}
	} else {
		ch, ok = s.stepUpChallenges[a.ChallengeID]
		if ok {
			delete(s.stepUpChallenges, a.ChallengeID)
			delete(s.stepUpByPlanID, ch.PlanID)
		}
	}
	now := s.now().UTC()
	if !ok || !now.Before(ch.ExpiresAt) || ch.Kind != expectedKind {
		s.mu.Unlock()
		return VerifiedAssertion{}, ErrChallengeInvalid
	}
	if ch.AccountID != expectedAccountID || ch.RPID != expectedRPID || ch.Origin != expectedOrigin {
		s.mu.Unlock()
		return VerifiedAssertion{}, ErrChallengeInvalid
	}
	if expectedKind == CeremonyStepUpPlan && (ch.PlanID != expectedPlanID || ch.PlanDigest != expectedPlanDigest) {
		s.mu.Unlock()
		return VerifiedAssertion{}, ErrChallengeInvalid
	}
	cred, credOK := s.credsByID[a.CredentialID]
	if !credOK || cred.AccountID != ch.AccountID {
		s.mu.Unlock()
		return VerifiedAssertion{}, ErrCredentialNotFound
	}
	if cred.RPID != ch.RPID || cred.Origin != ch.Origin {
		s.mu.Unlock()
		return VerifiedAssertion{}, ErrOriginMismatch
	}
	credPtr := cred
	credCopy := cloneCred(*cred)
	s.mu.Unlock()

	if err := verifyClientData(a.ClientDataJSON, ch.ChallengeB64, ch.Origin); err != nil {
		return VerifiedAssertion{}, err
	}

	// Verify authenticatorData: rpIdHash (0..32), flags (32), signCount (33..37).
	expectedRPHash := sha256.Sum256([]byte(ch.RPID))
	if subtle.ConstantTimeCompare(a.AuthenticatorData[0:32], expectedRPHash[:]) != 1 {
		return VerifiedAssertion{}, fmt.Errorf("%w: rpIdHash mismatch", ErrInvalidAssertion)
	}
	flags := a.AuthenticatorData[32]
	if flags&flagUserPresent == 0 {
		return VerifiedAssertion{}, fmt.Errorf("%w: user presence flag missing", ErrInvalidAssertion)
	}
	if flags&flagAttestedData != 0 {
		return VerifiedAssertion{}, fmt.Errorf("%w: AT flag forbidden in assertion", ErrInvalidAssertion)
	}
	hasExt := flags&flagExtensionData != 0
	if !hasExt && len(a.AuthenticatorData) != 37 {
		return VerifiedAssertion{}, fmt.Errorf("%w: unexpected trailing authenticatorData bytes", ErrInvalidAssertion)
	}
	if hasExt && len(a.AuthenticatorData) <= 37 {
		return VerifiedAssertion{}, fmt.Errorf("%w: ED flag set without extension bytes", ErrInvalidAssertion)
	}
	backupElig := flags&flagBackupEligible != 0
	backupState := flags&flagBackupState != 0
	if backupState && !backupElig {
		return VerifiedAssertion{}, fmt.Errorf("%w: BS flag set without BE flag", ErrInvalidAssertion)
	}
	if backupElig != credCopy.BackupElig {
		return VerifiedAssertion{}, fmt.Errorf("%w: BE flag changed since registration", ErrInvalidAssertion)
	}
	userVerified := flags&flagUserVerified != 0
	if ch.RequireUV && !userVerified {
		return VerifiedAssertion{}, ErrUserVerificationRequired
	}
	signCount := binary.BigEndian.Uint32(a.AuthenticatorData[33:37])

	// Verify cryptographic signature over authenticatorData || SHA-256(clientDataJSON).
	clientHash := sha256.Sum256(a.ClientDataJSON)
	signed := make([]byte, 0, len(a.AuthenticatorData)+len(clientHash))
	signed = append(signed, a.AuthenticatorData...)
	signed = append(signed, clientHash[:]...)

	if err := verifySignature(credCopy.Algorithm, credCopy.PublicKey, signed, a.Signature); err != nil {
		return VerifiedAssertion{}, err
	}

	// Re-acquire lock to check pointer identity & atomically advance signCount.
	s.mu.Lock()
	defer s.mu.Unlock()
	liveCred, stillExists := s.credsByID[a.CredentialID]
	if !stillExists || liveCred != credPtr || liveCred.AccountID != ch.AccountID {
		return VerifiedAssertion{}, ErrCredentialNotFound
	}
	if (liveCred.SignCount > 0 || signCount > 0) && signCount <= liveCred.SignCount {
		return VerifiedAssertion{}, ErrSignCountRollback
	}
	liveCred.SignCount = signCount
	liveCred.BackupState = backupState
	liveCred.LastUsedAt = now

	return VerifiedAssertion{
		Kind:         ch.Kind,
		AccountID:    ch.AccountID,
		CredentialID: liveCred.ID,
		RPID:         ch.RPID,
		Origin:       ch.Origin,
		PlanID:       ch.PlanID,
		PlanDigest:   ch.PlanDigest,
		UserVerified: userVerified,
		NewSignCount: signCount,
	}, nil
}

func (s *Store) consumeChallenge(kind CeremonyKind, id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	if kind == CeremonySignIn {
		delete(s.signInChallenges, id)
	} else if ch, ok := s.stepUpChallenges[id]; ok {
		delete(s.stepUpByPlanID, ch.PlanID)
		delete(s.stepUpChallenges, id)
	}
	s.mu.Unlock()
}

func (s *Store) hasCredentialForOriginLocked(accountID, rpID, origin string) bool {
	for _, id := range s.byAccount[accountID] {
		if c, ok := s.credsByID[id]; ok && c.RPID == rpID && c.Origin == origin {
			return true
		}
	}
	return false
}

func (s *Store) sweepExpiredLocked(now time.Time) {
	for id, ch := range s.signInChallenges {
		if !now.Before(ch.ExpiresAt) {
			delete(s.signInChallenges, id)
		}
	}
	for id, ch := range s.stepUpChallenges {
		if !now.Before(ch.ExpiresAt) {
			delete(s.stepUpByPlanID, ch.PlanID)
			delete(s.stepUpChallenges, id)
		}
	}
}

// ValidateRPID enforces that rpID is a canonical lowercase ASCII HTTPS-capable
// DNS domain (A-label punycode if internationalized; no IPs, no .local/.arpa/
// .onion/.alt/.localhost, no trailing dot, RFC 3696 TLD).
func ValidateRPID(rpID string) error {
	if rpID == "" || len(rpID) > 253 || strings.HasSuffix(rpID, ".") || strings.HasPrefix(rpID, ".") || rpID != strings.ToLower(rpID) {
		return ErrInvalidRPID
	}
	if _, err := netip.ParseAddr(rpID); err == nil {
		return ErrInvalidRPID
	}
	labels := strings.Split(rpID, ".")
	if len(labels) < 2 {
		return ErrInvalidRPID
	}
	for _, lbl := range labels {
		if !dnsLabelRe.MatchString(lbl) {
			return ErrInvalidRPID
		}
		if len(lbl) >= 4 && lbl[2] == '-' && lbl[3] == '-' && !strings.HasPrefix(lbl, "xn--") {
			return ErrInvalidRPID
		}
	}
	tld := labels[len(labels)-1]
	if !alphaTLDRe.MatchString(tld) && !punyTLDRe.MatchString(tld) {
		return ErrInvalidRPID
	}
	switch tld {
	case "local", "localhost", "onion", "alt", "internal", "lan", "home", "invalid", "test", "example", "arpa":
		return ErrInvalidRPID
	}
	return nil
}

// ValidateOrigin enforces that origin is a canonical HTTPS origin ("https://<rpID>"
// or "https://<rpID>:<non-443-port>") with no userinfo, path, query, or fragment.
func ValidateOrigin(origin, rpID string) error {
	if err := ValidateRPID(rpID); err != nil {
		return err
	}
	if !strings.HasPrefix(origin, "https://") {
		return ErrInvalidOrigin
	}
	authority := strings.TrimPrefix(origin, "https://")
	if authority == "" || strings.ContainsAny(authority, "/?#@\\ \t\r\n") {
		return ErrInvalidOrigin
	}
	if authority == rpID {
		return nil
	}
	host, portStr, hasPort := strings.Cut(authority, ":")
	if !hasPort || host != rpID || portStr == "" || portStr[0] == '0' {
		return ErrInvalidOrigin
	}
	for i := range len(portStr) {
		if portStr[i] < '0' || portStr[i] > '9' {
			return ErrInvalidOrigin
		}
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 || port == 443 {
		return ErrInvalidOrigin
	}
	return nil
}

func validateCredential(c Credential) error {
	if !accountIDRe.MatchString(c.AccountID) {
		return ErrInvalidAccountID
	}
	if err := ValidateOrigin(c.Origin, c.RPID); err != nil {
		return err
	}
	if c.BackupState && !c.BackupElig {
		return fmt.Errorf("%w: backup_state requires backup_eligible", ErrInvalidCredential)
	}
	if c.ID == "" || len(c.ID) > maxCredIDB64Len {
		return ErrInvalidCredential
	}
	rawID, err := base64.RawURLEncoding.Strict().DecodeString(c.ID)
	if err != nil || len(rawID) == 0 || len(rawID) > maxCredIDRawBytes || base64.RawURLEncoding.EncodeToString(rawID) != c.ID {
		return fmt.Errorf("%w: credential ID must be canonical base64url", ErrInvalidCredential)
	}
	if !isCleanLabel(c.Label) {
		return fmt.Errorf("%w: invalid label", ErrInvalidCredential)
	}
	switch c.Algorithm {
	case AlgES256:
		if _, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), c.PublicKey); err != nil {
			return fmt.Errorf("%w: invalid P-256 public key", ErrInvalidCredential)
		}
	case AlgEdDSA:
		if err := validateEd25519PublicKey(c.PublicKey); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidCredential, err)
		}
	default:
		return fmt.Errorf("%w: unsupported COSE algorithm %d", ErrInvalidCredential, c.Algorithm)
	}
	return nil
}

// validateEd25519PublicKey canonically decodes a compressed Edwards25519 point
// (RFC 8032 §5.1.3), verifies it lies on the curve with canonical y < p and
// rejects x == 0 with sign == 1, and proves [8]A != O (rejecting ALL 8
// small-order torsion points that allow forged Ed25519 signatures).
func validateEd25519PublicKey(pub []byte) error {
	if len(pub) != ed25519.PublicKeySize {
		return errors.New("Ed25519 key must be 32 bytes")
	}
	// Decode little-endian y (bits 0..254) and sign bit (bit 255).
	sign := (pub[31] >> 7) & 1
	var le [32]byte
	copy(le[:], pub)
	le[31] &^= 0x80
	var be [32]byte
	for i := range 32 {
		be[i] = le[31-i]
	}
	y := new(big.Int).SetBytes(be[:])
	if y.Cmp(ed25519P) >= 0 {
		return errors.New("non-canonical Ed25519 y coordinate")
	}

	// u = y^2 - 1 mod p, v = d*y^2 + 1 mod p
	y2 := new(big.Int).Mul(y, y)
	y2.Mod(y2, ed25519P)
	u := new(big.Int).Sub(y2, big.NewInt(1))
	u.Mod(u, ed25519P)
	v := new(big.Int).Mul(ed25519D, y2)
	v.Add(v, big.NewInt(1))
	v.Mod(v, ed25519P)

	// x = (u * v^3) * (u * v^7)^((p-5)/8) mod p; equivalently x = (u * v^-1)^((p+3)/8)
	vInv := new(big.Int).ModInverse(v, ed25519P)
	if vInv == nil {
		return errors.New("invalid Ed25519 point denominator")
	}
	uvInv := new(big.Int).Mul(u, vInv)
	uvInv.Mod(uvInv, ed25519P)
	x := new(big.Int).Exp(uvInv, ed25519Exp, ed25519P)

	// Verify v * x^2 == u mod p; if v * x^2 == -u mod p, multiply x by sqrt(-1).
	x2 := new(big.Int).Mul(x, x)
	vx2 := new(big.Int).Mul(v, x2)
	vx2.Mod(vx2, ed25519P)
	if vx2.Cmp(u) != 0 {
		negU := new(big.Int).Sub(ed25519P, u)
		negU.Mod(negU, ed25519P)
		if vx2.Cmp(negU) != 0 {
			return errors.New("Ed25519 public key is not on curve")
		}
		x.Mul(x, ed25519SqrtM1)
		x.Mod(x, ed25519P)
	}
	if x.Sign() == 0 && sign == 1 {
		return errors.New("non-canonical Ed25519 x=0 with sign=1")
	}
	if x.Bit(0) != uint(sign) {
		x.Sub(ed25519P, x)
		x.Mod(x, ed25519P)
	}

	// Multiply by cofactor 8 (3 doublings): reject if [8]A == identity (0, 1).
	ax, ay := edwardsAdd(x, y, x, y)
	ax, ay = edwardsAdd(ax, ay, ax, ay)
	ax, ay = edwardsAdd(ax, ay, ax, ay)
	if ax.Sign() == 0 && ay.Cmp(big.NewInt(1)) == 0 {
		return errors.New("small-order Ed25519 public key rejected")
	}
	return nil
}

// edwardsAdd computes complete affine point addition on Ed25519 (-x^2+y^2 = 1+d*x^2*y^2).
func edwardsAdd(x1, y1, x2, y2 *big.Int) (*big.Int, *big.Int) {
	x1y2 := new(big.Int).Mul(x1, y2)
	y1x2 := new(big.Int).Mul(y1, x2)
	y1y2 := new(big.Int).Mul(y1, y2)
	x1x2 := new(big.Int).Mul(x1, x2)

	t := new(big.Int).Mul(ed25519D, x1x2)
	t.Mod(t, ed25519P)
	t.Mul(t, y1y2)
	t.Mod(t, ed25519P)

	denX := new(big.Int).Add(big.NewInt(1), t)
	denX.Mod(denX, ed25519P)
	denY := new(big.Int).Sub(big.NewInt(1), t)
	denY.Mod(denY, ed25519P)

	x3 := new(big.Int).Add(x1y2, y1x2)
	x3.Mul(x3, new(big.Int).ModInverse(denX, ed25519P))
	x3.Mod(x3, ed25519P)

	y3 := new(big.Int).Add(y1y2, x1x2)
	y3.Mul(y3, new(big.Int).ModInverse(denY, ed25519P))
	y3.Mod(y3, ed25519P)
	return x3, y3
}

func verifyClientData(raw []byte, expectedChallengeB64, expectedOrigin string) error {
	if !utf8.Valid(raw) {
		return fmt.Errorf("%w: invalid UTF-8 in clientDataJSON", ErrInvalidAssertion)
	}
	fields, err := parseStrictJSONObject(raw, 0)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidAssertion, err)
	}
	typ, err := decodeExactString(fields, "type")
	if err != nil || typ != "webauthn.get" {
		return fmt.Errorf("%w: unexpected clientData type", ErrInvalidAssertion)
	}
	origin, err := decodeExactString(fields, "origin")
	if err != nil {
		return fmt.Errorf("%w: missing origin", ErrInvalidAssertion)
	}
	if origin != expectedOrigin {
		return ErrOriginMismatch
	}
	chal, err := decodeExactString(fields, "challenge")
	if err != nil {
		return fmt.Errorf("%w: missing challenge", ErrInvalidAssertion)
	}
	if subtle.ConstantTimeCompare([]byte(chal), []byte(expectedChallengeB64)) != 1 {
		return fmt.Errorf("%w: challenge mismatch", ErrInvalidAssertion)
	}
	if rawCO, ok := fields["crossOrigin"]; ok {
		// Must be strictly JSON false (rejects true, null, "false", 0).
		if string(bytes.TrimSpace(rawCO)) != "false" {
			return fmt.Errorf("%w: crossOrigin must be false", ErrInvalidAssertion)
		}
	}
	if _, hasTop := fields["topOrigin"]; hasTop {
		return fmt.Errorf("%w: cross-origin iframe topOrigin refused", ErrInvalidAssertion)
	}
	if rawTB, hasTB := fields["tokenBinding"]; hasTB {
		tbFields, err := parseStrictJSONObject(rawTB, 1)
		if err != nil {
			return fmt.Errorf("%w: invalid tokenBinding", ErrInvalidAssertion)
		}
		status, err := decodeExactString(tbFields, "status")
		if err != nil || (status != "supported" && status != "not-supported") {
			return fmt.Errorf("%w: unsupported tokenBinding status", ErrInvalidAssertion)
		}
	}
	return nil
}

// parseStrictJSONObject decodes a JSON object with exact keys, rejecting
// duplicate or case-folded keys at ALL nesting depths in O(N) time and
// rejecting trailing tokens after the root object.
func parseStrictJSONObject(raw []byte, depth int) (map[string]json.RawMessage, error) {
	if depth > maxJSONDepth {
		return nil, errors.New("JSON nesting too deep")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil, errors.New("expected JSON object")
	}
	out := make(map[string]json.RawMessage)
	seenFold := make(map[string]struct{})
	for dec.More() {
		if len(out) >= maxJSONKeys {
			return nil, errors.New("too many JSON keys")
		}
		ktok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		k, ok := ktok.(string)
		if !ok {
			return nil, errors.New("non-string key")
		}
		fold := strings.ToLower(k)
		if _, dup := seenFold[fold]; dup {
			return nil, errors.New("duplicate JSON key")
		}
		seenFold[fold] = struct{}{}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, err
		}
		trimmed := bytes.TrimSpace(val)
		if len(trimmed) > 0 && trimmed[0] == '{' {
			if _, err := parseStrictJSONObject(trimmed, depth+1); err != nil {
				return nil, err
			}
		}
		out[k] = trimmed
	}
	// Consume closing '}' and ensure no trailing data.
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing JSON data")
	}
	return out, nil
}

func decodeExactString(fields map[string]json.RawMessage, key string) (string, error) {
	raw, ok := fields[key]
	if !ok || len(raw) == 0 || raw[0] != '"' {
		return "", errors.New("missing string field")
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", err
	}
	return s, nil
}

func verifySignature(alg COSEAlgorithm, pub, msg, sig []byte) error {
	switch alg {
	case AlgES256:
		ecPub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pub)
		if err != nil {
			return ErrInvalidAssertion
		}
		digest := sha256.Sum256(msg)
		if !ecdsa.VerifyASN1(ecPub, digest[:], sig) {
			return fmt.Errorf("%w: ES256 signature invalid", ErrInvalidAssertion)
		}
		return nil
	case AlgEdDSA:
		if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(ed25519.PublicKey(pub), msg, sig) {
			return fmt.Errorf("%w: EdDSA signature invalid", ErrInvalidAssertion)
		}
		return nil
	default:
		return ErrInvalidCredential
	}
}

func cloneCred(c Credential) Credential {
	c.PublicKey = slices.Clone(c.PublicKey)
	return c
}

func isCleanLabel(s string) bool {
	if s == "" || len(s) > maxLabelLen || s != strings.TrimSpace(s) || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
