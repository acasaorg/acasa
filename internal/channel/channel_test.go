package channel_test

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/channel/testsign"
)

var (
	now     = time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)
	offline = testsign.Offline().Public().(ed25519.PublicKey)
	archive = channel.Archive{Size: 1000, SHA256: strings.Repeat("ab", 32)}
)

func version(name string) channel.Release {
	return channel.Release{
		Version: name, Date: now, Archives: map[string]channel.Archive{"amd64": archive}, News: map[string]string{"en": "New."},
	}
}

func list(number uint64, releases ...channel.Release) channel.List {
	return channel.List{Number: number, Channel: "stable", Made: now.Add(-time.Hour), Ends: now.Add(30 * 24 * time.Hour), Releases: releases}
}

func open(file []byte, seen channel.Seen) (*channel.List, error) {
	return channel.Open(file, offline, "stable", seen, now)
}

func TestAGoodFile(t *testing.T) {
	l, err := open(testsign.File(2, list(7, version("v1.2.0"))), channel.Seen{Key: 2, List: 7}) // the same again
	if err != nil {
		t.Fatal(err)
	}
	if l.Seen() != (channel.Seen{Key: 2, List: 7}) {
		t.Errorf("the numbers are %v", l.Seen())
	}
	if r := l.Next("v1.1.0", "amd64", channel.AtOnce); r == nil || r.Version != "v1.2.0" || r.Archives["amd64"] != archive {
		t.Errorf("it offers %v", r)
	}
}

func TestEveryWrongFile(t *testing.T) {
	good := list(7, version("v1.2.0"))
	with := func(change func(*channel.List)) []byte {
		l := good
		l.Releases = []channel.Release{version("v1.2.0")}
		change(&l)
		return testsign.File(1, l)
	}
	key := func(change func(*channel.Key)) []byte {
		k := testsign.KeyFor(1, now)
		change(&k)
		return testsign.Join(testsign.Sign(channel.KeyPurpose, testsign.Offline(), k), testsign.Sign(channel.ListPurpose, testsign.Release(1), good))
	}
	goodKey := testsign.Sign(channel.KeyPurpose, testsign.Offline(), testsign.KeyFor(1, now))
	goodList := testsign.Sign(channel.ListPurpose, testsign.Release(1), good)
	changed := goodList
	changed.Content = bytes.Replace(changed.Content, []byte("v1.2.0"), []byte("v1.3.0"), 1)

	for name, c := range map[string]struct {
		file []byte
		want error
	}{
		"empty":                          {nil, channel.ErrUnreadable},
		"a page of a hotel":              {[]byte("<html>Sign in</html>"), channel.ErrUnreadable},
		"other JSON":                     {[]byte(`{"error":"not found"}`), channel.ErrUnreadable},
		"too large":                      {append(testsign.File(1, good), bytes.Repeat([]byte(" "), channel.MaxFile)...), channel.ErrUnreadable},
		"a field twice":                  {bytes.Replace(testsign.File(1, good), []byte(`{"key"`), []byte(`{"key":{},"key"`), 1), channel.ErrUnreadable},
		"one byte changed":               {testsign.Join(goodKey, changed), channel.ErrUntrusted},
		"signed by another key":          {testsign.Join(goodKey, testsign.Sign(channel.ListPurpose, testsign.Release(2), good)), channel.ErrUntrusted},
		"the key signed by another key":  {testsign.Join(testsign.Sign(channel.KeyPurpose, testsign.Release(1), testsign.KeyFor(1, now)), goodList), channel.ErrUntrusted},
		"the offline key signed a list":  {testsign.Join(goodKey, testsign.Sign(channel.ListPurpose, testsign.Offline(), good)), channel.ErrUntrusted},
		"a signature for something else": {testsign.Join(goodKey, testsign.Sign(channel.KeyPurpose, testsign.Release(1), good)), channel.ErrUntrusted},
		"no signature":                   {testsign.Join(goodKey, channel.Signed{Content: goodList.Content}), channel.ErrUntrusted},
		"a key for other channels":       {key(func(k *channel.Key) { k.Channels = []string{"edge"} }), channel.ErrUntrusted},
		"a key that ended":               {key(func(k *channel.Key) { k.Ends = now }), channel.ErrEnded},
		"half a key":                     {key(func(k *channel.Key) { k.Key = k.Key[:20] }), channel.ErrUntrusted},
		"another channel":                {with(func(l *channel.List) { l.Channel = "beta" }), channel.ErrUntrusted},
		"a beta in stable":               {with(func(l *channel.List) { l.Releases[0].Version = "v1.2.0-beta.1" }), channel.ErrUntrusted},
		"a version like a path":          {with(func(l *channel.List) { l.Releases[0].Version = "v1.2.0/../x" }), channel.ErrUntrusted},
		"a checksum that is none": {with(func(l *channel.List) {
			l.Releases[0].Archives = map[string]channel.Archive{"amd64": {Size: 1, SHA256: "x"}}
		}), channel.ErrUntrusted},
		"an endless archive": {with(func(l *channel.List) {
			l.Releases[0].Archives = map[string]channel.Archive{"amd64": {Size: 1 << 40, SHA256: archive.SHA256}}
		}), channel.ErrUntrusted},
		"a version twice":           {with(func(l *channel.List) { l.Releases = append(l.Releases, l.Releases[0]) }), channel.ErrUntrusted},
		"nothing about what is new": {with(func(l *channel.List) { l.Releases[0].News = nil }), channel.ErrUntrusted},
		"an older list":             {with(func(l *channel.List) { l.Number = 6 }), channel.ErrOld},
		"past its end":              {with(func(l *channel.List) { l.Ends = now }), channel.ErrEnded},
		"from the future":           {with(func(l *channel.List) { l.Made = now.Add(48 * time.Hour) }), channel.ErrClock},
	} {
		if l, err := open(c.file, channel.Seen{Key: 1, List: 7}); !errors.Is(err, c.want) || l != nil {
			t.Errorf("%s: got %v, want %v", name, err, c.want)
		}
	}
	if _, err := channel.Open(testsign.File(1, good), nil, "stable", channel.Seen{}, now); !errors.Is(err, channel.ErrUntrusted) {
		t.Errorf("without a key to trust: %v", err)
	}
}

// Whoever stole a release key may have signed the highest number there is.
func TestANewKeyTakesAwayAStolenOne(t *testing.T) {
	stolen := channel.Seen{Key: 1, List: 1<<64 - 1}
	l, err := open(testsign.File(2, list(1)), stolen)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := open(testsign.File(1, list(stolen.List)), l.Seen()); !errors.Is(err, channel.ErrOld) {
		t.Errorf("the stolen key: %v", err)
	}
}

func TestNext(t *testing.T) {
	entry := func(name, from string, share int) channel.Release {
		r := version(name)
		r.From, r.Share = from, share
		return r
	}
	l := list(1, entry("v2.1.0", "v2.0.0", 0), entry("v2.0.0", "v1.0.0", 0), entry("v2.2.0", "v2.0.0", 25))
	place := func(n int) func(string) int { return func(string) int { return n } }
	next := func(installed, processor string, place func(string) int) string {
		if r := l.Next(installed, processor, place); r != nil {
			return r.Version
		}
		return ""
	}
	for _, c := range []struct {
		installed, processor string
		place                int
		want                 string
	}{
		{"v1.5.0", "amd64", 0, "v2.0.0"}, // a version in between
		{"v0.9.0", "amd64", 0, ""},
		{"v2.0.0", "amd64", 24, "v2.2.0"},
		{"v2.0.0", "amd64", 25, "v2.1.0"},
		{"v2.0.0", "amd64", -1, "v2.2.0"},
		{"v2.0.0", "arm64", 0, ""},
		{"v2.2.0", "amd64", 0, ""},
		{"v3.0.0", "amd64", 0, ""},
	} {
		if got := next(c.installed, c.processor, place(c.place)); got != c.want {
			t.Errorf("%s on %s at place %d gets %q, want %q", c.installed, c.processor, c.place, got, c.want)
		}
	}
	l.SecureFrom = "v2.1.0"
	if got := next("v2.0.0", "amd64", place(99)); got != "v2.2.0" {
		t.Errorf("a server with a hole waits, and gets %q", got)
	}
	if got := next("v2.1.0", "amd64", place(99)); got != "" {
		t.Errorf("a server without the hole doesn't wait, and gets %q", got)
	}
	l.Withdrawn = []string{"v2.2.0"}
	if got := next("v2.1.0", "amd64", place(0)); got != "" {
		t.Errorf("a withdrawn version is offered: %q", got)
	}
}

// A list that was good stays readable, so that its numbers aren't forgotten.
func TestReadAnOldList(t *testing.T) {
	ended := list(7)
	ended.Ends = now.Add(-time.Hour)
	l, err := channel.Read(testsign.File(2, ended), offline, "stable")
	if err != nil {
		t.Fatal(err)
	}
	if l.Seen() != (channel.Seen{Key: 2, List: 7}) || !errors.Is(l.Current(now), channel.ErrEnded) {
		t.Errorf("%v, %v", l.Seen(), l.Current(now))
	}
}

func TestSeen(t *testing.T) {
	path := t.TempDir() + "/releases.json"
	if s, err := channel.LoadSeen(path); err != nil || s != (channel.Seen{}) {
		t.Errorf("without a file: %v, %v", s, err)
	}
	want := channel.Seen{Key: 3, List: 1<<64 - 1}
	if err := want.Save(path); err != nil {
		t.Fatal(err)
	}
	if s, err := channel.LoadSeen(path); err != nil || s != want {
		t.Errorf("got %v, %v", s, err)
	}
	// Forgetting it would let somebody show an old list again.
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := channel.LoadSeen(path); err == nil {
		t.Error("a damaged file counts as none")
	}
}

func TestChannelOfAVersion(t *testing.T) {
	for version, want := range map[string]string{
		"v1.2.3": "stable", "v1.2.3-beta.1": "beta", "v1.2.3-edge.20270110": "edge",
		"v0.0.0-20261224155142-6de31d1a2b3c": "", "v1.2.3+dirty": "", "devel": "", "v1.2": "", "v1.2.3-betamax": "",
	} {
		if got := channel.Of(version); got != want {
			t.Errorf("%s: %q, want %q", version, got, want)
		}
	}
}

func TestPlaces(t *testing.T) {
	var tenths [10]int
	for i := range 10_000 {
		tenths[channel.Place(strings.Repeat("x", i%100)+string(rune(i)))("v1.2.0")/10]++
	}
	for _, n := range tenths {
		if n < 800 || n > 1200 {
			t.Fatalf("the line isn't fair: %v", tenths)
		}
	}
}

// The test key is no secret, so a server that trusts it trusts everybody.
func TestThisBuildDoesNotTrustTheTestKey(t *testing.T) {
	if key := channel.OfflineKey(); key.Equal(offline) {
		t.Fatal("the test key is in the source code")
	}
}
