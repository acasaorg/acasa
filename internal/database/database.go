// Package database opens acasa's SQLite files, updates their tables and makes
// safe copies of them. docs/architecture/database.md explains the rules.
package database

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"runtime"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// DB is one database file with two pools. SQLite allows a single writer, so
// writes wait in Go instead of failing with "database is locked".
type DB struct {
	path  string
	flush string
	write *sql.DB
	read  *sql.DB
}

// Open opens the file at path, creates it if needed, and brings its tables up
// to date. When it fails, the tables are as they were before.
func Open(ctx context.Context, path string, migrations fs.FS) (*DB, error) {
	return openWith(ctx, path, always, migrations)
}

// The values of PRAGMA synchronous.
const (
	always    = "FULL"   // every change is on the disk before Write returns
	sometimes = "NORMAL" // a power cut can undo the last seconds, but damages nothing
)

// OpenReplaceable is Open for a file that acasa can live without, such as the
// measurements. When the file is damaged, or belongs to a newer version, it is
// set aside with ".old" at the end of its name, and a new one starts. A power cut
// can undo the last changes.
func OpenReplaceable(ctx context.Context, path string, migrations fs.FS) (*DB, error) {
	if err := mayReplace(path); err != nil {
		return nil, err
	}
	db, err := openWith(ctx, path, sometimes, migrations)
	if err == nil {
		if err = db.check(ctx); err == nil {
			return db, nil
		}
		err = errors.Join(err, db.Close())
	}
	if !errors.Is(err, ErrNewer) && !isDamaged(err) {
		return nil, err // a new file would have the same problem
	}
	slog.Error("a database starts again from nothing", "path", path, "error", err)
	for _, end := range []string{"-wal", "-shm"} { // they belong to the old file only
		if err := os.Remove(path + end); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	if err := os.Rename(path, path+".old"); err != nil { //nolint:forbidigo // one old file is enough
		return nil, err
	}
	return openWith(ctx, path, sometimes, migrations)
}

// errDamaged is what check finds and SQLite doesn't report as an error.
var errDamaged = errors.New("the database is damaged")

// replaceable is what the first migration of such a file writes into it.
const replaceable = 1633903981

// mayReplace refuses every healthy SQLite file that doesn't say that it can be
// begun again. Otherwise a wrong path could put the accounts aside.
func mayReplace(path string) error {
	f, err := os.Open(path) //nolint:gosec // our own path
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	header := make([]byte, 100)
	if _, err := io.ReadFull(f, header); err != nil || !bytes.HasPrefix(header, []byte("SQLite format 3\x00")) {
		return nil //nolint:nilerr // empty or damaged
	}
	// See "The Database Header" in SQLite's documentation.
	version, id := binary.BigEndian.Uint32(header[60:]), binary.BigEndian.Uint32(header[68:])
	if version > 0 && id != replaceable {
		return fmt.Errorf("%s holds something else, so it stays as it is", path)
	}
	return nil
}

func isDamaged(err error) bool {
	var e *sqlite.Error
	if errors.As(err, &e) {
		code := e.Code() & 0xff // the rest says more about where
		return code == sqlite3.SQLITE_CORRUPT || code == sqlite3.SQLITE_NOTADB
	}
	return errors.Is(err, errDamaged)
}

// CheckAll reads the whole file and compares its tables with the migrations. It
// is for a file that somebody else could have prepared: a trigger or a view of
// theirs would run with acasa's own changes.
func (db *DB) CheckAll(ctx context.Context, migrations fs.FS) (err error) {
	var result string
	if err := db.read.QueryRowContext(ctx, "PRAGMA integrity_check(1)").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("%w: %s", errDamaged, result)
	}
	var broken int
	if err := db.read.QueryRowContext(ctx, "SELECT count(*) FROM pragma_foreign_key_check").Scan(&broken); err != nil {
		return err
	}
	if broken > 0 {
		return fmt.Errorf("%w: %d rows belong to something that is missing", errDamaged, broken)
	}

	fresh, err := Open(ctx, db.path+".empty", migrations)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, fresh.Close(), os.Remove(fresh.path)) }()
	want, err := fresh.objects(ctx)
	if err != nil {
		return err
	}
	got, err := db.objects(ctx)
	if err != nil {
		return err
	}
	if !maps.Equal(got, want) {
		return fmt.Errorf("%w: its tables aren't those of acasa", errDamaged)
	}
	return nil
}

// objects lists tables, indexes, triggers and views. Only the last two run
// something, so only their text counts. SQLite may write the others differently.
func (db *DB) objects(ctx context.Context) (all map[string]string, err error) {
	rows, err := db.read.QueryContext(ctx, `SELECT type, name, tbl_name, iif(type IN ('table', 'index'), '', coalesce(sql, ''))
FROM sqlite_schema WHERE type NOT IN ('table', 'index') OR name NOT LIKE 'sqlite\_%' ESCAPE '\'`)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	all = map[string]string{}
	for rows.Next() {
		var kind, name, table, text string
		if err := rows.Scan(&kind, &name, &table, &text); err != nil {
			return nil, err
		}
		all[kind+" "+name+" "+table] = text
	}
	return all, rows.Err()
}

// IsRefused reports whether SQLite refused what was written, such as a reference
// to a row that is gone. Trying again wouldn't help.
func IsRefused(err error) bool {
	var e *sqlite.Error
	return errors.As(err, &e) && e.Code()&0xff == sqlite3.SQLITE_CONSTRAINT
}

func (db *DB) check(ctx context.Context) error {
	var result string
	if err := db.read.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("%w: %s", errDamaged, result)
	}
	return nil
}

func openWith(ctx context.Context, path, flush string, migrations fs.FS) (*DB, error) {
	// Otherwise any code in this process that opens and closes the file would
	// silently remove SQLite's locks.
	if _, err := sqlite.OFDLocking(true); err != nil {
		return nil, fmt.Errorf("switch on file locking: %w", err)
	}
	if err := createPrivate(path); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		if err := os.Chmod(path, 0o600); err != nil { // SQLite's other files copy it
			return nil, err
		}
	}
	if err := migrate(ctx, path, flush, migrations); err != nil {
		return nil, fmt.Errorf("prepare %s: %w", path, err)
	}

	write, err := sql.Open("sqlite", dsn(path, flush, "_txlock", "immediate"))
	if err != nil {
		return nil, err
	}
	write.SetMaxOpenConns(1)
	read, err := sql.Open("sqlite", dsn(path, flush, "_query_only", "true"))
	if err != nil {
		return nil, errors.Join(err, write.Close())
	}
	read.SetMaxOpenConns(max(4, runtime.NumCPU()))
	return &DB{path: path, flush: flush, write: write, read: read}, nil
}

func dsn(path, flush, key, value string) string {
	q := url.Values{
		"mode":          {"rw"}, // never create an empty file in place of a lost one
		"_busy_timeout": {"5000"},
		"_defensive":    {"true"},
		"_dqs":          {"false"},
		"_foreign_keys": {"true"},
		"_journal_mode": {"WAL"},
		"_synchronous":  {flush},
		key:             {value},
	}
	return (&url.URL{Scheme: "file", Opaque: url.PathEscape(path), RawQuery: q.Encode()}).String()
}

// Read returns the pool for queries. It refuses changes.
func (db *DB) Read() *sql.DB { return db.read }

// Write runs fn in one transaction. Everything fn did is on the disk when
// Write returns nil, and nothing is when it returns an error.
func (db *DB) Write(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := db.write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // does nothing after a commit
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Copy writes a complete copy to a new file, while acasa keeps running. It
// never replaces a file.
func (db *DB) Copy(ctx context.Context, path string) error {
	return copyTo(ctx, db.path, db.flush, path)
}

// CopyFile is Copy for a file that another program may have open. It changes no
// tables. When the file is missing or empty, it fails.
func CopyFile(ctx context.Context, from, to string) error {
	if _, err := sqlite.OFDLocking(true); err != nil {
		return fmt.Errorf("switch on file locking: %w", err)
	}
	info, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return fmt.Errorf("%s is empty, or not a file", from)
	}
	return copyTo(ctx, from, always, to)
}

func copyTo(ctx context.Context, from, flush, to string) error {
	if err := createPrivate(to); err != nil {
		return err
	}
	if err := copyInto(ctx, from, flush, to); err != nil {
		return errors.Join(fmt.Errorf("copy the database: %w", err), os.Remove(to))
	}
	return nil
}

func copyInto(ctx context.Context, from, flush, path string) error {
	// Its own connection: the pool for reading refuses to write any file, and
	// the one for writing would make everybody wait.
	source, err := sql.Open("sqlite", dsn(from, flush, "_txlock", "deferred"))
	if err != nil {
		return err
	}
	_, err = source.ExecContext(ctx, "VACUUM INTO ?", path)
	if err := errors.Join(err, source.Close()); err != nil {
		return err
	}
	return syncToDisk(path) // SQLite doesn't do this for a copy
}

// Close waits for running queries and closes the file.
func (db *DB) Close() error {
	return errors.Join(db.read.Close(), db.write.Close())
}

// createPrivate creates an empty file that only acasa can read. SQLite would
// let everybody read it. It fails if the file exists.
func createPrivate(path string) error {
	if !filepath.IsAbs(path) { // SQLite reads some relative names as addresses
		return fmt.Errorf("%s is not an absolute path", path)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // the caller's own path
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return syncToDisk(filepath.Dir(path))
}

func syncToDisk(path string) error {
	f, err := os.Open(path) //nolint:gosec // the caller's own path
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}
