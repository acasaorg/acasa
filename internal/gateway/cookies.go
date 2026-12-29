package gateway

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	sealedPrefix   = "acasa_app_"
	maxCookieBytes = 4096
)

// AppPolicy declares per-app cookie sealing and cross-origin rules from
// app.yaml (docs/design/2026-12-25-app-names-and-cookies.md).
type AppPolicy struct {
	// SealedCookies lists cookie names (or prefixes ending with "*") that are
	// always sealed and forced HttpOnly, even when the app omits HttpOnly.
	SealedCookies []string
	// ReadableCookies lists cookie names (or prefixes ending with "*") that
	// browser scripts read and therefore pass through unsealed.
	ReadableCookies []string
	// AllowedOrigins lists explicit cross-origin exceptions (scheme://host[:port]).
	AllowedOrigins []string
}

// Sealer encrypts and authenticates per-app, per-account cookies using
// AES-256-GCM.
type Sealer struct {
	aead cipher.AEAD
}

// NewSealer creates a Sealer from a 32-byte key.
func NewSealer(key [32]byte) (*Sealer, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Sealer{aead: aead}, nil
}

// NewRandomSealer creates an ephemeral in-memory Sealer.
func NewRandomSealer() *Sealer {
	var key [32]byte
	_, _ = rand.Read(key[:])
	s, err := NewSealer(key)
	if err != nil {
		panic(err)
	}
	return s
}

// LoadOrCreateSealKey loads a 32-byte sealing key from path (creating it
// atomically with 0600 permissions if missing).
func LoadOrCreateSealKey(path string) (*Sealer, error) {
	if path == "" {
		return NewRandomSealer(), nil
	}
	raw, err := os.ReadFile(path) //nolint:gosec // controlled private state path
	if err == nil && len(raw) == 32 {
		var key [32]byte
		copy(key[:], raw)
		return NewSealer(key)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read gateway seal key: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create seal key dir: %w", err)
	}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // controlled private state path
	if errors.Is(err, fs.ErrExist) {
		raw, readErr := os.ReadFile(path) //nolint:gosec // controlled private state path
		if readErr != nil || len(raw) != 32 {
			return nil, fmt.Errorf("read gateway seal key: %w", readErr)
		}
		copy(key[:], raw)
		return NewSealer(key)
	}
	if err != nil {
		return nil, err
	}
	if _, err := f.Write(key[:]); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	if d, err := os.Open(dir); err == nil { //nolint:gosec // controlled private state dir
		_ = d.Sync()
		_ = d.Close()
	}
	return NewSealer(key)
}

func (s *Sealer) seal(aad, plaintext string) (string, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	ct := s.aead.Seal(nonce, nonce, []byte(plaintext), []byte(aad))
	return base64.RawURLEncoding.EncodeToString(ct), nil
}

func (s *Sealer) open(aad, encoded string) (string, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", false
	}
	ns := s.aead.NonceSize()
	if len(raw) < ns {
		return "", false
	}
	pt, err := s.aead.Open(nil, raw[:ns], raw[ns:], []byte(aad))
	if err != nil {
		return "", false
	}
	return string(pt), true
}

func cookieAAD(app, accountID, origName string) string {
	return "cookie\x00" + app + "\x00" + accountID + "\x00" + origName
}

var browserCookiePrefixes = []string{"__Host-", "__Secure-", "__Http-"}

func splitBrowserPrefix(name string) (prefix, base string) {
	for _, p := range browserCookiePrefixes {
		if strings.HasPrefix(name, p) {
			return p, name[len(p):]
		}
	}
	return "", name
}

func sealedCookieName(app, origName string) string {
	prefix, base := splitBrowserPrefix(origName)
	return prefix + sealedPrefix + app + "_" + base
}

func parseSealedCookieName(app, wireName string) (origName string, isThisApp, isAnySealed bool) {
	prefix, rest := splitBrowserPrefix(wireName)
	if !strings.HasPrefix(rest, sealedPrefix) {
		return "", false, false
	}
	appPrefix := sealedPrefix + app + "_"
	if !strings.HasPrefix(rest, appPrefix) {
		return "", false, true
	}
	base := rest[len(appPrefix):]
	// Reserve double-underscore suffix (e.g. __acct) for gateway internal cookies.
	if base == "" || strings.HasPrefix(base, "_") {
		return "", false, true
	}
	return prefix + base, true, true
}

func matchesCookiePattern(patterns []string, name string) bool {
	for _, p := range patterns {
		if strings.HasSuffix(p, "*") {
			if strings.HasPrefix(name, strings.TrimSuffix(p, "*")) {
				return true
			}
			continue
		}
		if name == p {
			return true
		}
	}
	return false
}

func isCookieDeletion(c *http.Cookie, now time.Time) bool {
	return c.MaxAge < 0 || (!c.Expires.IsZero() && c.Expires.Before(now))
}

// sealResponseCookies rewrites Set-Cookie headers from an app:
//   - strips Domain on every cookie so no app sets cookies for parent domains;
//   - seals HttpOnly cookies and cookies matching policy.SealedCookies (or
//     previously learned HttpOnly names) to (app, accountID, origName);
//   - enforces the 4 KiB browser cookie size ceiling.
func sealResponseCookies(app, accountID string, policy AppPolicy, isLearned func(string) bool, learn func(string), h http.Header, sealer *Sealer) {
	rawValues := h.Values("Set-Cookie")
	if len(rawValues) == 0 {
		return
	}
	now := time.Now()
	out := make([]string, 0, len(rawValues))
	for _, raw := range rawValues {
		if ownCookie(raw) {
			continue
		}
		c, err := http.ParseSetCookie(raw)
		if err != nil || c.Name == "" {
			continue
		}
		// Never allow an app to set cookies for a parent domain or another server.
		c.Domain = ""
		if strings.HasPrefix(c.Name, sealedPrefix) || strings.HasPrefix(splitPrefixBase(c.Name), sealedPrefix) {
			// Apps cannot forge gateway sealed or marker cookies directly.
			continue
		}

		listedSealed := matchesCookiePattern(policy.SealedCookies, c.Name)
		listedReadable := matchesCookiePattern(policy.ReadableCookies, c.Name)
		if c.HttpOnly && !listedReadable && learn != nil {
			learn(c.Name)
		}
		shouldSeal := sealer != nil && accountID != "" && !listedReadable &&
			(c.HttpOnly || listedSealed || (isLearned != nil && isLearned(c.Name)))
		if !shouldSeal {
			out = append(out, c.String())
			continue
		}

		origName := c.Name
		c.Name = sealedCookieName(app, origName)
		c.HttpOnly = true
		if isCookieDeletion(c, now) {
			c.Value = ""
		} else {
			sealedVal, err := sealer.seal(cookieAAD(app, accountID, origName), c.Value)
			if err != nil {
				slog.Error("sealing app cookie failed", "app", app, "cookie", origName, "error", err)
				continue
			}
			c.Value = sealedVal
		}
		rendered := c.String()
		if len(rendered) > maxCookieBytes {
			slog.Error("sealed cookie exceeds 4096-byte browser limit", "app", app, "cookie", origName, "bytes", len(rendered))
			continue
		}
		out = append(out, rendered)
	}
	if len(out) > 0 {
		h["Set-Cookie"] = out
	} else {
		h.Del("Set-Cookie")
	}
}

func splitPrefixBase(name string) string {
	_, base := splitBrowserPrefix(name)
	return base
}

// unsealRequestCookies rewrites incoming Cookie headers before they reach the
// app: drops acasa's own session cookies, drops other apps' sealed cookies and
// gateway marker cookies, opens valid seals for (app, accountID), and drops
// plain cookies whose names are sealed for this app.
func unsealRequestCookies(app, accountID string, policy AppPolicy, isLearned func(string) bool, h http.Header, sealer *Sealer) {
	lines := h.Values("Cookie")
	if len(lines) == 0 {
		return
	}
	var kept []string
	for _, line := range lines {
		for part := range strings.SplitSeq(line, ";") {
			part = strings.TrimSpace(part)
			if part == "" || ownCookie(part) {
				continue
			}
			name, val, found := strings.Cut(part, "=")
			if !found {
				continue
			}
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			if origName, isThisApp, isAnySealed := parseSealedCookieName(app, name); isAnySealed {
				if !isThisApp || sealer == nil || accountID == "" {
					continue
				}
				plain, ok := sealer.open(cookieAAD(app, accountID, origName), strings.TrimSpace(val))
				if !ok {
					continue
				}
				kept = append(kept, origName+"="+plain)
				continue
			}
			// Drop plain (script-injected) cookies that collide with sealed names.
			if sealer != nil && accountID != "" && !matchesCookiePattern(policy.ReadableCookies, name) {
				if matchesCookiePattern(policy.SealedCookies, name) || (isLearned != nil && isLearned(name)) {
					continue
				}
			}
			kept = append(kept, part)
		}
	}
	h.Del("Cookie")
	if len(kept) > 0 {
		h.Set("Cookie", strings.Join(kept, "; "))
	}
}
