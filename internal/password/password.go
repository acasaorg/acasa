// Package password hashes passwords and checks them. acasad and acasa-hostd
// both use it, so that both accept the same password.
package password

import (
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"runtime/debug"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"golang.org/x/text/unicode/norm"
)

const (
	// MinLength is counted in characters, not bytes: "ș" is one.
	MinLength = 12
	// minDifferent refuses "aaaaaaaaaaaa" and "121212121212".
	minDifferent = 5
	// maxBytes keeps a huge text from being hashed.
	maxBytes = 1024

	// The second recommended setting of RFC 9106.
	passes  = 3
	memory  = 64 * 1024 // KiB
	lanes   = 4
	saltLen = 16
	keyLen  = 32
)

// Errors for a password that can't be used.
var (
	ErrTooShort = fmt.Errorf("a password needs at least %d characters", MinLength)
	ErrTooLong  = fmt.Errorf("a password can have at most %d bytes", maxBytes)
	ErrCommon   = errors.New("this password is easy to guess")
)

var errFormat = errors.New("this is not a password hash that acasa can read")

// SameLetters makes one text of what looks the same. "ă" can be one character or
// two, and old Romanian keyboards write "ş" and "ţ" with a cedilla instead of a
// comma below.
func SameLetters(password string) string {
	return cedillas.Replace(norm.NFC.String(password))
}

var cedillas = strings.NewReplacer("ş", "ș", "ţ", "ț", "Ş", "Ș", "Ţ", "Ț")

// common holds one password on each line, in small letters. They are the ones
// with 12 or more characters from two lists in SecLists: the 100,000 most used
// passwords of the NCSC, and the first 5,000 such ones of xato.net.
// Left out are entries with an @, which may be parts of real addresses, and one
// that our check for leaked secrets takes for a key.
// https://github.com/danielmiessler/SecLists, MIT License, Copyright (c) 2018
// Daniel Miessler
//
//go:embed common.txt
var common string

func isCommon(password string) bool {
	different := map[rune]bool{}
	for _, r := range password {
		different[r] = true
	}
	return len(different) < minDifferent || strings.Contains("\n"+common, "\n"+strings.ToLower(password)+"\n")
}

// Argon2id allocates 64 MB of scratch memory per call. To avoid keeping that
// heap mapped while idle (without thrashing GC/madvise during bursts), we
// return free heap memory to the OS once no Argon2id calls have run for a
// short settle window.
const releaseAfter = 500 * time.Millisecond

var release struct {
	mu     sync.Mutex
	active int
	timer  *time.Timer
}

func deriveKey(password, salt []byte, passes, mem uint32, lanes uint8) []byte {
	release.mu.Lock()
	release.active++
	if release.timer != nil {
		release.timer.Stop()
		release.timer = nil
	}
	release.mu.Unlock()

	defer func() {
		release.mu.Lock()
		release.active--
		if release.active == 0 {
			release.timer = time.AfterFunc(releaseAfter, func() {
				release.mu.Lock()
				idle := release.active == 0
				release.timer = nil
				release.mu.Unlock()
				if idle {
					debug.FreeOSMemory()
				}
			})
		}
		release.mu.Unlock()
	}()

	return argon2.IDKey(password, salt, passes, mem, lanes, keyLen)
}

// Hash returns the text to store for a new password.
func Hash(password string) (string, error) {
	password = SameLetters(password)
	if utf8.RuneCountInString(password) < MinLength {
		return "", ErrTooShort
	}
	if len(password) > maxBytes {
		return "", ErrTooLong
	}
	if isCommon(password) {
		return "", ErrCommon
	}
	salt := make([]byte, saltLen)
	_, _ = rand.Read(salt) // never fails, see its documentation
	key := deriveKey([]byte(password), salt, passes, memory, lanes)
	return formatHash(salt, key), nil
}

// Dummy returns a well-formed hash with a random salt and key so checking an
// unknown account spends the same work as a real one without running Argon2id
// at startup.
func Dummy() string {
	salt := make([]byte, saltLen)
	key := make([]byte, keyLen)
	_, _ = rand.Read(salt)
	_, _ = rand.Read(key)
	return formatHash(salt, key)
}

func formatHash(salt, key []byte) string {
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, memory, passes, lanes, b64.EncodeToString(salt), b64.EncodeToString(key))
}

// Check reports whether the password belongs to the stored text. An error means
// that the text is damaged, not that the password is wrong.
func Check(password, stored string) (bool, error) {
	h, err := parse(stored)
	if err != nil {
		return false, err
	}
	password = SameLetters(password)
	if len(password) > maxBytes {
		return false, nil
	}
	got := deriveKey([]byte(password), h.salt, h.passes, h.memory, h.lanes)
	return subtle.ConstantTimeCompare(got, h.key) == 1, nil
}

// CheckFormat returns an error when a stored text is damaged.
func CheckFormat(stored string) error {
	_, err := parse(stored)
	return err
}

type hash struct {
	passes, memory uint32
	lanes          uint8
	salt, key      []byte
}

func parse(stored string) (hash, error) {
	parts := strings.Split(stored, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return hash{}, errFormat
	}
	var m, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return hash{}, errFormat
	}
	// The limits keep a damaged text from taking all memory, or from panicking.
	if parts[3] != fmt.Sprintf("m=%d,t=%d,p=%d", m, t, p) || m < 8*uint32(p) || m > 256*1024 || t < 1 || t > 100 || p < 1 {
		return hash{}, errFormat
	}
	b64 := base64.RawStdEncoding.Strict()
	salt, err := b64.DecodeString(parts[4])
	if err != nil || len(salt) < 8 {
		return hash{}, errFormat
	}
	want, err := b64.DecodeString(parts[5])
	if err != nil || len(want) != keyLen {
		return hash{}, errFormat
	}
	return hash{passes: t, memory: m, lanes: p, salt: salt, key: want}, nil
}
