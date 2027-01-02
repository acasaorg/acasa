package channel_test

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/channel/testlist"
)

var (
	now     = time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)
	archive = channel.Archive{Size: 1000, SHA256: strings.Repeat("ab", 32)}
)

func version(name string) channel.Release {
	return channel.Release{
		Version: name, Date: now, Archives: map[string]channel.Archive{"amd64": archive}, News: map[string]string{"en": "New."},
	}
}

func list(number uint64, releases ...channel.Release) channel.List {
	return channel.List{Number: number, Channel: "stable", Made: now.Add(-time.Hour), Releases: releases}
}

func TestAGoodFile(t *testing.T) {
	l, err := channel.Open(testlist.File(list(7, version("v1.2.0"))), "stable", 7, now) // the same again
	if err != nil || l.Number != 7 {
		t.Fatal(l, err)
	}
	if r := l.Next("v1.1.0", "amd64", channel.AtOnce); r == nil || r.Version != "v1.2.0" || r.Archives["amd64"] != archive {
		t.Errorf("it offers %v", r)
	}
}

func TestEveryWrongFile(t *testing.T) {
	good := testlist.File(list(7, version("v1.2.0")))
	with := func(change func(*channel.List)) []byte {
		l := list(7, version("v1.2.0"))
		change(&l)
		return testlist.File(l)
	}
	archives := func(size int64, sum string) []byte {
		return with(func(l *channel.List) {
			l.Releases[0].Archives = map[string]channel.Archive{"amd64": {Size: size, SHA256: sum}}
		})
	}
	for name, c := range map[string]struct {
		file []byte
		want error
	}{
		"empty":                     {nil, channel.ErrUnreadable},
		"a page of a hotel":         {[]byte("<html>Sign in</html>"), channel.ErrUnreadable},
		"other JSON":                {[]byte(`{"error":"not found"}`), channel.ErrUnreadable},
		"half of it":                {good[:len(good)/2], channel.ErrUnreadable},
		"too large":                 {append(bytes.Clone(good), bytes.Repeat([]byte(" "), channel.MaxFile)...), channel.ErrUnreadable},
		"a field twice":             {bytes.Replace(good, []byte(`{"number"`), []byte(`{"number":9,"number"`), 1), channel.ErrUnreadable},
		"another channel":           {with(func(l *channel.List) { l.Channel = "beta" }), channel.ErrWrong},
		"a beta in stable":          {with(func(l *channel.List) { l.Releases[0].Version = "v1.2.0-beta.1" }), channel.ErrWrong},
		"a version like a path":     {with(func(l *channel.List) { l.Releases[0].Version = "v1.2.0/../x" }), channel.ErrWrong},
		"a checksum that is none":   {archives(1, "x"), channel.ErrWrong},
		"an endless archive":        {archives(1<<40, archive.SHA256), channel.ErrWrong},
		"a version twice":           {with(func(l *channel.List) { l.Releases = append(l.Releases, l.Releases[0]) }), channel.ErrWrong},
		"nothing about what is new": {with(func(l *channel.List) { l.Releases[0].News = nil }), channel.ErrWrong},
		"an older list":             {with(func(l *channel.List) { l.Number = 6 }), channel.ErrOld},
		"from the future":           {with(func(l *channel.List) { l.Made = now.Add(48 * time.Hour) }), channel.ErrClock},
	} {
		if l, err := channel.Open(c.file, "stable", 7, now); !errors.Is(err, c.want) || l != nil {
			t.Errorf("%s: got %v, want %v", name, err, c.want)
		}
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

func TestSeen(t *testing.T) {
	path := t.TempDir() + "/releases.json"
	if s, err := channel.LoadSeen(path, "beta"); err != nil || s != 0 {
		t.Errorf("without a file: %v, %v", s, err)
	}
	const want = 1<<64 - 1
	if err := channel.SaveSeen(path, "beta", want); err != nil {
		t.Fatal(err)
	}
	if s, err := channel.LoadSeen(path, "beta"); err != nil || s != want {
		t.Errorf("got %v, %v", s, err)
	}
	// Each channel counts for itself, or a server that leaves a beta would wait for long.
	if s, err := channel.LoadSeen(path, "stable"); err != nil || s != 0 {
		t.Errorf("another channel: %v, %v", s, err)
	}
	if err := channel.SaveSeen(path, "stable", 1); err != nil {
		t.Fatal(err)
	}
	if s, err := channel.LoadSeen(path, "beta"); err != nil || s != want {
		t.Errorf("another channel changed it: %v, %v", s, err)
	}
	// Forgetting it would let somebody show an old list again.
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := channel.LoadSeen(path, "beta"); err == nil {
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
