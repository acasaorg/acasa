package backup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/backup/report"
)

func reported(t *testing.T, s *Server) report.Report {
	t.Helper()
	r, err := report.Load(s.Paths.Hostd)
	must(t, err)
	if r == nil {
		t.Fatal("there is no report")
	}
	return *r
}

func TestRun(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	_, err := s.Run(t.Context())
	wants(t, "without a setup", err, ErrNotSetUp)
	if r, err := report.Load(s.Paths.Hostd); r != nil || err != nil {
		t.Errorf("a report without a setup: %v, %v", r, err)
	}

	p := newPlace(t, s)
	must(t, s.Use(p))
	if got, err := s.Place(); err != nil || got != p {
		t.Errorf("the place is %v, %v", got, err)
	}
	if r := reported(t, s); r.SetUp.IsZero() || r.Good != 0 || r.IsLate(time.Now()) || !r.IsLate(time.Now().Add(report.Late+time.Hour)) {
		t.Errorf("after the setup: %+v", r)
	}
	for n := 1; n <= 2; n++ {
		good, err := s.Run(t.Context())
		must(t, err)
		if r := reported(t, s); r.Good != n || !r.LastGood.Equal(good.Set.MadeAt) || r.Problem != "" || r.LastTry.IsZero() {
			t.Errorf("after backup %d: %+v", n, r)
		}
	}

	// The disk is gone, and comes back.
	away := p.Folder + "-away"
	must(t, os.Rename(p.Folder, away)) //nolint:forbidigo // nothing is there
	_, err = s.Run(t.Context())
	wants(t, "without the disk", err, ErrNoBackups)
	first := reported(t, s)
	_, err = s.Run(t.Context())
	wants(t, "still without the disk", err, ErrNoBackups)
	if r := reported(t, s); r.Problem != report.Missing || r.Good != 2 || r.LastGood.IsZero() || r.Since.IsZero() || !r.Since.Equal(first.Since) {
		t.Errorf("without the disk: %+v", r)
	}
	must(t, os.Rename(away, p.Folder)) //nolint:forbidigo // nothing is there
	_, err = s.Run(t.Context())
	must(t, err)
	if r := reported(t, s); r.Problem != "" || !r.Since.IsZero() || r.Good != 3 {
		t.Errorf("with the disk again: %+v", r)
	}

	for _, path := range []string{s.placeFile(), filepath.Join(s.Paths.Hostd, "backup-status.json"), s.historyFile(p)} {
		info, err := os.Stat(path)
		must(t, err)
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s has the mode %v", path, info.Mode())
		}
		text, err := os.ReadFile(path)
		must(t, err)
		if secret := strings.Contains(string(text), p.Key.Reveal()); secret != (path == s.placeFile()) {
			t.Errorf("the key in %s: %v", path, secret)
		}
	}
}

// The whole folder is read once a week, and a changed byte in an old backup counts.
func TestTheWeeklyCheck(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	p := newPlace(t, s)
	must(t, s.Use(p))
	_, err := s.Run(t.Context())
	must(t, err)
	packs, err := filepath.Glob(filepath.Join(p.Folder, "data/*/*"))
	must(t, err)
	if len(packs) == 0 {
		t.Fatal("no data")
	}
	must(t, os.Chmod(packs[0], 0o600))
	text, err := os.ReadFile(packs[0])
	must(t, err)
	text[len(text)/2] ^= 1
	must(t, os.WriteFile(packs[0], text, 0o600))

	h, err := s.history(p)
	must(t, err)
	h.Checked = time.Now().Add(-8 * 24 * time.Hour)
	must(t, s.saveHistory(p, h))
	_, err = s.Run(t.Context())
	wants(t, "a changed byte", err, ErrDamaged)
	if r := reported(t, s); r.Problem != report.Damaged {
		t.Errorf("after the check: %+v", r)
	}
	if h, err := s.history(p); err != nil || time.Since(h.Checked) < 24*time.Hour {
		t.Errorf("a failed check counts: %v, %v", h, err)
	}
}

func TestAnotherFolder(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	p, q := newPlace(t, s), newPlace(t, s)
	must(t, s.Use(p))
	_, err := s.Run(t.Context())
	must(t, err)
	must(t, s.Use(q))
	if r := reported(t, s); r.Good != 0 || !r.LastGood.IsZero() {
		t.Errorf("the new folder has backups: %+v", r)
	}
	if got, err := s.Earlier(); err != nil || len(got) != 1 || got[0] != p {
		t.Errorf("the key of the old folder: %v, %v", got, err)
	}

	// Somebody types the key of the old folder, to go back to it.
	_, err = s.Connect(t.Context(), p.Folder, q.Key)
	wants(t, "the wrong key", err, ErrWrongKey)
	typed, err := ParseKey(strings.ToLower(p.Key.Reveal()))
	must(t, err)
	got, err := s.Connect(t.Context(), p.Folder, typed)
	must(t, err)
	if got != p {
		t.Errorf("connected to %v instead of %v", got, p)
	}
	must(t, s.Use(got))
	if r := reported(t, s); r.Good != 1 {
		t.Errorf("the old folder again: %+v", r)
	}
	if got, err := s.Earlier(); err != nil || len(got) != 1 || got[0] != q {
		t.Errorf("the key of the other folder: %v, %v", got, err)
	}
}
