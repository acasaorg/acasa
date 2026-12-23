// Package database opens acasa's SQLite files, updates their tables and makes
// safe copies of them. docs/architecture/database.md explains the rules.
package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"

	"modernc.org/sqlite"
)

// DB is one database file with two pools. SQLite allows a single writer, so
// writes wait in Go instead of failing with "database is locked".
type DB struct {
	path  string
	write *sql.DB
	read  *sql.DB
}

// Open opens the file at path, creates it if needed, and brings its tables up
// to date. When it fails, the tables are as they were before.
func Open(ctx context.Context, path string, migrations fs.FS) (*DB, error) {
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
	if err := migrate(ctx, path, migrations); err != nil {
		return nil, fmt.Errorf("prepare %s: %w", path, err)
	}

	write, err := sql.Open("sqlite", dsn(path, "_txlock", "immediate"))
	if err != nil {
		return nil, err
	}
	write.SetMaxOpenConns(1)
	read, err := sql.Open("sqlite", dsn(path, "_query_only", "true"))
	if err != nil {
		return nil, errors.Join(err, write.Close())
	}
	read.SetMaxOpenConns(max(4, runtime.NumCPU()))
	return &DB{path: path, write: write, read: read}, nil
}

func dsn(path, key, value string) string {
	q := url.Values{
		"mode":          {"rw"}, // never create an empty file in place of a lost one
		"_busy_timeout": {"5000"},
		"_defensive":    {"true"},
		"_dqs":          {"false"},
		"_foreign_keys": {"true"},
		"_journal_mode": {"WAL"},
		"_synchronous":  {"FULL"},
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
	if err := createPrivate(path); err != nil {
		return err
	}
	if err := db.copyInto(ctx, path); err != nil {
		return errors.Join(fmt.Errorf("copy the database: %w", err), os.Remove(path))
	}
	return nil
}

func (db *DB) copyInto(ctx context.Context, path string) error {
	// Its own connection: the pool for reading refuses to write any file, and
	// the one for writing would make everybody wait.
	source, err := sql.Open("sqlite", dsn(db.path, "_txlock", "deferred"))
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
