// Package selfupdate is acasad's part of updating acasa: it finds a new version,
// asks for the proof of an admin, and downloads. acasa-hostd believes none of
// it and checks everything again. docs/architecture/self-update.md explains it.
package selfupdate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"path/filepath"
	"sync"
	"time"

	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/jobs"
	"github.com/acasaorg/acasa/internal/live"
	"github.com/acasaorg/acasa/internal/release"
	"github.com/acasaorg/acasa/internal/selfupdate/store"
)

// Looks says whether this server looks for new versions.
type Looks string

// The ways of looking.
const (
	Daily    Looks = "daily"
	OnlyNow  Looks = "only_now"  // when an admin asks
	NotYet   Looks = "not_yet"   // this version knows no place to look
	OwnBuild Looks = "own_build" // somebody built it, so it belongs to no channel
)

// Problem says why looking didn't work.
type Problem string

// The problems.
const (
	NoProblem   Problem = ""
	Unreachable Problem = "unreachable"
	Untrusted   Problem = "untrusted" // it has a mistake
	Ended       Problem = "ended"     // GitHub hasn't answered for so long that a fix may be missing
	Clock       Problem = "clock"     // the clock of this server is behind
)

// overdue is how long looking may fail before the home page says so.
const overdue = 7 * 24 * time.Hour

// lookTime is longer than acasa-hostd waits for a new look.
const lookTime = time.Minute

// Status is everything that an admin can see about updates.
type Status struct {
	Installed string
	Looks     Looks
	Now       time.Time // a wrong clock makes a good list look too old
	LookedAt  time.Time // zero before the first time
	WorkedAt  time.Time // the same, for the last time that it worked
	Problem   Problem
	Overdue   bool // it hasn't worked for so long that somebody should know
	Withdrawn bool // nobody should use the installed version any more
	Offer     *Offer
	Result    *Result   // of the last update, until an admin has seen it
	Job       *jobs.Job // the download that runs, or that failed a short while ago
}

// Offer is a version that this server can get now.
type Offer struct {
	Version string
	Date    time.Time
	Size    int64
	// Security says that the installed version has a known hole.
	Security bool
	News     map[string]string // plain text by language, never HTML
	Missing  int64             // bytes of free space that it still needs
	WentBack bool              // this server had it already, and it didn't work
}

// Options is what the service needs.
type Options struct {
	DB        *database.DB
	Hub       *live.Hub
	Host      hostdv1.HostServiceClient
	Accounts  *accounts.Service
	Source    channel.Source
	Installed string // the version that is running
	Folder    string // of acasa.db, to know how much space is free
}

// Service finds and starts updates.
type Service struct {
	Options
	read    *store.Queries
	jobs    *jobs.Service
	channel string // "" for a build without one
	space   func() (free, needed int64, err error)
	now     func() time.Time

	looking sync.Mutex
	changed chan struct{} // wakes Run after a change of the settings
	history history

	mu      sync.Mutex
	stop    func() // ends the job that runs, or nil
	stopped bool   // the admin has stopped it
}

// New returns a service that can look. It starts nothing before UseJobs.
func New(o Options) *Service {
	return &Service{
		Options: o, read: store.New(o.DB.Read()), channel: channel.Of(o.Installed),
		space: release.Paths{Core: filepath.Clean(o.Folder)}.Space, now: time.Now, changed: make(chan struct{}, 1),
	}
}

func (s *Service) write(ctx context.Context, fn func(*store.Queries) error) error {
	return s.DB.Write(ctx, func(tx *sql.Tx) error { return fn(store.New(tx)) })
}

func (s *Service) looks(row store.Update) Looks {
	switch {
	case s.channel == "":
		return OwnBuild
	case !s.Source.Known():
		return NotYet
	case row.Look == 0:
		return OnlyNow
	}
	return Daily
}

// list returns the last good list, or nil. It can have ended since.
func (s *Service) list(row store.Update) *channel.List {
	if len(row.List) == 0 || !s.Source.Known() {
		return nil
	}
	l, err := channel.Read(row.List, s.channel)
	if err != nil { // for example because the channel is another one now
		slog.Info("the last list of releases doesn't count any more", "reason", err)
		return nil
	}
	return l
}

func problemOf(err error) Problem {
	switch {
	case err == nil, errors.Is(err, channel.ErrOld): // GitHub's cache is some minutes behind
		return NoProblem
	case errors.Is(err, channel.ErrClock):
		return Clock
	case errors.Is(err, channel.ErrWrong):
		return Untrusted
	}
	return Unreachable // also a page that a Wi-Fi shows instead
}

func timeOf(milliseconds int64) time.Time {
	if milliseconds == 0 {
		return time.Time{}
	}
	return time.UnixMilli(milliseconds)
}

// Status says what is known. It asks nobody on the internet.
func (s *Service) Status(ctx context.Context) (Status, error) {
	row, err := s.read.GetUpdates(ctx)
	if err != nil {
		return Status{}, err
	}
	now := s.now()
	out := Status{Installed: s.Installed, Looks: s.looks(row), Now: now}
	went, err := s.history.read(ctx, s.Host)
	if err != nil { // acasad also works, and says so, without acasa-hostd
		slog.Warn("acasa-hostd doesn't say how the last update ended", "error", err)
	}
	if went.last != nil && went.last.Number > row.SeenResult {
		out.Result = went.last
	}
	if out.Job, err = s.job(ctx); err != nil {
		return Status{}, err
	}
	out.LookedAt, out.WorkedAt, out.Problem = timeOf(row.LookedAt), timeOf(row.WorkedAt), Problem(row.Problem)
	silent := now.Sub(timeOf(max(row.Since, row.WorkedAt))) > overdue
	if silent && out.Problem == Unreachable {
		out.Problem = Ended
	}
	if l := s.list(row); l != nil {
		if err := l.Current(now); err != nil {
			out.Problem = problemOf(err)
		}
		out.Withdrawn = l.IsWithdrawn(s.Installed)
		if r := s.next(row, l, now); r != nil && out.Problem != Ended { // acasa-hostd would refuse it
			out.Offer = s.offer(l, r)
			out.Offer.WentBack = went.failed[r.Version]
		}
	}
	out.Overdue = out.Looks == Daily && out.Problem != NoProblem && silent
	return out, nil
}

// next returns what this server may get now. Whoever has asked doesn't wait for
// their turn, and what they found stays there.
func (s *Service) next(row store.Update, l *channel.List, now time.Time) *channel.Release {
	if l.Current(now) != nil {
		return nil
	}
	place := channel.Place(row.ServerID)
	return l.Next(s.Installed, channel.Processor, func(version string) int {
		if version == row.AskedVersion {
			return channel.AtOnce(version)
		}
		return place(version)
	})
}

func (s *Service) offer(l *channel.List, r *channel.Release) *Offer {
	o := &Offer{Version: r.Version, Date: r.Date, Size: r.Archives[channel.Processor].Size, Security: l.IsInsecure(s.Installed), News: r.News}
	free, needed, err := s.space()
	if err != nil {
		slog.Error("can't read how much space is free", "error", err) // acasa-hostd and "acasa update" look too
	} else {
		o.Missing = max(0, needed+o.Size-free)
	}
	return o
}

// Look asks GitHub now, through acasa-hostd. Its problem is a part of the status, not an error.
// With asked, somebody wants to know, and doesn't wait for the turn of this server.
func (s *Service) Look(ctx context.Context, asked bool) (Status, error) {
	s.looking.Lock()
	defer s.looking.Unlock()
	row, err := s.read.GetUpdates(ctx)
	if err != nil {
		return Status{}, err
	}
	if looks := s.looks(row); looks == NotYet || looks == OwnBuild {
		return s.Status(ctx)
	}
	l := s.list(row)
	var seen uint64
	if l != nil {
		seen = l.Number
	}
	file, problem := s.load(ctx)
	if ctx.Err() != nil {
		return Status{}, ctx.Err() // nobody knows whether it would have worked
	}
	now := s.now()
	save := store.SaveLookParams{List: row.List, LookedAt: now.UnixMilli(), WorkedAt: row.WorkedAt, AskedVersion: row.AskedVersion}
	if problem == nil {
		var newer *channel.List
		if newer, problem = channel.Open(file, s.channel, seen, now); problem == nil {
			l, save.List = newer, file
		}
		if problemOf(problem) == NoProblem {
			save.WorkedAt = now.UnixMilli()
		}
	}
	if problemOf(problem) != Unreachable {
		s.show(ctx)
	}
	if problem != nil {
		slog.Warn("looking for a new version didn't work", "error", problem)
	}
	save.Problem = string(problemOf(problem))
	if asked && l != nil {
		if r := l.Next(s.Installed, channel.Processor, channel.AtOnce); r != nil {
			save.AskedVersion = r.Version
		}
	}
	if err := s.write(ctx, func(q *store.Queries) error { return q.SaveLook(ctx, save) }); err != nil {
		return Status{}, err
	}
	s.wake()
	return s.tell(ctx)
}

// load returns the newest list. acasa-hostd has it, and never asks acasad for one.
func (s *Service) load(ctx context.Context) ([]byte, error) {
	ctx, stop := context.WithTimeout(ctx, lookTime)
	defer stop()
	res, err := s.Host.GetLists(ctx, &hostdv1.GetListsRequest{Look: true})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", channel.ErrUnreachable, err)
	}
	if !res.GetVersions().GetNewest() {
		return nil, channel.ErrUnreachable
	}
	return res.GetVersions().GetText(), nil
}

// show lets acasa-hostd read the list, without asking for a version. So it knows
// the newest numbers and what is withdrawn. A wrong one goes into its audit log.
func (s *Service) show(ctx context.Context) {
	ctx, stop := context.WithTimeout(ctx, hostTime)
	defer stop()
	_, err := s.Host.MakePlan(ctx, planFor(""))
	if reason := accounts.HostReason(err); reason != "NOT_OFFERED" {
		slog.Warn("acasa-hostd doesn't accept the list of releases", "reason", reason, "error", err)
	}
}

// tell shows every open page of an admin the new status.
func (s *Service) tell(ctx context.Context) (Status, error) {
	status, err := s.Status(ctx)
	if err == nil {
		s.Hub.Publish(live.Event{Key: "updates", Data: status})
	}
	return status, err
}

// LookDaily switches looking once a day on or off.
func (s *Service) LookDaily(ctx context.Context, on bool) (Status, error) {
	var look int64
	if on {
		look = 1
	}
	if err := s.write(ctx, func(q *store.Queries) error { return q.SetLook(ctx, look) }); err != nil {
		return Status{}, err
	}
	s.wake()
	return s.tell(ctx)
}

func (s *Service) wake() {
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

// Run looks once a day at a random time, until ctx ends. So the servers don't
// all ask at once, and nobody can tell one from the time at which it asks.
func (s *Service) Run(ctx context.Context) {
	for {
		row, err := s.read.GetUpdates(ctx)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("acasa can't look for new versions", "error", err)
			}
			return
		}
		var when <-chan time.Time
		if s.looks(row) == Daily {
			when = time.After(untilNext(timeOf(row.LookedAt), s.now(), rand.Float64())) //nolint:gosec // nobody has to guess it
		}
		select {
		case <-ctx.Done():
			return
		case <-s.changed: // the time of the last look, or the choice
		case <-when:
			if _, err := s.Look(ctx, false); err != nil && ctx.Err() == nil {
				slog.Error("looking for a new version can't be saved", "error", err)
				select { // or a full disk would make it ask all the time
				case <-ctx.Done():
				case <-time.After(time.Hour):
				}
			}
		}
	}
}

// untilNext is about a day after the last time, or soon when that was missed.
// Never at once: after an update, the new version is still on trial.
func untilNext(last, now time.Time, random float64) time.Duration {
	const soonest, soon = 2 * time.Minute, time.Hour
	next := last.Add(18*time.Hour + time.Duration(random*float64(12*time.Hour)))
	if last.After(now) || next.Before(now.Add(soonest)) { // also when the clock was wrong
		return soonest + time.Duration(random*float64(soon-soonest))
	}
	return next.Sub(now)
}
