package database

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"modernc.org/sqlite"
)

const (
	people = `CREATE TABLE people (id INTEGER PRIMARY KEY, name TEXT NOT NULL) STRICT;
CREATE TABLE devices (id INTEGER PRIMARY KEY, person INTEGER NOT NULL REFERENCES people ON DELETE CASCADE) STRICT;`
	// How SQLite wants a column to be changed.
	rebuildPeople = `CREATE TABLE new (id INTEGER PRIMARY KEY, name TEXT NOT NULL, email TEXT) STRICT;
INSERT INTO new (id, name) SELECT id, name FROM people;
DROP TABLE people;
ALTER TABLE new RENAME TO people;`
)

func files(sql ...string) fstest.MapFS {
	m := fstest.MapFS{}
	for i, text := range sql {
		m[fmt.Sprintf("%04d_test.sql", i+1)] = &fstest.MapFile{Data: []byte(text)}
	}
	return m
}

func open(t *testing.T, path string, migrations fs.FS) *DB {
	t.Helper()
	db, err := Open(t.Context(), path, migrations)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func exec(ctx context.Context, db *DB, query string, args ...any) error {
	return db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, query, args...)
		return err
	})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func read[T comparable](t *testing.T, db *DB, query string, want T) {
	t.Helper()
	var got T
	if err := db.Read().QueryRowContext(t.Context(), query).Scan(&got); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	if got != want {
		t.Errorf("%s: got %v, want %v", query, got, want)
	}
}

func TestEveryConnectionHasTheSafeSettings(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "a #1?%41.db"), files(people))
	for name, pool := range map[string]*sql.DB{"write": db.write, "read": db.read} {
		for pragma, want := range map[string]string{
			"journal_mode": "wal", "synchronous": "2", "foreign_keys": "1", "busy_timeout": "5000",
		} {
			var got string
			must(t, pool.QueryRowContext(t.Context(), "PRAGMA "+pragma).Scan(&got))
			if got != want {
				t.Errorf("%s pool: %s is %s, want %s", name, pragma, got, want)
			}
		}
	}
	if n := db.write.Stats().MaxOpenConnections; n != 1 {
		t.Errorf("%d connections may write, want 1", n)
	}
	// _dqs: SQLite would read a wrong name in double quotes as a text.
	var text string
	if err := db.Read().QueryRowContext(t.Context(), `SELECT "nonsense"`).Scan(&text); err == nil {
		t.Error("a column that doesn't exist was read as a text")
	}
	// _defensive: statements that damage the file are refused.
	_, _ = db.write.ExecContext(t.Context(), "PRAGMA writable_schema = ON")
	if err := exec(t.Context(), db, "UPDATE sqlite_schema SET sql = ''"); err == nil {
		t.Error("a statement could damage the file")
	}
	if !sqlite.OFDLockingEnabled() {
		t.Error("file locks would be lost when anything closes the file")
	}
	if _, err := db.Read().ExecContext(t.Context(), "INSERT INTO people (name) VALUES ('Ana')"); err == nil {
		t.Error("the pool for reading accepted a change")
	}
}

func TestOnlyAcasaCanReadTheFiles(t *testing.T) {
	dir := t.TempDir()
	db := open(t, filepath.Join(dir, "acasa.db"), files(people))
	must(t, exec(t.Context(), db, "INSERT INTO people (name) VALUES ('Ana')"))
	must(t, db.Copy(t.Context(), filepath.Join(dir, "copy.db")))

	entries, err := os.ReadDir(dir)
	must(t, err)
	if len(entries) < 4 { // the database, -wal, -shm and the copy
		t.Errorf("found only %d files", len(entries))
	}
	for _, e := range entries {
		info, err := e.Info()
		must(t, err)
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %o, want 600", e.Name(), info.Mode().Perm())
		}
	}
}

func TestManyReadersAndWriters(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "acasa.db"), files(people))
	const writers, each = 8, 25
	var wg sync.WaitGroup
	for range writers {
		wg.Go(func() {
			for range each {
				if err := exec(t.Context(), db, "INSERT INTO people (name) VALUES ('Ana')"); err != nil {
					t.Error(err)
				}
			}
		})
		wg.Go(func() {
			for range each {
				var n int
				if err := db.Read().QueryRowContext(t.Context(), "SELECT count(*) FROM people").Scan(&n); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	read(t, db, "SELECT count(*) FROM people", writers*each)
}

func TestAFailedWriteChangesNothing(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "acasa.db"), files(people))
	problem := errors.New("changed my mind")
	err := db.Write(t.Context(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(t.Context(), "INSERT INTO people (name) VALUES ('Ana')"); err != nil {
			return err
		}
		return problem
	})
	if !errors.Is(err, problem) {
		t.Errorf("got %v", err)
	}
	read(t, db, "SELECT count(*) FROM people", 0)

	// A panic must not keep the only connection for writing.
	func() {
		defer func() { _ = recover() }()
		_ = db.Write(t.Context(), func(*sql.Tx) error { panic("bug") })
	}()
	must(t, exec(t.Context(), db, "INSERT INTO people (name) VALUES ('Ana')"))
}

func TestAFullDiskKeepsTheDataReadable(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "acasa.db"), files(people))
	must(t, exec(t.Context(), db, "INSERT INTO people (name) VALUES ('Ana')"))
	if _, err := db.write.ExecContext(t.Context(), "PRAGMA max_page_count = 1"); err != nil { // the same error as a full disk
		t.Fatal(err)
	}
	if err := exec(t.Context(), db, "INSERT INTO people (name) VALUES (?)", strings.Repeat("x", 1<<20)); err == nil {
		t.Error("no error on a full disk")
	}
	read(t, db, "SELECT group_concat(name) FROM people", "Ana")
}

func TestMigrationsRunOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acasa.db")
	db := open(t, path, files(people))
	must(t, exec(t.Context(), db, "INSERT INTO people (name) VALUES ('Ana')"))
	must(t, exec(t.Context(), db, "INSERT INTO devices (person) VALUES (1)"))
	must(t, db.Close())

	for range 2 {
		db = open(t, path, files(people, rebuildPeople))
		read(t, db, "SELECT name FROM people WHERE email IS NULL", "Ana")
		read(t, db, "SELECT count(*) FROM devices", 1) // not deleted together with the old table
		if err := exec(t.Context(), db, "INSERT INTO devices (person) VALUES (99)"); err == nil {
			t.Error("foreign keys are still off")
		}
		must(t, db.Close())
	}
}

func TestAFailedMigrationChangesNothing(t *testing.T) {
	for name, broken := range map[string]string{
		"wrong SQL":               "ALTER TABLE people ADD COLUMN email TEXT; CREATE TABLE people (id INTEGER);",
		"a row points to nothing": "DELETE FROM people;",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "acasa.db")
			db := open(t, path, files(people))
			must(t, exec(t.Context(), db, "INSERT INTO people (name) VALUES ('Ana')"))
			must(t, exec(t.Context(), db, "INSERT INTO devices (person) VALUES (1)"))
			must(t, db.Close())

			// The second one works by itself, and must be undone with the third.
			if _, err := Open(t.Context(), path, files(people, "CREATE TABLE extra (id INTEGER) STRICT;", broken)); err == nil {
				t.Fatal("no error")
			}
			db = open(t, path, files(people)) // the old version still accepts it
			read(t, db, "SELECT name FROM people", "Ana")
			read(t, db, "SELECT count(*) FROM sqlite_schema WHERE name = 'extra'", 0)
		})
	}
}

func TestANewerDatabaseIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acasa.db")
	must(t, open(t, path, files(people, rebuildPeople)).Close())
	before, err := os.ReadFile(path)
	must(t, err)

	if _, err := Open(t.Context(), path, files(people)); !errors.Is(err, ErrNewer) {
		t.Errorf("got %v, want ErrNewer", err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Error("the file was changed")
	}
}

func TestMigrationNumbers(t *testing.T) {
	for _, names := range [][]string{{"0002_b.sql"}, {"0001_a.sql", "0001_b.sql"}, {"0001_a.sql", "0003_c.sql"}, {"1_a.sql"}} {
		m := fstest.MapFS{}
		for _, name := range names {
			m[name] = &fstest.MapFile{}
		}
		if _, err := migrationFiles(m); err == nil {
			t.Errorf("%v: accepted", names)
		}
	}
}

func TestCopy(t *testing.T) {
	dir := t.TempDir()
	db := open(t, filepath.Join(dir, "acasa.db"), files(people))
	must(t, exec(t.Context(), db, "INSERT INTO people (name) VALUES ('Ana')"))

	target := filepath.Join(dir, "copy.db")
	must(t, db.Copy(t.Context(), target))
	must(t, exec(t.Context(), db, "INSERT INTO people (name) VALUES ('Ion')"))
	if err := db.Copy(t.Context(), target); !errors.Is(err, fs.ErrExist) {
		t.Errorf("a second copy to the same name: %v", err)
	}
	copied := open(t, target, files(people)) // also keeps the number of migrations
	read(t, copied, "SELECT group_concat(name) FROM people", "Ana")
	read(t, copied, "PRAGMA integrity_check", "ok")

	stopped, stop := context.WithCancel(t.Context())
	stop()
	half := filepath.Join(dir, "half.db")
	if err := db.Copy(stopped, half); err == nil {
		t.Error("no error after a stop")
	}
	if _, err := os.Stat(half); !errors.Is(err, fs.ErrNotExist) {
		t.Error("a failed copy stayed behind")
	}
}

func TestAWriteLocksAtItsStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acasa.db")
	db, other := open(t, path, files(people)), open(t, path, files(people))
	if _, err := other.write.ExecContext(t.Context(), "PRAGMA busy_timeout = 0"); err != nil {
		t.Fatal(err)
	}
	must(t, db.Write(t.Context(), func(*sql.Tx) error { // has only started
		if err := other.Write(t.Context(), func(*sql.Tx) error { return nil }); err == nil {
			t.Error("two writers at the same time")
		}
		return nil
	}))
}

func TestAMigrationCannotEndTheTransaction(t *testing.T) {
	for _, text := range []string{"COMMIT;", "COMMIT; BEGIN;", "ROLLBACK; BEGIN;"} {
		path := filepath.Join(t.TempDir(), "acasa.db")
		if _, err := Open(t.Context(), path, files(people+text)); err == nil {
			t.Errorf("%q was accepted", text)
		}
	}
}

func TestAMigrationLeavesNoSettingBehind(t *testing.T) {
	db := open(t, filepath.Join(t.TempDir(), "acasa.db"), files(people+"PRAGMA busy_timeout = 0; PRAGMA ignore_check_constraints = ON;"))
	for pragma, want := range map[string]int{"busy_timeout": 5000, "ignore_check_constraints": 0} {
		var got int
		must(t, db.write.QueryRowContext(t.Context(), "PRAGMA "+pragma).Scan(&got))
		if got != want {
			t.Errorf("%s is %d, want %d", pragma, got, want)
		}
	}
}

// With a data disk that is gone, SQLite would create an empty file and copy that.
func TestALostFileIsNoEmptyDatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "acasa.db")
	db := open(t, path, files(people))
	must(t, os.Rename(path, filepath.Join(dir, "elsewhere"))) //nolint:forbidigo // the test's own folder
	if err := db.Copy(t.Context(), filepath.Join(dir, "copy.db")); err == nil {
		t.Error("copied a file that isn't there")
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Error("an empty database appeared")
	}
}

func TestAnOpenFileBecomesPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acasa.db")
	must(t, open(t, path, files(people)).Close())
	must(t, os.Chmod(path, 0o644))
	open(t, path, files(people))
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %o", info.Mode().Perm())
	}
}

func TestOnlyAbsolutePaths(t *testing.T) {
	t.Chdir(t.TempDir())
	if _, err := Open(t.Context(), "file:acasa.db", files(people)); err == nil {
		t.Error("opened a relative path")
	}
	db := open(t, filepath.Join(t.TempDir(), "acasa.db"), files(people))
	if err := db.Copy(t.Context(), "file:copy.db"); err == nil {
		t.Error("copied to a relative path")
	}
}

func TestReplaceableFiles(t *testing.T) {
	one := fstest.MapFS{"0001_a.sql": {Data: fmt.Appendf(nil, "PRAGMA application_id = %d; CREATE TABLE a (x INTEGER) STRICT;", replaceable)}}
	two := fstest.MapFS{"0001_a.sql": one["0001_a.sql"], "0002_b.sql": {Data: []byte("CREATE TABLE b (x INTEGER) STRICT;")}}
	fill := func(db *DB) {
		t.Helper()
		err := db.Write(t.Context(), func(tx *sql.Tx) error {
			for range 2000 {
				if _, err := tx.ExecContext(t.Context(), "INSERT INTO a VALUES (random())"); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		harm func(path string) error
		kept bool
	}{
		"nothing happened": {func(string) error { return nil }, true},
		"a hole in the middle": {func(path string) error {
			f, err := os.OpenFile(path, os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			_, err = f.WriteAt(bytes.Repeat([]byte{0xff}, 4096), 2*4096)
			return errors.Join(err, f.Close())
		}, false},
		"it is another file": {func(path string) error { return os.WriteFile(path, bytes.Repeat([]byte("x"), 9000), 0o600) }, false},
		"a newer version": {func(path string) error {
			db, err := Open(t.Context(), path, two)
			if err != nil {
				return err
			}
			return db.Close()
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "m.db")
			db, err := OpenReplaceable(t.Context(), path, one)
			if err != nil {
				t.Fatal(err)
			}
			fill(db)
			if err := errors.Join(db.Close(), c.harm(path)); err != nil {
				t.Fatal(err)
			}
			db, err = OpenReplaceable(t.Context(), path, one)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			var n int
			if err := db.Read().QueryRowContext(t.Context(), "SELECT count(*) FROM a").Scan(&n); err != nil || (n == 2000) != c.kept {
				t.Errorf("%d rows, %v", n, err)
			}
			if _, err := os.Stat(path + ".old"); (err != nil) != c.kept {
				t.Errorf("the old file: %v", err)
			}
		})
	}
}

// A wrong path must never put the accounts aside.
func TestOtherFilesAreNotReplaced(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acasa.db")
	db := open(t, path, files("CREATE TABLE a (x INTEGER) STRICT;", "CREATE TABLE b (x INTEGER) STRICT;"))
	must(t, db.Close())
	if db, err := OpenReplaceable(t.Context(), path, files("CREATE TABLE c (x INTEGER) STRICT;")); err == nil {
		_ = db.Close()
		t.Error("it was opened")
	}
	if _, err := os.Stat(path + ".old"); err == nil {
		t.Error("it was put aside")
	}
}
