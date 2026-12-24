package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"slices"
)

// ErrNewer means that a newer acasa has already changed the file. Working with
// it could lose what the newer version stored.
var ErrNewer = errors.New("the database belongs to a newer version of acasa")

// migrate runs the migrations that the file doesn't have yet, all in one
// transaction. PRAGMA user_version counts how many it has.
//
// It uses a connection of its own, so that no setting stays behind.
func migrate(ctx context.Context, path, flush string, migrations fs.FS) error {
	files, err := migrationFiles(migrations)
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", dsn(path, flush, "_txlock", "immediate"))
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }() // the answer is already known
	db.SetMaxOpenConns(1)

	// SQLite changes most things about a table by building a new one and dropping
	// the old one. With foreign keys on, the drop would delete the rows that
	// point to it. The setting can't change inside a transaction.
	if _, err := db.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // does nothing after a commit

	var done int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&done); err != nil {
		return err
	}
	if done > len(files) {
		return fmt.Errorf("%w: it has %d migrations, this version knows %d", ErrNewer, done, len(files))
	}
	if done == len(files) {
		return nil
	}
	for _, name := range files[done:] {
		text, err := fs.ReadFile(migrations, name)
		if err != nil {
			return err
		}
		if err := runMigration(ctx, tx, string(text)); err != nil {
			return fmt.Errorf("migration %s: %w", name, err)
		}
	}
	if err := checkForeignKeys(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", len(files))); err != nil {
		return err
	}
	return tx.Commit()
}

// runMigration notices a migration that ends the transaction itself, because
// the savepoint is then gone. It can't undo that any more, so the tests run
// every migration before it is released.
func runMigration(ctx context.Context, tx *sql.Tx, text string) error {
	if _, err := tx.ExecContext(ctx, "SAVEPOINT migration"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, text); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "RELEASE migration")
	return err
}

func checkForeignKeys(ctx context.Context, tx *sql.Tx) error {
	var broken int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM pragma_foreign_key_check").Scan(&broken); err != nil {
		return err
	}
	if broken > 0 {
		return fmt.Errorf("after the migrations, %d rows point to a row that doesn't exist", broken)
	}
	return nil
}

// migrationFiles returns 0001_name.sql, 0002_name.sql and so on. A missing or
// doubled number is an error, because it would shift the ones after it.
func migrationFiles(migrations fs.FS) ([]string, error) {
	files, err := fs.Glob(migrations, "*.sql")
	if err != nil {
		return nil, err
	}
	slices.Sort(files)
	for i, name := range files {
		if want := fmt.Sprintf("%04d_", i+1); len(name) < len(want) || name[:len(want)] != want {
			return nil, fmt.Errorf("migration %s should start with %s", name, want)
		}
	}
	return files, nil
}
