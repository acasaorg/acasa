package pairing

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/pairing/store"
)

const (
	// PairingLifetime is how long a QR pairing code remains valid.
	PairingLifetime       = 2 * time.Minute
	maxPendingPairsGlobal = 16
	maxPendingPerAccount  = 4
	maxDeviceName         = 64
	maxDevicesGlobal      = 256
	maxDevicesPerAccount  = 32
	maxServerURLLen       = 256
	touchEvery            = time.Hour
)

// Sentinel errors returned by Manager.
var (
	ErrPairingNotFound  = errors.New("pairing session not found or already used")
	ErrPairingExpired   = errors.New("pairing code expired")
	ErrInvalidDevice    = errors.New("invalid device name")
	ErrDeviceNotFound   = errors.New("device not found")
	ErrUnauthorized     = errors.New("invalid or revoked device token")
	ErrTooManyPairings  = errors.New("too many pending pairing codes")
	ErrMaxDevices       = errors.New("maximum number of paired devices reached")
	ErrInvalidURL       = errors.New("invalid HTTPS server URL")
	ErrInvalidCertPrint = errors.New("invalid certificate SHA-256 fingerprint")
)

var hexSHA256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)

// QRPayload is the JSON structure encoded into the short-lived pairing QR code
// scanned by the companion phone app. String/GoString/LogValue redact Code.
type QRPayload struct {
	Version               int       `json:"v"`
	Code                  string    `json:"code"`
	CertFingerprintSHA256 string    `json:"cert_sha256"`
	SPKIFingerprintSHA256 string    `json:"spki_sha256,omitempty"`
	LocalURL              string    `json:"local_url"`
	RemoteURL             string    `json:"remote_url,omitempty"`
	ExpiresAt             time.Time `json:"expires_at"`
}

// String redacts the secret pairing code.
func (q QRPayload) String() string {
	return fmt.Sprintf("QRPayload{v:%d, local:%q, remote:%q, expires:%s, code:[REDACTED]}", q.Version, q.LocalURL, q.RemoteURL, q.ExpiresAt.Format(time.RFC3339))
}

// GoString redacts the secret pairing code.
func (q QRPayload) GoString() string { return q.String() }

// LogValue redacts the secret pairing code in slog output.
func (q QRPayload) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Int("v", q.Version),
		slog.String("local_url", q.LocalURL),
		slog.String("remote_url", q.RemoteURL),
		slog.Time("expires_at", q.ExpiresAt),
	)
}

// Session is returned to the web UI when starting a device pairing flow.
type Session struct {
	SessionID string    `json:"session_id"`
	AccountID string    `json:"account_id"`
	QR        QRPayload `json:"qr"`
}

// String redacts the embedded QR pairing code.
func (s Session) String() string {
	return fmt.Sprintf("Session{id:%s, account:%s, qr:%s}", s.SessionID, s.AccountID, s.QR.String())
}

// GoString redacts the embedded QR pairing code.
func (s Session) GoString() string { return s.String() }

// LogValue redacts the embedded QR pairing code in slog output.
func (s Session) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("session_id", s.SessionID),
		slog.String("account_id", s.AccountID),
		slog.Any("qr", s.QR),
	)
}

// PollStatus reports the state of an active pairing session to the web UI.
type PollStatus struct {
	State  string  `json:"state"` // pending, claimed, expired
	Device *Device `json:"device,omitempty"`
}

// Device is a named paired companion device (never exposes its token hash).
type Device struct {
	ID         string    `json:"id"`
	AccountID  string    `json:"account_id"`
	Name       string    `json:"name"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
}

type pendingPairing struct {
	sessionID string
	accountID string
	codeHash  [32]byte
	expiresAt time.Time
	claimed   bool
	device    *Device
}

type storedDevice struct {
	device    Device
	tokenHash [32]byte
}

// Manager coordinates short-lived QR pairing sessions and per-device tokens
// in memory. Callers exposing ClaimPairing over HTTP should apply IP/rate
// limiting (such as internal/accounts' login guard).
type Manager struct {
	certFingerprint string
	spkiFingerprint string
	now             func() time.Time
	db              *database.DB
	read            *store.Queries
	guard           *claimGuard

	mu       sync.RWMutex
	sessions map[string]*pendingPairing // by sessionID
	devices  map[string]storedDevice    // by deviceID
}

// NewManager creates an in-memory pairing Manager pinned to certFingerprintSHA256.
// Production servers should use NewManagerWithDB so paired devices survive restarts.
func NewManager(certFingerprintSHA256 string) (*Manager, error) {
	fp := strings.ToLower(strings.TrimSpace(certFingerprintSHA256))
	if !hexSHA256Re.MatchString(fp) {
		return nil, ErrInvalidCertPrint
	}
	m := &Manager{
		certFingerprint: fp,
		now:             time.Now,
		sessions:        map[string]*pendingPairing{},
		devices:         map[string]storedDevice{},
	}
	m.guard = newClaimGuard(func() time.Time { return m.now() })
	return m, nil
}

// StartPairing creates a short-lived (2 min), single-use QR pairing session
// for accountID. Both localURL and optional remoteURL MUST be valid HTTPS URLs.
func (m *Manager) StartPairing(accountID, localURL, remoteURL string) (Session, error) {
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

	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now().UTC()
	m.purgeExpiredLocked(now)

	pendingGlobal, pendingForAccount := 0, 0
	for _, s := range m.sessions {
		if !s.claimed {
			pendingGlobal++
			if s.accountID == accountID {
				pendingForAccount++
			}
		}
	}
	if pendingGlobal >= maxPendingPairsGlobal || pendingForAccount >= maxPendingPerAccount {
		return Session{}, ErrTooManyPairings
	}

	sessionID := rand.Text()
	// 256-bit single-use pairing code (matching internal/accounts/sessions.go).
	code := rand.Text() + rand.Text()
	expiresAt := now.Add(PairingLifetime)
	m.sessions[sessionID] = &pendingPairing{
		sessionID: sessionID,
		accountID: accountID,
		codeHash:  sha256.Sum256([]byte(code)),
		expiresAt: expiresAt,
	}
	return Session{
		SessionID: sessionID,
		AccountID: accountID,
		QR: QRPayload{
			Version:               1,
			Code:                  code,
			CertFingerprintSHA256: m.certFingerprint,
			LocalURL:              cleanLocal,
			RemoteURL:             cleanRemote,
			ExpiresAt:             expiresAt,
		},
	}, nil
}

// ClaimPairing exchanges a scanned single-use pairing code for a named Device
// and a 256-bit per-device bearer token returned exactly once.
func (m *Manager) ClaimPairing(code, deviceName string) (Device, string, error) {
	cleanName := sanitizeDeviceName(deviceName)
	if cleanName == "" {
		return Device{}, "", ErrInvalidDevice
	}
	if code == "" || strings.TrimSpace(code) != code {
		return Device{}, "", ErrPairingNotFound
	}
	sum := sha256.Sum256([]byte(code))

	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now().UTC()

	var matched *pendingPairing
	for _, s := range m.sessions {
		if !s.claimed && subtle.ConstantTimeCompare(s.codeHash[:], sum[:]) == 1 {
			matched = s
		}
	}
	if matched == nil {
		m.purgeExpiredLocked(now)
		return Device{}, "", ErrPairingNotFound
	}
	if now.After(matched.expiresAt) {
		delete(m.sessions, matched.sessionID)
		m.purgeExpiredLocked(now)
		return Device{}, "", ErrPairingExpired
	}

	acctDevices := 0
	for _, sd := range m.devices {
		if sd.device.AccountID == matched.accountID {
			acctDevices++
		}
	}
	if len(m.devices) >= maxDevicesGlobal || acctDevices >= maxDevicesPerAccount {
		return Device{}, "", ErrMaxDevices
	}

	// 256-bit bearer token derived from internal/brand.Name.
	rawToken := strings.ToLower(brand.Name) + "_dev_" + rand.Text() + rand.Text()
	dev := Device{
		ID:         rand.Text(),
		AccountID:  matched.accountID,
		Name:       cleanName,
		CreatedAt:  now,
		LastUsedAt: now,
	}
	m.devices[dev.ID] = storedDevice{
		device:    dev,
		tokenHash: sha256.Sum256([]byte(rawToken)),
	}
	matched.claimed = true
	matched.codeHash = [32]byte{} // zero single-use secret hash immediately
	devCopy := dev
	matched.device = &devCopy
	m.purgeExpiredLocked(now)
	return dev, rawToken, nil
}

// PollPairing reports whether sessionID (owned by accountID) is pending,
// claimed, or expired. Claimed sessions are cleaned up once observed.
func (m *Manager) PollPairing(sessionID, accountID string) (PollStatus, error) {
	accountID = strings.TrimSpace(accountID)
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now().UTC()

	s, ok := m.sessions[sessionID]
	if !ok || s.accountID != accountID {
		return PollStatus{}, ErrPairingNotFound
	}
	if s.claimed && s.device != nil {
		devCopy := *s.device
		delete(m.sessions, sessionID)
		return PollStatus{State: "claimed", Device: &devCopy}, nil
	}
	if now.After(s.expiresAt) {
		delete(m.sessions, sessionID)
		return PollStatus{State: "expired"}, nil
	}
	return PollStatus{State: "pending"}, nil
}

// AuthenticateDevice validates a companion device's bearer token strictly (no
// whitespace trimming) in constant time and updates LastUsedAt at most hourly.
func (m *Manager) AuthenticateDevice(rawToken string) (Device, error) {
	if rawToken == "" {
		return Device{}, ErrUnauthorized
	}
	sum := sha256.Sum256([]byte(rawToken))

	m.mu.RLock()
	var (
		matchedID string
		matched   Device
		found     bool
	)
	for id, sd := range m.devices {
		if subtle.ConstantTimeCompare(sd.tokenHash[:], sum[:]) == 1 {
			matchedID = id
			matched = sd.device
			found = true
		}
	}
	now := m.now().UTC()
	needsTouch := found && now.Sub(matched.LastUsedAt) >= touchEvery
	m.mu.RUnlock()

	if !found {
		return Device{}, ErrUnauthorized
	}
	if needsTouch {
		m.mu.Lock()
		if sd, stillThere := m.devices[matchedID]; stillThere {
			t := m.now().UTC()
			if t.After(sd.device.LastUsedAt) {
				sd.device.LastUsedAt = t
				m.devices[matchedID] = sd
			}
			matched = sd.device
		} else {
			m.mu.Unlock()
			return Device{}, ErrUnauthorized
		}
		m.mu.Unlock()
	}
	return matched, nil
}

// ListDevices returns all active paired devices belonging to accountID.
func (m *Manager) ListDevices(accountID string) []Device {
	accountID = strings.TrimSpace(accountID)
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Device, 0)
	for _, sd := range m.devices {
		if sd.device.AccountID == accountID {
			out = append(out, sd.device)
		}
	}
	slices.SortFunc(out, func(a, b Device) int {
		if a.CreatedAt.Equal(b.CreatedAt) {
			return strings.Compare(a.ID, b.ID)
		}
		if a.CreatedAt.After(b.CreatedAt) {
			return -1
		}
		return 1
	})
	return out
}

// RevokeDevice immediately revokes a single paired device owned by accountID.
func (m *Manager) RevokeDevice(accountID, deviceID string) error {
	accountID = strings.TrimSpace(accountID)
	m.mu.Lock()
	defer m.mu.Unlock()
	sd, ok := m.devices[deviceID]
	if !ok || sd.device.AccountID != accountID {
		return ErrDeviceNotFound
	}
	delete(m.devices, deviceID)
	return nil
}

func (m *Manager) purgeExpiredLocked(now time.Time) {
	for id, s := range m.sessions {
		if now.After(s.expiresAt) {
			delete(m.sessions, id)
		}
	}
}

func validateHTTPSURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if len(s) == 0 || len(s) > maxServerURLLen {
		return "", ErrInvalidURL
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return "", ErrInvalidURL
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", ErrInvalidURL
	}
	if u.Path != "" && u.Path != "/" {
		return "", ErrInvalidURL
	}
	host := u.Hostname()
	if host == "" {
		return "", ErrInvalidURL
	}
	if portStr := u.Port(); portStr != "" {
		p, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil || p == 0 || strconv.FormatUint(p, 10) != portStr {
			return "", ErrInvalidURL
		}
	}
	return "https://" + u.Host, nil
}

func sanitizeDeviceName(s string) string {
	s = strings.ToValidUTF8(strings.TrimSpace(s), "")
	var b strings.Builder
	count := 0
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		if count >= maxDeviceName {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}
