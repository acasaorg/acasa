package selfupdate

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/channel/testsign"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/hostd"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/jobs"
	"github.com/acasaorg/acasa/internal/lists"
	"github.com/acasaorg/acasa/internal/live"
	"github.com/acasaorg/acasa/internal/service"
)

const installed = "v1.0.0"

var password, archive = rand.Text(), []byte(strings.Repeat(rand.Text(), 20_000))

// server is an acasad with a real acasa-hostd, and a website that it can ask.
type server struct {
	*Service
	t       *testing.T
	file    []byte // nil when the website is down
	asked   int
	clock   time.Time
	owner   accounts.Session
	root    string
	updates atomic.Int32 // how many have started

	mu      sync.Mutex
	archive []byte
	most    int           // the website sends only so much at once, unless it is 0
	hold    chan struct{} // the website waits for it, unless it is nil
}

func (s *server) ok(err error) {
	s.t.Helper()
	if err != nil {
		s.t.Fatal(err)
	}
}

// website sends the list and the archive.
func (s *server) website(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	content, most, hold := s.archive, s.most, s.hold
	s.mu.Unlock()
	switch {
	case r.URL.Path == "/stable/release.json" && s.file != nil:
		s.asked++
		_, _ = w.Write(s.file)
	case strings.HasPrefix(r.URL.Path, "/v1.1.0/"):
		var from int
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &from); err == nil {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-", from))
			w.WriteHeader(http.StatusPartialContent)
		}
		end := len(content)
		if most > 0 {
			end = min(end, from+most)
		}
		_, _ = w.Write(content[from:end])
		if hold != nil {
			w.(http.Flusher).Flush()
			select {
			case <-hold:
			case <-r.Context().Done():
			}
		}
	default:
		w.WriteHeader(500)
	}
}

func start(t *testing.T) *server {
	t.Helper()
	s := &server{t: t, clock: time.Now().Truncate(time.Millisecond), root: t.TempDir(), archive: archive}
	hostDir := filepath.Join(s.root, "hostd")
	s.ok(errors.Join(os.Mkdir(hostDir, 0o700), os.Mkdir(filepath.Join(s.root, "updater"), 0o700)))
	code, err := hostd.CreateSetupCode(hostDir)
	s.ok(err)
	socket := filepath.Join(s.root, "h.sock")
	ln, err := service.ListenUnix(t.Context(), socket, 0o660)
	s.ok(err)
	srv := grpc.NewServer(hostd.ServerOptions()...)
	offline := testsign.Offline().Public().(ed25519.PublicKey)
	host := hostd.New(hostDir, installed, offline, func(context.Context) error { s.updates.Add(1); return nil })
	site := httptest.NewServer(http.HandlerFunc(s.website))
	t.Cleanup(site.Close)
	source := channel.Source{Site: site.URL, Key: offline}
	folder := t.TempDir()
	host.ConfigureLists(&hostd.Lists{Folder: folder, Load: func(ctx context.Context) error { return lists.Fetch(ctx, source, "stable", folder) }})
	hostdv1.RegisterHostServiceServer(srv, host)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient("unix:"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	s.ok(err)
	t.Cleanup(func() { _ = conn.Close() })

	d, err := database.Open(t.Context(), filepath.Join(s.root, "acasa.db"), db.Migrations())
	s.ok(err)
	t.Cleanup(func() { _ = d.Close() })
	people := accounts.New(d, hostdv1.NewHostServiceClient(conn))
	token, err := people.Claim(t.Context(), code, "Ana", password, "a test")
	s.ok(err)
	s.owner, err = people.Authenticate(t.Context(), token)
	s.ok(err)
	s.Service = New(Options{
		DB: d, Hub: &live.Hub{}, Host: hostdv1.NewHostServiceClient(conn), Accounts: people,
		Source: source, Installed: installed, Folder: s.root,
	})
	s.now = func() time.Time { return s.clock }
	s.space = func() (int64, int64, error) { return 1 << 40, 500, nil }
	s.restart()
	t.Cleanup(func() { s.jobs.Close() })
	return s
}

// restart ends the jobs like a stop of acasad, and lets them go on.
func (s *server) restart() {
	if s.jobs != nil {
		s.jobs.Close()
	}
	s.UseJobs(jobs.New(s.DB, s.Hub, s.Kind()))
	s.jobs.Resume(s.t.Context())
}

var checksum = func() string {
	sum := sha256.Sum256(archive)
	return hex.EncodeToString(sum[:])
}()

func version(name string, share int) channel.Release {
	return channel.Release{
		Version: name, Share: share, News: map[string]string{"en": "New."},
		Archives: map[string]channel.Archive{channel.Processor: {Size: int64(len(archive)), SHA256: checksum}},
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
	if status.Offer.Missing != 0 || status.Offer.Security || !status.WorkedAt.Equal(status.LookedAt) {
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
	s.Source.Key = nil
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
