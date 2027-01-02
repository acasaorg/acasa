// Package channel reads release.json, the file on our GitHub that says which versions
// of acasa there are. docs/architecture/releases.md has the format and the reasons.
package channel

import (
	"crypto/sha256"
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

// MaxFile is the most that release.json may have.
const MaxFile = 48 << 10

// Why a file doesn't count.
var (
	// ErrUnreadable is also what a Wi-Fi that wants a sign-in first sends instead.
	ErrUnreadable = errors.New("this is no list of releases")
	ErrWrong      = errors.New("the list of releases has a mistake")
	// ErrOld is no attack: GitHub keeps files of a branch for some minutes.
	ErrOld = errors.New("this server knows a newer list of releases already")
	// ErrClock means that the list is from the future.
	ErrClock = errors.New("the clock of this server is behind")
)

// List is everything that a server can learn. Newer lists may have more fields.
type List struct {
	Number  uint64    `json:"number"` // grows with every list
	Channel string    `json:"channel"`
	Made    time.Time `json:"made"`
	// SecureFrom is the oldest version without a known hole.
	SecureFrom string    `json:"secure_from,omitempty"`
	Withdrawn  []string  `json:"withdrawn,omitempty"`
	Releases   []Release `json:"releases"`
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

// Open checks a file for a channel, and returns its list. seen is the highest number
// that this server knows.
func Open(file []byte, channel string, seen uint64, now time.Time) (*List, error) {
	l, err := Read(file, channel)
	if err != nil {
		return nil, err
	}
	if l.Number < seen {
		return nil, ErrOld
	}
	if err := l.Current(now); err != nil {
		return nil, err
	}
	return l, nil
}

// Read checks the content, but not whether it can be true at this time. It is for a
// file that Open has accepted before.
func Read(file []byte, channel string) (*List, error) {
	if len(file) > MaxFile {
		return nil, fmt.Errorf("%w: it is too large", ErrUnreadable)
	}
	var l List
	if err := json.Unmarshal(file, &l); err != nil || l.Number == 0 {
		return nil, ErrUnreadable
	}
	if err := l.check(channel); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrWrong, err)
	}
	return &l, nil
}

// Current says whether the clock of this server can be right.
func (l *List) Current(now time.Time) error {
	if now.Before(l.Made.Add(-24 * time.Hour)) { // it may be a little wrong
		return ErrClock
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
