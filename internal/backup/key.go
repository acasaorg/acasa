package backup

import (
	"crypto/rand"
	"errors"
	"log/slog"
	"strings"
)

// letters leaves out 0, 1, I, L and O, which look like others on paper.
const letters = "ABCDEFGHJKMNPQRSTVWXYZ23456789"

const (
	keyLength = 28 // about 137 bits
	keyGroup  = 4
)

// ErrBadKey means that a text can't be a recovery key.
var ErrBadKey = errors.New("this is not a recovery key. It has 7 groups of 4 letters and digits")

// Key is a recovery key. It hides itself in the log and in errors.
type Key struct{ text string }

// NewKey makes a recovery key.
func NewKey() Key {
	key := make([]byte, 0, keyLength)
	for len(key) < keyLength {
		b := make([]byte, 1)
		_, _ = rand.Read(b) // never fails
		// The bytes above would make the first letters more likely.
		if int(b[0]) < 256/len(letters)*len(letters) {
			key = append(key, letters[int(b[0])%len(letters)])
		}
	}
	return Key{grouped(string(key))}
}

// ParseKey takes a key as somebody types it: small letters, spaces and dashes
// don't matter.
func ParseKey(text string) (Key, error) {
	clean := strings.ToUpper(strings.NewReplacer("-", "", " ", "", "\t", "", "\n", "", "\r", "").Replace(text))
	if len(clean) != keyLength || strings.Trim(clean, letters) != "" {
		return Key{}, ErrBadKey
	}
	return Key{grouped(clean)}, nil
}

func grouped(key string) string {
	var groups []string
	for ; key != ""; key = key[keyGroup:] {
		groups = append(groups, key[:keyGroup])
	}
	return strings.Join(groups, "-")
}

// Reveal returns the key as it is printed, which is also the password for restic.
func (k Key) Reveal() string { return k.text }

const hidden = "(recovery key)"

func (Key) String() string { return hidden }

// GoString hides the key from %#v.
func (Key) GoString() string { return hidden }

// LogValue hides the key from the log.
func (Key) LogValue() slog.Value { return slog.StringValue(hidden) }

// MarshalText hides the key from JSON.
func (Key) MarshalText() ([]byte, error) { return []byte(hidden), nil }
