// Package db holds the migrations of acasa.db and metrics.db. docs/architecture/database.md
// explains the rules for writing one.
package db

import (
	"embed"
	"io/fs"
)

//go:embed migrations/*.sql metrics/*.sql
var files embed.FS

// Migrations are the files that internal/database runs for acasa.db, in their
// order.
func Migrations() fs.FS { return folder("migrations") }

// Metrics are the migrations of metrics.db.
func Metrics() fs.FS { return folder("metrics") }

func folder(name string) fs.FS {
	sub, err := fs.Sub(files, name)
	if err != nil {
		panic(err) // the folder is part of the program
	}
	return sub
}
