package pairing

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/pairing/store"
)

const (
	claimFreeAttempts = 5
	claimFirstWait    = time.Minute
	claimLongestWait  = 15 * time.Minute
	claimMaxCounters  = 10_000
)

var (
	// ErrProofRequired is returned when StartPairingCtx is called without a
	// caller proof verifier (password or passkey check).
	ErrProofRequired = errors.New("caller proof verification is required")
	// ErrCertUnavailable is returned when the server pairing certificate could
	// not be loaded, preventing new QR pairing sessions while still allowing
	// existing devices to be listed and revoked.
	ErrCertUnavailable = errors.New("server pairing certificate is unavailable")
)

// ProofCheck verifies caller identity (for example password or passkey) before
// starting a pairing session. It may return a transactional confirmation hook
// that re-checks inside the SQLite write transaction that credentials were not
// changed or reset while verification was running.
type ProofCheck func(ctx context.Context) (confirmInTx func(context.Context, *sql.Tx) error, err error)

// WaitError says the caller must wait before attempting to claim another
// pairing code from this network address.
type WaitError struct {
	Wait time.Duration
}

func (e *WaitError) Error() string { return "too many pairing attempts" }

type claimCounter struct {
	wrong int
	until time.Time
	last  time.Time
}

type claimGuard struct {
	now      func() time.Time
	mu       sync.Mutex
	counters map[string]claimCounter
}

func newClaimGuard(now func() time.Time) *claimGuard {
	return &claimGuard{now: now, counters: map[string]claimCounter{}}
}

func (g *claimGuard) wait(address string) time.Duration {
	if address == "" {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return max(0, g.counters[address].until.Sub(g.now()))
}

func (g *claimGuard) wrong(address string) {
	if address == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if _, ok := g.counters[address]; !ok && len(g.counters) >= claimMaxCounters {
		for k, c := range g.counters {
			if now.Sub(c.last) > claimLongestWait {
				delete(g.counters, k)
			}
		}
		for k := range g.counters {
			if len(g.counters) < claimMaxCounters {
				break
			}
			delete(g.counters, k)
		}
	}
	c := g.counters[address]
	c.wrong++
	c.last = now
	if c.wrong >= claimFreeAttempts {
		wait := claimLongestWait
		if n := c.wrong - claimFreeAttempts; n < 4 {
			wait = min(wait, claimFirstWait<<n)
		}
		c.until = now.Add(wait)
	}
	g.counters[address] = c
}

func (g *claimGuard) right(address string) {
	if address == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.counters, address)
}

// NewManagerWithDB creates a SQLite-backed pairing Manager pinned to cert.
// Both short-lived single-use pairing sessions and paired devices are stored in
// acasa.db so single-use claims execute in one transaction and paired devices
// survive restarts.
func NewManagerWithDB(db *database.DB, cert ServerCert) (*Manager, error) {
	if db == nil {
		return nil, errors.New("pairing database is required")
	}
	fp := strings.ToLower(strings.TrimSpace(cert.FingerprintSHA256))
	if !hexSHA256Re.MatchString(fp) {
		return nil, ErrInvalidCertPrint
	}
	spki := strings.ToLower(strings.TrimSpace(cert.SPKIFingerprintSHA256))
	if spki != "" && !hexSHA256Re.MatchString(spki) {
		return nil, ErrInvalidCertPrint
	}
	m := &Manager{
		certFingerprint: fp,
		spkiFingerprint: spki,
		now:             time.Now,
		db:              db,
		read:            store.New(db.Read()),
		sessions:        map[string]*pendingPairing{},
		devices:         map[string]storedDevice{},
	}
	m.guard = newClaimGuard(func() time.Time { return m.now() })
	return m, nil
}

// NewManagerWithoutCert creates a degraded SQLite-backed Manager used when the
// server pairing certificate could not be loaded (for example, expired cert or
// pre-NTP clock). Listing, authenticating, and revoking existing devices keep
// working while starting new QR pairing sessions fails closed with
// ErrCertUnavailable.
func NewManagerWithoutCert(db *database.DB) (*Manager, error) {
	if db == nil {
		return nil, errors.New("pairing database is required")
	}
	m := &Manager{
		now:      time.Now,
		db:       db,
		read:     store.New(db.Read()),
		sessions: map[string]*pendingPairing{},
		devices:  map[string]storedDevice{},
	}
	m.guard = newClaimGuard(func() time.Time { return m.now() })
	return m, nil
}

// StartPairingCtx creates a short-lived (2 min), single-use QR pairing session
// for accountID after verifying caller proof via verifyProof (required).
func (m *Manager) StartPairingCtx(ctx context.Context, accountID, localURL, remoteURL string, verifyProof ProofCheck) (Session, error) {
	if verifyProof == nil {
		return Session{}, ErrProofRequired
	}
	if m.certFingerprint == "" {
		return Session{}, ErrCertUnavailable
	}
	confirmInTx, err := verifyProof(ctx)
	if err != nil {
		return Session{}, err
	}
	if m.db == nil {
		return m.StartPairing(accountID, localURL, remoteURL)
	}
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return Session{}, errors.New("account id is required")
	}
	cleanLocal, err := validateHTTPSURL(localURL)
	if err != nil {
		return Session{}, fmt.Errorf("local_url: %w", err)
	}
	cleanRemote := ""
	if strings.TrimSpace(remoteURL) != "" {
		cleanRemote, err = validateHTTPSURL(remoteURL)
		if err != nil {
			return Session{}, fmt.Errorf("remote_url: %w", err)
		}
	}

	now := time.UnixMilli(m.now().UTC().UnixMilli()).UTC()
	expiresAt := now.Add(PairingLifetime)
	sessionID := rand.Text()
	code := rand.Text() + rand.Text() // 256-bit single-use pairing code
	codeHash := sha256.Sum256([]byte(code))

	err = m.db.Write(ctx, func(tx *sql.Tx) error {
		if confirmInTx != nil {
			if err := confirmInTx(ctx, tx); err != nil {
				return err
			}
		}
		q := store.New(tx)
		if err := q.PurgeExpiredPairingSessions(ctx, now.UnixMilli()); err != nil {
			return err
		}
		globalCount, err := q.CountPendingPairingSessions(ctx, now.UnixMilli())
		if err != nil {
			return err
		}
		acctCount, err := q.CountPendingPairingSessionsForAccount(ctx, store.CountPendingPairingSessionsForAccountParams{
			AccountID: accountID,
			ExpiresAt: now.UnixMilli(),
		})
		if err != nil {
			return err
		}
		if globalCount >= maxPendingPairsGlobal || acctCount >= maxPendingPerAccount {
			return ErrTooManyPairings
		}
		return q.CreatePairingSession(ctx, store.CreatePairingSessionParams{
			ID:        sessionID,
			AccountID: accountID,
			CodeHash:  codeHash[:],
			ExpiresAt: expiresAt.UnixMilli(),
		})
	})
	if err != nil {
		return Session{}, err
	}
	return Session{
		SessionID: sessionID,
		AccountID: accountID,
		QR: QRPayload{
			Version:               1,
			Code:                  code,
			CertFingerprintSHA256: m.certFingerprint,
			SPKIFingerprintSHA256: m.spkiFingerprint,
			LocalURL:              cleanLocal,
			RemoteURL:             cleanRemote,
			ExpiresAt:             expiresAt,
		},
	}, nil
}

// ClaimPairingFrom exchanges a scanned single-use pairing code for a named
// Device and 256-bit bearer token (returned once), applying per-IP rate
// limiting and consuming the pairing code atomically in one transaction.
func (m *Manager) ClaimPairingFrom(ctx context.Context, address, code, deviceName string) (Device, string, error) {
	if m.guard != nil {
		if wait := m.guard.wait(address); wait > 0 {
			return Device{}, "", &WaitError{Wait: wait}
		}
	}
	cleanName := sanitizeDeviceName(deviceName)
	if cleanName == "" {
		return Device{}, "", ErrInvalidDevice
	}
	if code == "" || strings.TrimSpace(code) != code {
		if m.guard != nil {
			m.guard.wrong(address)
		}
		return Device{}, "", ErrPairingNotFound
	}

	if m.db == nil {
		dev, tok, err := m.ClaimPairing(code, cleanName)
		if err != nil {
			if m.guard != nil && (errors.Is(err, ErrPairingNotFound) || errors.Is(err, ErrPairingExpired)) {
				m.guard.wrong(address)
			}
			return Device{}, "", err
		}
		if m.guard != nil {
			m.guard.right(address)
		}
		return dev, tok, nil
	}

	sum := sha256.Sum256([]byte(code))
	// Fast read-only pre-check avoids acquiring SQLite's write lock on invalid guesses.
	if _, err := m.read.GetPairingSessionByCodeHash(ctx, sum[:]); errors.Is(err, sql.ErrNoRows) {
		if m.guard != nil {
			m.guard.wrong(address)
		}
		return Device{}, "", ErrPairingNotFound
	} else if err != nil {
		return Device{}, "", err
	}

	now := time.UnixMilli(m.now().UTC().UnixMilli()).UTC()
	var (
		dev      Device
		rawToken string
		expired  bool
	)
	err := m.db.Write(ctx, func(tx *sql.Tx) error {
		q := store.New(tx)
		sess, err := q.GetPairingSessionByCodeHash(ctx, sum[:])
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPairingNotFound
		}
		if err != nil {
			return err
		}
		if now.UnixMilli() > sess.ExpiresAt {
			// Return nil so the deletion actually commits instead of rolling back.
			if delErr := q.DeletePairingSession(ctx, sess.ID); delErr != nil {
				return delErr
			}
			if purgeErr := q.PurgeExpiredPairingSessions(ctx, now.UnixMilli()); purgeErr != nil {
				return purgeErr
			}
			expired = true
			return nil
		}
		totalDevices, err := q.CountDevices(ctx)
		if err != nil {
			return err
		}
		acctDevices, err := q.CountDevicesForAccount(ctx, sess.AccountID)
		if err != nil {
			return err
		}
		if totalDevices >= maxDevicesGlobal || acctDevices >= maxDevicesPerAccount {
			return ErrMaxDevices
		}

		rawToken = strings.ToLower(brand.Name) + "_dev_" + rand.Text() + rand.Text()
		tokenHash := sha256.Sum256([]byte(rawToken))
		dev = Device{
			ID:         rand.Text(),
			AccountID:  sess.AccountID,
			Name:       cleanName,
			CreatedAt:  now,
			LastUsedAt: now,
		}
		if err := q.CreateDevice(ctx, store.CreateDeviceParams{
			ID:         dev.ID,
			AccountID:  dev.AccountID,
			Name:       dev.Name,
			TokenHash:  tokenHash[:],
			CreatedAt:  now.UnixMilli(),
			LastUsedAt: now.UnixMilli(),
		}); err != nil {
			return err
		}
		// Replace code_hash with fresh random bytes so the consumed pairing code
		// hash is removed immediately while keeping UNIQUE(code_hash) satisfied.
		var spent [32]byte
		_, _ = rand.Read(spent[:])
		n, err := q.ClaimPairingSession(ctx, store.ClaimPairingSessionParams{
			ClaimedDeviceID: sql.NullString{String: dev.ID, Valid: true},
			CodeHash:        spent[:],
			ID:              sess.ID,
		})
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrPairingNotFound
		}
		return q.PurgeExpiredPairingSessions(ctx, now.UnixMilli())
	})
	if err != nil {
		if m.guard != nil && errors.Is(err, ErrPairingNotFound) {
			m.guard.wrong(address)
		}
		return Device{}, "", err
	}
	if expired {
		if m.guard != nil {
			m.guard.wrong(address)
		}
		return Device{}, "", ErrPairingExpired
	}
	if m.guard != nil {
		m.guard.right(address)
	}
	return dev, rawToken, nil
}

// PollPairingCtx reports whether sessionID (owned by accountID) is pending,
// claimed, or expired. Claimed or expired sessions are deleted once observed.
func (m *Manager) PollPairingCtx(ctx context.Context, sessionID, accountID string) (PollStatus, error) {
	if m.db == nil {
		return m.PollPairing(sessionID, accountID)
	}
	accountID = strings.TrimSpace(accountID)
	now := m.now().UTC().UnixMilli()
	var (
		status   PollStatus
		notFound bool
	)
	err := m.db.Write(ctx, func(tx *sql.Tx) error {
		q := store.New(tx)
		sess, err := q.GetPairingSessionForAccount(ctx, store.GetPairingSessionForAccountParams{
			ID:        sessionID,
			AccountID: accountID,
		})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPairingNotFound
		}
		if err != nil {
			return err
		}
		if sess.ClaimedDeviceID.Valid && sess.ClaimedDeviceID.String != "" {
			devRow, err := q.GetDevice(ctx, sess.ClaimedDeviceID.String)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err := q.DeletePairingSession(ctx, sess.ID); err != nil {
				return err
			}
			if errors.Is(err, sql.ErrNoRows) {
				notFound = true
				return nil
			}
			dev := deviceFromStore(devRow)
			status = PollStatus{State: "claimed", Device: &dev}
			return nil
		}
		if now > sess.ExpiresAt {
			if err := q.DeletePairingSession(ctx, sess.ID); err != nil {
				return err
			}
			status = PollStatus{State: "expired"}
			return nil
		}
		status = PollStatus{State: "pending"}
		return nil
	})
	if err != nil {
		return PollStatus{}, err
	}
	if notFound {
		return PollStatus{}, ErrPairingNotFound
	}
	return status, nil
}

// AuthenticateDeviceCtx validates a companion device's bearer token strictly
// (no whitespace trimming) and updates LastUsedAt at most hourly.
func (m *Manager) AuthenticateDeviceCtx(ctx context.Context, rawToken string) (Device, error) {
	if m.db == nil {
		return m.AuthenticateDevice(rawToken)
	}
	if rawToken == "" {
		return Device{}, ErrUnauthorized
	}
	sum := sha256.Sum256([]byte(rawToken))
	row, err := m.read.GetDeviceByTokenHash(ctx, sum[:])
	if errors.Is(err, sql.ErrNoRows) {
		return Device{}, ErrUnauthorized
	}
	if err != nil {
		return Device{}, err
	}
	dev := deviceFromStore(row)
	now := time.UnixMilli(m.now().UTC().UnixMilli()).UTC()
	if now.Sub(dev.LastUsedAt) >= touchEvery {
		touchCtx, cancel := context.WithTimeout(ctx, time.Second)
		err := m.db.Write(touchCtx, func(tx *sql.Tx) error {
			return store.New(tx).TouchDevice(touchCtx, store.TouchDeviceParams{
				LastUsedAt:   now.UnixMilli(),
				ID:           dev.ID,
				LastUsedAt_2: now.UnixMilli(),
			})
		})
		cancel()
		if err != nil {
			slog.Warn("device last_used_at could not be saved", "error", err)
		} else {
			dev.LastUsedAt = now
		}
	}
	return dev, nil
}

// ListDevicesCtx returns all active paired devices belonging to accountID.
func (m *Manager) ListDevicesCtx(ctx context.Context, accountID string) ([]Device, error) {
	if m.db == nil {
		return m.ListDevices(accountID), nil
	}
	rows, err := m.read.ListDevicesForAccount(ctx, strings.TrimSpace(accountID))
	if err != nil {
		return nil, err
	}
	out := make([]Device, len(rows))
	for i, row := range rows {
		out[i] = deviceFromStore(row)
	}
	return out, nil
}

// RevokeDeviceCtx immediately revokes a single paired device owned by accountID.
func (m *Manager) RevokeDeviceCtx(ctx context.Context, accountID, deviceID string) error {
	if m.db == nil {
		return m.RevokeDevice(accountID, deviceID)
	}
	var n int64
	err := m.db.Write(ctx, func(tx *sql.Tx) error {
		var execErr error
		n, execErr = store.New(tx).DeleteDeviceForAccount(ctx, store.DeleteDeviceForAccountParams{
			ID:        deviceID,
			AccountID: strings.TrimSpace(accountID),
		})
		return execErr
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrDeviceNotFound
	}
	return nil
}

// RevokeAllForAccount revokes all paired devices and pending pairing sessions
// belonging to accountID.
func (m *Manager) RevokeAllForAccount(ctx context.Context, accountID string) error {
	accountID = strings.TrimSpace(accountID)
	if m.db == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		for id, sd := range m.devices {
			if sd.device.AccountID == accountID {
				delete(m.devices, id)
			}
		}
		for id, sess := range m.sessions {
			if sess.accountID == accountID {
				delete(m.sessions, id)
			}
		}
		return nil
	}
	return m.db.Write(ctx, func(tx *sql.Tx) error {
		q := store.New(tx)
		if err := q.DeleteAllPairingSessionsForAccount(ctx, accountID); err != nil {
			return err
		}
		return q.DeleteAllDevicesForAccount(ctx, accountID)
	})
}

func deviceFromStore(row store.Device) Device {
	return Device{
		ID:         row.ID,
		AccountID:  row.AccountID,
		Name:       row.Name,
		CreatedAt:  time.UnixMilli(row.CreatedAt).UTC(),
		LastUsedAt: time.UnixMilli(row.LastUsedAt).UTC(),
	}
}
