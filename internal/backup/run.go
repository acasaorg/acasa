package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/acasaorg/acasa/internal/backup/report"
	"github.com/acasaorg/acasa/internal/backup/space"
	"github.com/acasaorg/acasa/internal/release"
)

// ErrNotSetUp means that nobody has chosen a folder yet.
var ErrNotSetUp = errors.New("backups aren't set up. Use: sudo acasa backup setup --folder <folder>")

// saved is Place as it is on the disk, only for root. Key hides itself from JSON.
type saved struct {
	Folder string `json:"folder"`
	ID     string `json:"id"`
	Key    string `json:"key"`
}

func (s *Server) placeFile() string { return filepath.Join(s.own(), "place.json") }

func readPlace(path string) (Place, error) {
	text, err := os.ReadFile(path) //nolint:gosec // our own path
	if err != nil {
		return Place{}, err
	}
	var p saved
	if err := json.Unmarshal(text, &p); err != nil {
		return Place{}, fmt.Errorf("%s is damaged: %w", path, err)
	}
	key, err := ParseKey(p.Key)
	if err != nil || !hash.MatchString(p.ID) {
		return Place{}, fmt.Errorf("%s is damaged", path)
	}
	return Place{Folder: p.Folder, ID: p.ID, Key: key}, nil
}

// Place returns the folder that is set up, or ErrNotSetUp.
func (s *Server) Place() (Place, error) {
	p, err := readPlace(s.placeFile())
	if errors.Is(err, fs.ErrNotExist) {
		return Place{}, ErrNotSetUp
	}
	return p, err
}

// Earlier returns the folders that were set up before. Their backups need their
// own keys, so these are never forgotten.
func (s *Server) Earlier() ([]Place, error) {
	paths, err := filepath.Glob(filepath.Join(s.own(), "place-*.json"))
	if err != nil {
		return nil, err
	}
	now, err := s.Place()
	if err != nil && !errors.Is(err, ErrNotSetUp) {
		return nil, err
	}
	var places []Place
	for _, path := range paths {
		p, err := readPlace(path)
		if err != nil {
			return nil, err
		}
		if p.ID != now.ID {
			places = append(places, p)
		}
	}
	return places, nil
}

// Connect opens a folder that already has backups, and returns it with its ID.
func (s *Server) Connect(ctx context.Context, folder string, key Key) (p Place, err error) {
	p = Place{Folder: folder, Key: key}
	err = s.alone(func() error {
		if err := checkFolder(folder, s.Paths.Home); err != nil {
			return err
		}
		if err := checkContent(ctx, folder); err != nil {
			return err
		}
		p.ID, err = s.repositoryID(ctx, p)
		return err
	})
	return p, err
}

// Usable checks a folder for setup, and says whether it is still empty.
func (s *Server) Usable(folder string) (empty bool, err error) {
	if err := checkFolder(folder, s.Paths.Home); err != nil {
		return false, err
	}
	return isEmpty(folder)
}

// Use makes backups go to this folder from now on.
func (s *Server) Use(p Place) error {
	return s.alone(func() error {
		before, err := s.Place()
		switch {
		case err == nil && before.ID != p.ID:
			if err := release.CopyFile(s.placeFile(), filepath.Join(s.own(), "place-"+before.ID+".json"), 0o600); err != nil {
				return err
			}
		case err != nil && !errors.Is(err, ErrNotSetUp):
			return err // a damaged one may still have a key that somebody needs
		}
		h, err := s.history(p)
		if err != nil {
			return err
		}
		// The report first: without it, nobody would hear that backups fail.
		if err := report.Save(s.Paths.Hostd, report.Report{SetUp: time.Now(), Good: len(h.Good)}); err != nil {
			return err
		}
		text, err := json.Marshal(saved{p.Folder, p.ID, p.Key.Reveal()})
		if err != nil {
			return err
		}
		return release.WriteFile(s.placeFile(), append(text, '\n'), 0o600)
	})
}

// history knows which backups passed their test on this server. restic's own
// list has the others, too.
type history struct {
	Good    []string         `json:"good"`
	Checked time.Time        `json:"checked"`        // when the whole folder was read
	Apps    map[string]int64 `json:"apps,omitempty"` // the size of each app file in the last good one
}

func (s *Server) historyFile(p Place) string {
	return filepath.Join(s.own(), "history-"+p.ID+".json")
}

func (s *Server) history(p Place) (h history, err error) {
	text, err := os.ReadFile(s.historyFile(p))
	if errors.Is(err, fs.ErrNotExist) {
		return h, nil
	}
	if err != nil {
		return h, err
	}
	if err := json.Unmarshal(text, &h); err != nil {
		return history{}, fmt.Errorf("%s is damaged: %w", s.historyFile(p), err)
	}
	return h, nil
}

func (s *Server) saveHistory(p Place, h history) error {
	text, err := json.Marshal(h)
	if err != nil {
		return err
	}
	return release.WriteFile(s.historyFile(p), append(text, '\n'), 0o600)
}

// checkEvery is how often everything in the folder is read.
const checkEvery = 7*24*time.Hour - 2*time.Hour // the timer isn't exact

// Run makes a backup in the folder that is set up, and writes down how it went.
// Once a week, it also reads the whole folder and tests an older backup.
func (s *Server) Run(ctx context.Context) (Good, error) {
	if err := s.forgetBefore(time.Now()); err != nil {
		slog.Warn("the data from before a restore stays longer than it should", "error", err)
	}
	p, err := s.Place()
	if err != nil {
		return Good{}, err
	}
	before, err := report.Load(s.Paths.Hostd)
	if err != nil || before == nil { // a new one replaces a damaged one
		before = &report.Report{SetUp: time.Now()}
	}
	r := *before
	good, err := s.run(ctx, p, &r)
	if missing := good.Set.Missing(); err == nil && len(missing) > 0 {
		err = &MissingError{missing}
	}
	if errors.Is(err, ErrBusy) || ctx.Err() != nil { // the other one reports, or the next night does
		return good, errors.Join(err, ctx.Err())
	}
	r.LastTry, r.Problem = time.Now(), problemOf(err)
	if r.Problem == "" {
		r.Since = time.Time{}
	} else if r.Since.IsZero() {
		r.Since = r.LastTry
	}
	return good, errors.Join(err, report.Save(s.Paths.Hostd, r))
}

func (s *Server) run(ctx context.Context, p Place, r *report.Report) (Good, error) {
	good, err := s.Make(ctx, p)
	if err != nil {
		return Good{}, err
	}
	r.LastGood, r.MissingApps = good.Set.MadeAt, nil
	for _, a := range good.Set.Missing() {
		r.MissingApps = append(r.MissingApps, a.ID)
	}
	h, err := s.history(p)
	if err != nil {
		h = history{} // it only counts, so the next backups go on without it
	}
	older := slices.Clone(h.Good)
	h.Good = append(h.Good, good.Snapshot)
	r.Good = len(h.Good)
	h.Apps = map[string]int64{}
	for _, f := range good.Set.Files {
		if isAppFile(f.Name) {
			h.Apps[f.Name] = f.Size
		}
	}
	if err := s.saveHistory(p, h); err != nil {
		return good, err
	}
	if since := time.Since(h.Checked); since >= 0 && since < checkEvery {
		return good, nil
	}
	if err := s.CheckAll(ctx, p); err != nil {
		return good, fmt.Errorf("the new backup is good, but the check of the whole folder failed: %w", err)
	}
	if len(older) > 0 {
		// Another one every week.
		_, week := time.Now().ISOWeek()
		if _, err := s.Test(ctx, p, older[week%len(older)]); err != nil {
			return good, fmt.Errorf("the new backup is good, but an older one isn't: %w", err)
		}
	}
	h.Checked = time.Now()
	return good, s.saveHistory(p, h)
}

func problemOf(err error) report.Problem {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrNoBackups):
		return report.Missing
	case errors.Is(err, space.ErrFull):
		return report.Full
	case errors.Is(err, ErrDamaged):
		return report.Damaged
	case errors.Is(err, ErrWrongKey), errors.Is(err, ErrOtherBackups):
		return report.WrongKey
	case errors.As(err, new(*MissingError)):
		return report.Apps
	}
	return report.Other
}
