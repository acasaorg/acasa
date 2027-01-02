package backup

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/release"
)

// setAside does what the updater does with the data from before a restore.
func setAside(t *testing.T, s *Server, made time.Time) {
	t.Helper()
	folder := s.Paths.BeforeRestore()
	must(t, os.MkdirAll(folder, 0o700))
	for _, end := range []string{"", "-wal"} {
		if err := release.Replace(s.database()+end, filepath.Join(folder, databaseFile+end)); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	must(t, release.Before{Time: made, Version: "v1.2.3", Admins: "ready", Database: true}.Save(folder))
}

func TestUndo(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	_, err := s.Before()
	wants(t, "before any restore", err, ErrNoBefore)
	now, err := s.Accounts(t.Context())
	must(t, err)
	if len(now) != 1 || now[0].Name != "Ana" {
		t.Errorf("the accounts of now: %v", now)
	}

	// The power went while acasad wrote, so the newest account is only in the -wal.
	d, err := database.Open(t.Context(), s.database(), db.Migrations())
	must(t, err)
	must(t, d.Write(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), "INSERT INTO accounts (id, name, name_key, role, created_at) VALUES ('Ion', 'Ion', 'ion', 'member', 1)")
		return err
	}))
	cut := t.TempDir()
	for _, end := range []string{"", "-wal"} {
		must(t, release.CopyFile(s.database()+end, filepath.Join(cut, databaseFile+end), 0o600))
	}
	must(t, d.Close())
	for _, end := range []string{"", "-wal"} {
		must(t, release.CopyFile(filepath.Join(cut, databaseFile+end), s.database()+end, 0o600))
	}
	setAside(t, s, time.Now())
	to := filepath.Join(t.TempDir(), databaseFile)
	accounts, err := s.Undo(t.Context(), to)
	must(t, err)
	if got := names(Good{Accounts: accounts}); !slices.Equal(got, []string{"Ana", "Ion"}) {
		t.Errorf("the accounts from before: %v", got)
	}
	if size, err := sizeOf(to); err != nil || size == 0 {
		t.Errorf("the database has %d bytes, %v", size, err)
	}

	// acasad could write in its folder until the restore.
	old := filepath.Join(s.Paths.BeforeRestore(), databaseFile)
	must(t, release.Replace(old, old+".real"))
	for what, plant := range map[string]func() error{
		"a link":        func() error { return os.Symlink(old+".real", old) },
		"a second name": func() error { return os.Link(old+".real", old) },
	} {
		must(t, plant())
		if _, err := s.Undo(t.Context(), filepath.Join(t.TempDir(), databaseFile)); err == nil {
			t.Errorf("%s is read", what)
		}
		must(t, os.Remove(old))
	}
	must(t, release.Replace(old+".real", old))

	// What a power cut has left of an earlier one goes at once. Nothing goes while a
	// restore waits for an answer, or isn't finished.
	left := filepath.Join(s.own(), ".acasa-old-x")
	must(t, os.Mkdir(left, 0o700))
	late := time.Now().Add(keepBefore + time.Hour)
	unlock, err := lock(s.Paths.Alone)
	must(t, err)
	if err := s.forgetBefore(late); err == nil {
		t.Error("another command didn't keep the data")
	}
	unlock()
	j := release.Journal{ID: "x", From: "1.2.3", To: "1.2.3", Step: release.Asked, Restore: &release.Restore{}}
	must(t, j.Save(s.Paths.Updater))
	wants(t, "during a restore", s.forgetBefore(late), ErrUpdateOpen)
	must(t, j.Forget(s.Paths))
	_, err = s.Before()
	must(t, err)
	must(t, s.forgetBefore(time.Now().Add(keepBefore-time.Hour)))
	if _, err := os.Lstat(left); err == nil {
		t.Error("the rest after a power cut stays")
	}
	_, err = s.Before()
	must(t, err)
	must(t, s.forgetBefore(time.Now().Add(keepBefore+time.Hour)))
	_, err = s.Before()
	wants(t, "after 30 days", err, ErrNoBefore)
}
