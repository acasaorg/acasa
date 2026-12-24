package selfupdate

import (
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/channel/testsign"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/live"
)

const installed = "v1.0.0"

// server is an acasad, and a website that it can ask.
type server struct {
	*Service
	t     *testing.T
	file  []byte // nil when the website is down
	asked int
	clock time.Time
}

func start(t *testing.T) *server {
	t.Helper()
	d, err := database.Open(t.Context(), filepath.Join(t.TempDir(), "acasa.db"), db.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	s := &server{t: t, clock: time.Now().Truncate(time.Millisecond)}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.asked++
		if s.file == nil || r.URL.Path != "/stable/release.json" {
			w.WriteHeader(500)
			return
		}
		_, _ = w.Write(s.file)
	}))
	t.Cleanup(site.Close)
	source := channel.Source{Site: site.URL, Key: testsign.Offline().Public().(ed25519.PublicKey)}
	s.Service = New(d, &live.Hub{}, source, installed, t.TempDir())
	s.now = func() time.Time { return s.clock }
	s.space = func() (int64, int64, error) { return 1000, 500, nil }
	return s
}

func version(name string, share int) channel.Release {
	return channel.Release{
		Version: name, Share: share, News: map[string]string{"en": "New."},
		Archives: map[string]channel.Archive{channel.Processor: {Size: 700, SHA256: strings.Repeat("ab", 32)}},
	}
}

func (s *server) publish(number uint64, change func(*channel.List), releases ...channel.Release) {
	l := channel.List{Number: number, Channel: "stable", Made: s.clock, Ends: s.clock.Add(30 * 24 * time.Hour), Releases: releases}
	if change != nil {
		change(&l)
	}
	s.file = testsign.File(1, l)
}

func (s *server) look(asked bool) Status {
	s.t.Helper()
	status, err := s.Look(s.t.Context(), asked)
	if err != nil {
		s.t.Fatal(err)
	}
	return status
}

func (s *server) wants(status Status, problem Problem, offer string) {
	s.t.Helper()
	got := ""
	if status.Offer != nil {
		got = status.Offer.Version
	}
	if status.Problem != problem || got != offer {
		s.t.Errorf("got the problem %q and the offer %q, want %q and %q", status.Problem, got, problem, offer)
	}
}

func TestLook(t *testing.T) {
	s := start(t)
	status, err := s.Status(t.Context())
	if err != nil || status.Looks != Daily || !status.LookedAt.IsZero() || status.Overdue {
		t.Fatalf("before the first time: %+v, %v", status, err)
	}
	s.wants(status, NoProblem, "")

	s.publish(5, nil, version("v1.1.0", 0))
	status = s.look(false)
	s.wants(status, NoProblem, "v1.1.0")
	if status.Offer.Missing != 200 || status.Offer.Security || !status.WorkedAt.Equal(status.LookedAt) {
		t.Errorf("got %+v", status)
	}

	// Whatever goes wrong, what was known stays.
	s.file = nil
	s.wants(s.look(false), Unreachable, "v1.1.0")
	s.file = []byte("<html>Sign in to this Wi-Fi</html>")
	s.wants(s.look(false), Unreachable, "v1.1.0")
	s.publish(4, nil)
	s.wants(s.look(false), Untrusted, "v1.1.0")
	s.publish(6, func(l *channel.List) { l.Channel = "beta" })
	s.wants(s.look(false), Untrusted, "v1.1.0")

	s.publish(7, func(l *channel.List) { l.SecureFrom, l.Withdrawn = "v1.1.0", []string{installed} }, version("v1.1.0", 1))
	status = s.look(false)
	s.wants(status, NoProblem, "v1.1.0") // although it isn't the turn of most servers
	if !status.Withdrawn || !status.Offer.Security {
		t.Errorf("got %+v", status)
	}
}

func TestSilenceIsNoticed(t *testing.T) {
	s := start(t)
	s.publish(1, nil, version("v1.1.0", 0))
	s.look(false)
	s.file = nil
	for days, want := range []bool{false, false, false, false, false, false, false, false, true} {
		if status := s.look(false); status.Overdue != want {
			t.Errorf("after %d days: %v", days, status.Overdue)
		}
		s.clock = s.clock.Add(24 * time.Hour)
	}
	// Nobody has to look for this one.
	s.clock = s.clock.Add(30 * 24 * time.Hour)
	status, err := s.Status(t.Context())
	if err != nil || !status.Overdue {
		t.Errorf("got %+v, %v", status, err)
	}
	s.wants(status, Ended, "")
	s.clock = s.clock.Add(-60 * 24 * time.Hour)
	if status, err = s.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.wants(status, Clock, "")
	if status, err = s.LookDaily(t.Context(), false); err != nil || status.Overdue || status.Looks != OnlyNow {
		t.Errorf("switched off: %+v, %v", status, err)
	}
}

func TestWaitingForTheTurn(t *testing.T) {
	s := start(t)
	row, err := s.read.GetUpdates(t.Context())
	if err != nil || len(row.ServerID) != 32 {
		t.Fatal(row, err)
	}
	place := channel.Place(row.ServerID)("v1.1.0")
	s.publish(1, nil, version("v1.1.0", max(1, place))) // just not yet
	if place > 0 {
		s.wants(s.look(false), NoProblem, "")
	}
	s.wants(s.look(true), NoProblem, "v1.1.0")
	s.publish(2, nil, version("v1.1.0", max(1, place)))
	s.wants(s.look(false), NoProblem, "v1.1.0") // it doesn't disappear again
}

func TestBuildsThatDoNotLook(t *testing.T) {
	s := start(t)
	s.channel = ""
	if got := s.look(true); got.Looks != OwnBuild {
		t.Errorf("an own build: %+v", got)
	}
	s.source.Key = nil
	if got := s.look(true); got.Looks != NotYet || s.asked != 0 {
		t.Errorf("without a key: %+v, and it asked %d times", got, s.asked)
	}
}

func TestOnceADay(t *testing.T) {
	now := time.Now()
	for _, random := range []float64{0, 0.5, 0.999} {
		if got := untilNext(now.Add(-time.Hour), now, random); got < 17*time.Hour || got > 29*time.Hour {
			t.Errorf("after a look: %v", got)
		}
		for name, last := range map[string]time.Time{"never": {}, "long ago": now.Add(-90 * 24 * time.Hour), "in the future": now.Add(time.Hour)} {
			if got := untilNext(last, now, random); got < 2*time.Minute || got > time.Hour {
				t.Errorf("%s: %v", name, got)
			}
		}
	}
}
