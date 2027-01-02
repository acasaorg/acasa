package main

import (
	"context"
	"errors"
	"os"

	"github.com/acasaorg/acasa/internal/brand"
	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/lists"
)

// fetchLists is for acasa-lists.service, which gives it a folder and no rights.
func fetchLists(ctx context.Context) error {
	folder := os.Getenv("CACHE_DIRECTORY")
	if folder == "" || os.Geteuid() == 0 {
		return errors.New("only acasa-lists.service starts this, never root")
	}
	source, name := channel.Built(), channel.Of(brand.Version())
	if !source.Known() || name == "" {
		return nil // somebody built this version, and it looks for nothing
	}
	return lists.Fetch(ctx, source, name, folder)
}
