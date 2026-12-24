// Package channel reads release.json, the signed file that says which versions
// of acasa there are. The offline key signs a release key, and that one signs the
// list. docs/architecture/releases.md has the format and the reasons.
package channel

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/acasaorg/acasa/internal/release"
)

// MaxFile is the most that release.json may have. It has to fit into one request
// to acasa-hostd.
const MaxFile = 48 << 10

// Signed in front of the content, so that no signature counts for anything else.
// Another format gets another file name and another text here.
const (
	KeyPurpose  = "acasa release key 1\n"
	ListPurpose = "acasa release list 1\n"
)

// offlineKey is the public half of the key that is never on a computer with
// internet, in base64. There is none yet, so no server looks for updates. The
// tests put their own here, see testsign.
var offlineKey string

// OfflineKey is what this version trusts, or nil when it trusts nobody yet.
func OfflineKey() ed25519.PublicKey {
	if offlineKey == "" {
		return nil
	}
	key, err := base64.StdEncoding.DecodeString(offlineKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		panic("channel: the offline key of this build is damaged")
	}
	return key
}

// Why a file doesn't count.
var (
	// ErrUnreadable is also what a Wi-Fi that wants a sign-in first sends instead.
	ErrUnreadable = errors.New("this is no list of releases")
	ErrUntrusted  = errors.New("the list of releases isn't signed by acasa")
	ErrOld        = errors.New("this server knows a newer list of releases already")
	ErrEnded      = errors.New("the list of releases has ended")
	// ErrClock means that the list is from the future.
	ErrClock = errors.New("the clock of this server is behind")
)

// File is release.json.
type File struct {
	Key  Signed `json:"key"`  // a Key, signed by the offline key
	List Signed `json:"list"` // a List, signed by that Key
}

// Signed holds the exact bytes that were signed.
type Signed struct {
	Content   []byte `json:"content"`
	Signature []byte `json:"signature"`
}

// Key lets another key sign lists for a while.
type Key struct {
	// Number grows with every new key. A server that has seen a higher one refuses
	// all others, so a new key is also what takes away a stolen one.
	Number   uint64            `json:"number"`
	Key      ed25519.PublicKey `json:"key"`
	Channels []string          `json:"channels"`
	Ends     time.Time         `json:"ends"`
}

// List is everything that a server can learn. Newer lists may have more fields.
type List struct {
	Number  uint64    `json:"number"` // grows with every list of the same key
	Channel string    `json:"channel"`
	Made    time.Time `json:"made"`
	Ends    time.Time `json:"ends"` // a server then knows that somebody hides the next one
	// SecureFrom is the oldest version without a known hole.
	SecureFrom string    `json:"secure_from,omitempty"`
	Withdrawn  []string  `json:"withdrawn,omitempty"`
	Releases   []Release `json:"releases"`

	key     uint64    // the number of the key
	keyEnds time.Time // when it stops counting
}

// Release is one version that a server can get.
type Release struct {
	Version string `json:"version"`
	// From is the oldest version that can update to this one directly.
	From string    `json:"from,omitempty"`
	Date time.Time `json:"date"`
	// Share is how many servers of a hundred may know about it already. 0 is all.
	Share    int                `json:"share,omitempty"`
	Archives map[string]Archive `json:"archives"` // by processor, such as amd64
	News     map[string]string  `json:"news"`     // plain text by language. English is always there
}

// Archive is what a server downloads.
type Archive struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Seen is the newest list that a server knows. Each key counts its lists from
// the beginning. Otherwise a thief could use up the highest number for ever.
type Seen struct {
	Key  uint64 `json:"key"`
	List uint64 `json:"list"`
}

// Newer says whether s is newer than other.
func (s Seen) Newer(other Seen) bool {
	return s.Key > other.Key || s.Key == other.Key && s.List > other.List
}

// Of returns the channel that a version belongs to, or "" for one that somebody
// built themselves. So nobody has to choose, and a server never changes to a
// channel with less tested versions.
func Of(version string) string {
	if !semver.IsValid(version) || semver.Canonical(version) != version {
		return ""
	}
	switch kind, _, _ := strings.Cut(strings.TrimPrefix(semver.Prerelease(version), "-"), "."); kind {
	case "":
		return "stable"
	case "beta", "edge":
		return kind
	}
	return ""
}

// Open checks a file for a channel, and returns its list.
func Open(file []byte, offline ed25519.PublicKey, channel string, seen Seen, now time.Time) (*List, error) {
	l, err := Read(file, offline, channel)
	if err != nil {
		return nil, err
	}
	if seen.Newer(l.Seen()) {
		return nil, ErrOld
	}
	if err := l.Current(now); err != nil {
		return nil, err
	}
	return l, nil
}

// Read checks the signatures and the content, but not whether the list still
// counts. It is for a file that Open has accepted before.
func Read(file []byte, offline ed25519.PublicKey, channel string) (*List, error) {
	if len(file) > MaxFile {
		return nil, fmt.Errorf("%w: it is too large", ErrUnreadable)
	}
	var f File
	if err := json.Unmarshal(file, &f); err != nil || len(f.Key.Content) == 0 || len(f.List.Content) == 0 {
		return nil, ErrUnreadable
	}
	if len(offline) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%w: this version trusts no key", ErrUntrusted)
	}
	var key Key
	if err := f.Key.open(KeyPurpose, offline, &key); err != nil {
		return nil, err
	}
	if len(key.Key) != ed25519.PublicKeySize || !slices.Contains(key.Channels, channel) {
		return nil, fmt.Errorf("%w: its key isn't for the channel %q", ErrUntrusted, channel)
	}
	var l List
	if err := f.List.open(ListPurpose, key.Key, &l); err != nil {
		return nil, err
	}
	l.key, l.keyEnds = key.Number, key.Ends
	if err := l.check(channel); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUntrusted, err)
	}
	return &l, nil
}

// Current says whether the list counts at this time.
func (l *List) Current(now time.Time) error {
	switch {
	case now.Before(l.Made.Add(-24 * time.Hour)): // a clock may be a little wrong
		return ErrClock
	case !now.Before(l.Ends) || !now.Before(l.keyEnds):
		return ErrEnded
	}
	return nil
}

func (s Signed) open(purpose string, by ed25519.PublicKey, into any) error {
	if !ed25519.Verify(by, append([]byte(purpose), s.Content...), s.Signature) {
		return ErrUntrusted
	}
	if err := json.Unmarshal(s.Content, into); err != nil {
		return fmt.Errorf("%w: %w", ErrUntrusted, err)
	}
	return nil
}

var checksum = regexp.MustCompile(`^[0-9a-f]{64}$`)

// check finds mistakes of whoever made the list, before they reach anything else.
func (l *List) check(channel string) error {
	if l.Channel != channel {
		return fmt.Errorf("it is for the channel %q", l.Channel)
	}
	if l.SecureFrom != "" && Of(l.SecureFrom) == "" {
		return fmt.Errorf("%q is no version", l.SecureFrom)
	}
	known := map[string]bool{}
	for _, r := range l.Releases {
		if known[r.Version] {
			return fmt.Errorf("%s is there twice", r.Version)
		}
		known[r.Version] = true
		// The stable version that ends a beta is for its servers, too.
		if of := Of(r.Version); of != channel && (of != "stable" || channel != "beta") {
			return fmt.Errorf("%q doesn't belong to the channel %q", r.Version, channel)
		}
		if r.From != "" && !semver.IsValid(r.From) || r.Share < 0 || r.Share > 100 || r.News["en"] == "" {
			return fmt.Errorf("the entry of %s isn't complete", r.Version)
		}
		for processor, a := range r.Archives {
			if a.Size <= 0 || a.Size > release.MaxSize || !checksum.MatchString(a.SHA256) {
				return fmt.Errorf("the archive of %s for %s has a wrong size or checksum", r.Version, processor)
			}
		}
	}
	return nil
}

// Seen returns the numbers of the list.
func (l *List) Seen() Seen { return Seen{Key: l.key, List: l.Number} }

// IsWithdrawn says whether nobody should use a version any more.
func (l *List) IsWithdrawn(version string) bool { return slices.Contains(l.Withdrawn, version) }

// IsInsecure says whether a version has a known hole.
func (l *List) IsInsecure(version string) bool {
	return l.SecureFrom != "" && semver.Compare(version, l.SecureFrom) < 0
}

// Offers returns a release if an installed version can become it directly, or nil.
func (l *List) Offers(version, installed, processor string) *Release {
	i := slices.IndexFunc(l.Releases, func(r Release) bool { return r.Version == version })
	if i < 0 || l.IsWithdrawn(version) {
		return nil
	}
	r := &l.Releases[i]
	if _, ok := r.Archives[processor]; !ok || semver.Compare(version, installed) <= 0 || r.From != "" && semver.Compare(installed, r.From) < 0 {
		return nil
	}
	return r
}

// Next returns the newest release that an installed version can become, or nil.
// Not everybody gets a new one at once: place is the one from Place, or AtOnce
// for somebody who doesn't want to wait. A server with a known hole, or with a
// withdrawn version, never waits.
func (l *List) Next(installed, processor string, place func(version string) int) *Release {
	mayWait := !l.IsInsecure(installed) && !l.IsWithdrawn(installed)
	var best *Release
	for _, one := range l.Releases {
		r := l.Offers(one.Version, installed, processor)
		if r == nil || mayWait && r.Share != 0 && place(r.Version) >= r.Share {
			continue
		}
		if best == nil || semver.Compare(r.Version, best.Version) > 0 {
			best = r
		}
	}
	return best
}

// AtOnce is the place of somebody who doesn't want to wait.
func AtOnce(string) int { return -1 }

// Place returns where a server stands in the line for a version, from 0 to 99. It
// is another one for each version. Only the server itself knows its ID.
func Place(id string) func(version string) int {
	return func(version string) int {
		sum := sha256.Sum256([]byte(id + "\n" + version))
		return int(binary.BigEndian.Uint64(sum[:]) % 100) //nolint:gosec // less than 100
	}
}

// ArchiveName is how the archive of a version is called.
func ArchiveName(version, processor string) string {
	return "acasa-" + version + "-linux-" + processor + ".tar.gz"
}
