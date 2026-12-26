// Package sharelinks manages expiring, revocable, read-only share links for
// files and folders. Plaintext link tokens are never stored or logged; only
// their SHA-256 digests are persisted, optional passwords use internal/password
// (Argon2id) behind a global concurrency cap and per-link serialized lockout,
// and downloads still proxy through the link owner's acasa-filed with realpath
// confinement to Resolution.ShareRoot so kernel permissions always apply.
package sharelinks

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/acasaorg/acasa/internal/password"
)

const (
	// MinTTL is the shortest allowed share-link lifetime.
	MinTTL = 5 * time.Minute
	// DefaultTTL is used when CreateRequest.TTL is zero.
	DefaultTTL = 24 * time.Hour
	// MaxTTL is the longest allowed share-link lifetime (30 days; non-expiring links are forbidden).
	MaxTTL = 30 * 24 * time.Hour

	// MaxLinksPerOwner bounds active share links per account against storage DoS.
	MaxLinksPerOwner = 200
	// MaxDownloadsCap bounds the optional max_downloads setting.
	MaxDownloadsCap int64 = 100_000

	tokenBytes          = 32
	maxOwnerIDBytes     = 128
	maxTokenBytes       = 128
	maxSharePathBytes   = 4096
	maxNameBytes        = 255
	maxRawPasswordBytes = 4096 // reject huge inputs before Unicode NFC allocation
	maxPasswordFailures = 5
	firstLockout        = 15 * time.Minute
	maxLockout          = 24 * time.Hour
	acasaPrefix         = ".acasa-"

	// Each Argon2id check allocates 64 MiB; match internal/accounts/guard.go.
	argon2ChecksAtOnce = 2
	argon2QueueTime    = 10 * time.Second
	maxWaitersPerLink  = 16
)

// Kind identifies whether a share link targets a single file or a folder subtree.
type Kind string

// Supported share link target kinds.
const (
	KindFile   Kind = "file"
	KindFolder Kind = "folder"
)

// Errors returned by Service. Missing, expired, revoked, exhausted, and
// non-owned links return ErrInvalidLink to prevent link-state or ID enumeration.
var (
	ErrInvalidLink      = errors.New("sharelinks: link is invalid, expired, or revoked")
	ErrBadInput         = errors.New("sharelinks: invalid share link parameters")
	ErrBadPath          = errors.New("sharelinks: invalid or unsafe path")
	ErrTooManyLinks     = errors.New("sharelinks: active share link limit reached")
	ErrPasswordRequired = errors.New("sharelinks: password is required")
	ErrWrongPassword    = errors.New("sharelinks: incorrect password")
	ErrTooManyAttempts  = errors.New("sharelinks: too many wrong password attempts")
	ErrBusy             = errors.New("sharelinks: too many password checks in progress")
)

// SecretToken holds a one-time plaintext share-link token returned only on
// creation. Formatting, logging, or marshaling it always redacts the value.
type SecretToken struct {
	get func() string
}

func newSecretToken(raw string) SecretToken {
	return SecretToken{get: func() string { return raw }}
}

// Value returns the raw plaintext token for constructing the user's share URL.
func (t SecretToken) Value() string {
	if t.get == nil {
		return ""
	}
	return t.get()
}

// String redacts the token from fmt and stringification.
func (SecretToken) String() string { return "[redacted]" }

// GoString redacts the token from %#v formatting.
func (SecretToken) GoString() string { return "[redacted]" }

// Format redacts the token from fmt verbs including %+v and %#v.
func (SecretToken) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "[redacted]") }

// LogValue redacts the token from slog.
func (SecretToken) LogValue() slog.Value { return slog.StringValue("[redacted]") }

// MarshalJSON redacts the token from encoding/json.
func (SecretToken) MarshalJSON() ([]byte, error) { return json.Marshal("[redacted]") }

// MarshalText redacts the token from encoding.TextMarshaler callers.
func (SecretToken) MarshalText() ([]byte, error) { return []byte("[redacted]"), nil }

// Link is the non-secret metadata of a share link (never contains plaintext token or password).
type Link struct {
	ID            string
	OwnerID       string
	Path          string
	Kind          Kind
	HasPassword   bool
	MaxDownloads  int64 // 0 means unlimited until ExpiresAt
	DownloadsUsed int64
	CreatedAt     time.Time
	ExpiresAt     time.Time
	RevokedAt     time.Time
}

// CreateRequest configures a new expiring share link.
type CreateRequest struct {
	OwnerID      string
	Path         string
	Kind         Kind
	TTL          time.Duration // 0 uses DefaultTTL; must be in [MinTTL, MaxTTL]
	MaxDownloads int64         // 0 = unlimited; must be in [0, MaxDownloadsCap]
	Password     string        // optional; validated and hashed via internal/password (Argon2id)
}

// CreatedLink pairs the persisted Link metadata with its one-time SecretToken.
type CreatedLink struct {
	Link  Link
	Token SecretToken
}

// Resolution describes a validated, authorized share-link access ready for
// acasad to proxy to the owner's acasa-filed.
//
// Security invariant: acasad / acasa-filed MUST confine the resolved realpath
// of TargetPath inside ShareRoot (and for KindFile, refuse symlinks that
// redirect ShareRoot to another path) so symlinks placed inside a shared folder
// cannot escape ShareRoot into the owner's private files.
type Resolution struct {
	LinkID     string
	OwnerID    string
	ShareRoot  string // canonical shared root path (Link.Path) for realpath confinement
	TargetPath string // canonical relative path inside ShareRoot (equals ShareRoot for KindFile)
	Kind       Kind   // the share link's target kind (KindFile or KindFolder), not the subpath's entry kind
}

type storedLink struct {
	link         Link
	tokenHash    string // hex SHA-256 of raw token
	passwordHash string // Argon2id hash from internal/password, or ""
	failedTries  int
	lockouts     int
	lockedUntil  time.Time

	// pwTurn serializes password verification for this link (buffered cap 1)
	// so concurrent guesses cannot bypass lockout or create an error oracle.
	pwTurn    chan struct{}
	pwWaiters int // guarded by Service.mu
}

// Service manages expiring file share links with atomic download counting,
// bounded Argon2id concurrency, and serialized per-link brute-force protection.
type Service struct {
	now   func() time.Time
	slots chan struct{} // global Argon2id concurrency limiter

	mu      sync.Mutex
	byID    map[string]*storedLink
	byHash  map[string]*storedLink
	byOwner map[string]map[string]*storedLink
}

// New constructs a share-link Service. If now is nil, time.Now is used.
func New(now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{
		now:     now,
		slots:   make(chan struct{}, argon2ChecksAtOnce),
		byID:    make(map[string]*storedLink),
		byHash:  make(map[string]*storedLink),
		byOwner: make(map[string]map[string]*storedLink),
	}
}

// Create validates input, checks the owner's active link quota, hashes any
// optional password with Argon2id under the global concurrency cap, generates a
// 256-bit random token (storing only its SHA-256 digest), and returns the new
// Link alongside its one-time SecretToken.
func (s *Service) Create(ctx context.Context, req CreateRequest) (CreatedLink, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !validOwnerID(req.OwnerID) {
		return CreatedLink{}, ErrBadInput
	}
	if req.Kind != KindFile && req.Kind != KindFolder {
		return CreatedLink{}, ErrBadInput
	}
	cleanPath, err := cleanSharePath(req.Path)
	if err != nil {
		return CreatedLink{}, err
	}
	ttl := req.TTL
	if ttl == 0 {
		ttl = DefaultTTL
	}
	if ttl < MinTTL || ttl > MaxTTL {
		return CreatedLink{}, ErrBadInput
	}
	if req.MaxDownloads < 0 || req.MaxDownloads > MaxDownloadsCap {
		return CreatedLink{}, ErrBadInput
	}
	if len(req.Password) > maxRawPasswordBytes {
		return CreatedLink{}, fmt.Errorf("%w: %w", ErrBadInput, password.ErrTooLong)
	}

	// Pre-check owner quota BEFORE spending 64 MiB / CPU on Argon2id.
	now := s.now().UTC()
	s.mu.Lock()
	if s.ownerActiveCountLocked(req.OwnerID, now) >= MaxLinksPerOwner {
		s.mu.Unlock()
		return CreatedLink{}, ErrTooManyLinks
	}
	s.mu.Unlock()

	var pwHash string
	if req.Password != "" {
		release, err := s.enterArgon2(ctx)
		if err != nil {
			return CreatedLink{}, err
		}
		pwHash, err = password.Hash(req.Password)
		release()
		if err != nil {
			return CreatedLink{}, fmt.Errorf("%w: %w", ErrBadInput, err)
		}
	}

	rawTokenBytes := make([]byte, tokenBytes)
	if _, err := rand.Read(rawTokenBytes); err != nil {
		return CreatedLink{}, err
	}
	rawToken := base64.RawURLEncoding.EncodeToString(rawTokenBytes)
	clear(rawTokenBytes)
	hashHex := hashToken(rawToken)

	now = s.now().UTC()
	id := rand.Text()

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.ownerActiveCountLocked(req.OwnerID, now) >= MaxLinksPerOwner {
		return CreatedLink{}, ErrTooManyLinks
	}

	rec := &storedLink{
		link: Link{
			ID:           id,
			OwnerID:      req.OwnerID,
			Path:         cleanPath,
			Kind:         req.Kind,
			HasPassword:  pwHash != "",
			MaxDownloads: req.MaxDownloads,
			CreatedAt:    now,
			ExpiresAt:    now.Add(ttl),
		},
		tokenHash:    hashHex,
		passwordHash: pwHash,
		pwTurn:       make(chan struct{}, 1),
	}
	s.byID[id] = rec
	s.byHash[hashHex] = rec
	if s.byOwner[req.OwnerID] == nil {
		s.byOwner[req.OwnerID] = make(map[string]*storedLink)
	}
	s.byOwner[req.OwnerID][id] = rec

	return CreatedLink{
		Link:  rec.link,
		Token: newSecretToken(rawToken),
	}, nil
}

// Redeem validates a plaintext share-link token, enforces expiry, revocation,
// optional Argon2id password with serialized per-link lockout and global
// concurrency cap, subpath confinement, and atomically consumes one download
// slot (if consumeDownload is true).
func (s *Service) Redeem(ctx context.Context, token, suppliedPassword, subPath string, consumeDownload bool) (Resolution, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(token) == "" || len(token) > maxTokenBytes {
		return Resolution{}, ErrInvalidLink
	}
	hashHex := hashToken(token)
	now := s.now().UTC()

	s.mu.Lock()
	rec, ok := s.byHash[hashHex]
	if !ok {
		s.mu.Unlock()
		return Resolution{}, ErrInvalidLink
	}
	if !isActiveLocked(rec, now) {
		s.deleteLocked(rec)
		s.mu.Unlock()
		return Resolution{}, ErrInvalidLink
	}
	if rec.passwordHash == "" {
		// Passwordless fast path: verify subpath and atomically consume under the same lock.
		defer s.mu.Unlock()
		return s.completeRedeemLocked(rec, subPath, consumeDownload)
	}
	if now.Before(rec.lockedUntil) {
		s.mu.Unlock()
		return Resolution{}, ErrTooManyAttempts
	}
	if suppliedPassword == "" {
		s.mu.Unlock()
		return Resolution{}, ErrPasswordRequired
	}
	if rec.pwWaiters >= maxWaitersPerLink {
		s.mu.Unlock()
		return Resolution{}, ErrBusy
	}
	rec.pwWaiters++
	pwTurn := rec.pwTurn
	linkID := rec.link.ID
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		rec.pwWaiters--
		s.mu.Unlock()
	}()

	// Serialize password verification for this link so concurrent guesses cannot
	// bypass maxPasswordFailures or trigger a wrong-vs-locked error oracle.
	if err := acquireTurn(ctx, pwTurn); err != nil {
		return Resolution{}, err
	}
	defer func() { <-pwTurn }()

	// Re-check active status & lockout AFTER acquiring the per-link turn,
	// BEFORE running Argon2id.
	now = s.now().UTC()
	s.mu.Lock()
	cur, ok := s.byID[linkID]
	if !ok {
		s.mu.Unlock()
		return Resolution{}, ErrInvalidLink
	}
	if !isActiveLocked(cur, now) {
		s.deleteLocked(cur)
		s.mu.Unlock()
		return Resolution{}, ErrInvalidLink
	}
	if now.Before(cur.lockedUntil) {
		s.mu.Unlock()
		return Resolution{}, ErrTooManyAttempts
	}
	pwHash := cur.passwordHash
	s.mu.Unlock()

	var match bool
	if len(suppliedPassword) <= maxRawPasswordBytes {
		release, err := s.enterArgon2(ctx)
		if err != nil {
			return Resolution{}, err
		}
		match, err = password.Check(suppliedPassword, pwHash)
		release()
		if err != nil {
			return Resolution{}, ErrInvalidLink
		}
	}

	// Re-acquire s.mu while still holding pwTurn to update counters or consume download.
	s.mu.Lock()
	defer s.mu.Unlock()

	now = s.now().UTC()
	cur, ok = s.byID[linkID]
	if !ok {
		return Resolution{}, ErrInvalidLink
	}
	if !isActiveLocked(cur, now) {
		s.deleteLocked(cur)
		return Resolution{}, ErrInvalidLink
	}
	if !match {
		cur.failedTries++
		if cur.failedTries >= maxPasswordFailures {
			cur.lockedUntil = now.Add(lockoutDuration(cur.lockouts))
			cur.lockouts++
			cur.failedTries = 0
		}
		return Resolution{}, ErrWrongPassword
	}

	// Password verified on an active, unlocked link: clear brute-force counters
	// even if the requested subPath turns out to be invalid.
	cur.failedTries = 0
	cur.lockouts = 0
	return s.completeRedeemLocked(cur, subPath, consumeDownload)
}

func (s *Service) completeRedeemLocked(cur *storedLink, subPath string, consumeDownload bool) (Resolution, error) {
	targetPath, err := resolveSubpath(cur.link, subPath)
	if err != nil {
		return Resolution{}, err
	}
	if consumeDownload {
		if cur.link.MaxDownloads > 0 && cur.link.DownloadsUsed >= cur.link.MaxDownloads {
			s.deleteLocked(cur)
			return Resolution{}, ErrInvalidLink
		}
		cur.link.DownloadsUsed++
		if cur.link.MaxDownloads > 0 && cur.link.DownloadsUsed >= cur.link.MaxDownloads {
			s.deleteLocked(cur)
		}
	}
	return Resolution{
		LinkID:     cur.link.ID,
		OwnerID:    cur.link.OwnerID,
		ShareRoot:  cur.link.Path,
		TargetPath: targetPath,
		Kind:       cur.link.Kind,
	}, nil
}

// ListForOwner returns all active (non-revoked, non-expired, non-exhausted)
// share links belonging to ownerID, ordered newest first.
func (s *Service) ListForOwner(ownerID string) []Link {
	now := s.now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()

	owned := s.byOwner[ownerID]
	if len(owned) == 0 {
		return nil
	}
	var out []Link
	for _, rec := range owned {
		if !isActiveLocked(rec, now) {
			s.deleteLocked(rec)
			continue
		}
		out = append(out, rec.link)
	}
	slices.SortFunc(out, func(a, b Link) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// Revoke immediately invalidates and removes linkID if it exists and belongs to
// ownerID. Missing, expired, and non-owned link IDs all return ErrInvalidLink
// to prevent cross-owner link-ID existence enumeration.
func (s *Service) Revoke(ownerID, linkID string) error {
	now := s.now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok := s.byID[linkID]
	if !ok || rec.link.OwnerID != ownerID {
		return ErrInvalidLink
	}
	active := isActiveLocked(rec, now)
	rec.link.RevokedAt = now
	s.deleteLocked(rec)
	if !active {
		return ErrInvalidLink
	}
	return nil
}

// RevokeAllForOwner invalidates and removes every share link owned by ownerID
// (e.g. when an account is removed or disabled), returning how many active
// links were revoked.
func (s *Service) RevokeAllForOwner(ownerID string) int {
	now := s.now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()

	owned := s.byOwner[ownerID]
	if len(owned) == 0 {
		return 0
	}
	n := 0
	for _, rec := range owned {
		if isActiveLocked(rec, now) {
			n++
		}
		rec.link.RevokedAt = now
		delete(s.byHash, rec.tokenHash)
		delete(s.byID, rec.link.ID)
	}
	delete(s.byOwner, ownerID)
	return n
}

// PruneExpired removes any remaining expired, revoked, or exhausted link
// records from memory and returns how many were pruned.
func (s *Service) PruneExpired() int {
	now := s.now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()

	removed := 0
	for _, rec := range s.byID {
		if !isActiveLocked(rec, now) {
			s.deleteLocked(rec)
			removed++
		}
	}
	return removed
}

func (s *Service) enterArgon2(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	timer := time.NewTimer(argon2QueueTime)
	defer timer.Stop()
	select {
	case s.slots <- struct{}{}:
		return func() { <-s.slots }, nil
	case <-timer.C:
		return nil, ErrBusy
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func acquireTurn(ctx context.Context, turn chan struct{}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(argon2QueueTime)
	defer timer.Stop()
	select {
	case turn <- struct{}{}:
		return nil
	case <-timer.C:
		return ErrBusy
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) ownerActiveCountLocked(ownerID string, now time.Time) int {
	owned := s.byOwner[ownerID]
	active := 0
	for _, rec := range owned {
		if !isActiveLocked(rec, now) {
			s.deleteLocked(rec)
			continue
		}
		active++
	}
	return active
}

func (s *Service) deleteLocked(rec *storedLink) {
	delete(s.byHash, rec.tokenHash)
	delete(s.byID, rec.link.ID)
	if owned := s.byOwner[rec.link.OwnerID]; owned != nil {
		delete(owned, rec.link.ID)
		if len(owned) == 0 {
			delete(s.byOwner, rec.link.OwnerID)
		}
	}
}

func isActiveLocked(rec *storedLink, now time.Time) bool {
	if !rec.link.RevokedAt.IsZero() {
		return false
	}
	if !now.Before(rec.link.ExpiresAt) {
		return false
	}
	if rec.link.MaxDownloads > 0 && rec.link.DownloadsUsed >= rec.link.MaxDownloads {
		return false
	}
	return true
}

func lockoutDuration(lockouts int) time.Duration {
	if lockouts < 0 {
		return firstLockout
	}
	shift := min(lockouts, 10)
	d := firstLockout << shift
	if d > maxLockout || d <= 0 {
		return maxLockout
	}
	return d
}

func validOwnerID(id string) bool {
	if id == "" || len(id) > maxOwnerIDBytes || id != strings.TrimSpace(id) {
		return false
	}
	if !utf8.ValidString(id) || strings.ContainsRune(id, utf8.RuneError) || strings.ContainsFunc(id, unicode.IsControl) {
		return false
	}
	return true
}

func resolveSubpath(link Link, rel string) (string, error) {
	if rel == "" {
		return link.Path, nil
	}
	if link.Kind != KindFolder {
		return "", ErrBadPath
	}
	cleanSub, err := cleanSharePath(rel)
	if err != nil {
		return "", err
	}
	joined := path.Join(link.Path, cleanSub)
	if len(joined) > maxSharePathBytes || !strings.HasPrefix(joined, link.Path+"/") {
		return "", ErrBadPath
	}
	return joined, nil
}

func cleanSharePath(p string) (string, error) {
	if p == "" || len(p) > maxSharePathBytes {
		return "", ErrBadPath
	}
	if !utf8.ValidString(p) || strings.ContainsRune(p, utf8.RuneError) || strings.ContainsRune(p, 0) || strings.ContainsRune(p, '\\') {
		return "", ErrBadPath
	}
	if strings.ContainsFunc(p, unicode.IsControl) {
		return "", ErrBadPath
	}
	if !filepath.IsLocal(p) {
		return "", ErrBadPath
	}
	// Validate raw segments BEFORE cleaning so traversal/dot/internal segments
	// like ".acasa-uploads/../public.txt", "a/./b", or "a/" are never rewritten.
	for part := range strings.SplitSeq(p, "/") {
		if part == "" || part == "." || part == ".." || len(part) > maxNameBytes {
			return "", ErrBadPath
		}
		if strings.HasPrefix(strings.ToLower(part), acasaPrefix) {
			return "", ErrBadPath
		}
	}
	cleaned := path.Clean(p)
	if cleaned != p {
		return "", ErrBadPath
	}
	return cleaned, nil
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
