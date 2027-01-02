package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"golang.org/x/sys/unix"

	"github.com/acasaorg/acasa/internal/backup/space"
)

// The files of a set.
const (
	databaseFile = "acasa.db"
	auditFile    = "audit.jsonl" // only to read, never put back
	seenFile     = "catalogue-seen.json"
	setFile      = "set.json"
)

const (
	format     = 2 // 1 had no apps
	maxSetFile = 1 << 20
)

// Set is set.json: what belongs together in one backup.
type Set struct {
	Format  int       `json:"format"` // a change that an older acasa would misread gets a new one
	ID      string    `json:"id"`
	MadeAt  time.Time `json:"made_at"`
	Version string    `json:"version"` // of acasa
	Server  string    `json:"server"`  // a random ID
	Files   []File    `json:"files"`
	Apps    []App     `json:"apps"`
}

// File is one of the other files of a set.
type File struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

var (
	// ErrNewer means that a newer acasa made the backup.
	ErrNewer = errors.New("this backup was made by a newer acasa. Install that version first")
	// ErrDamaged means that a backup, or the folder with the backups, isn't as it was made.
	ErrDamaged = errors.New("the backup is damaged")
)

var hash = regexp.MustCompile(`^[0-9a-f]{64}$`)

func parseSet(text []byte) (Set, error) {
	var version struct {
		Format int `json:"format"`
	}
	if err := json.Unmarshal(text, &version); err != nil || version.Format < 1 {
		return Set{}, fmt.Errorf("%w: %s can't be read", ErrDamaged, setFile)
	}
	if version.Format > format {
		return Set{}, ErrNewer
	}
	var s Set
	if err := json.Unmarshal(text, &s); err != nil {
		return Set{}, fmt.Errorf("%w: %s can't be read", ErrDamaged, setFile)
	}
	seen := map[string]bool{}
	for _, f := range s.Files {
		if (f.Name != databaseFile && f.Name != auditFile && f.Name != seenFile && !isAppFile(f.Name)) || seen[f.Name] || f.Size < 0 || !hash.MatchString(f.SHA256) {
			return Set{}, fmt.Errorf("%w: %s lists something that doesn't belong there", ErrDamaged, setFile)
		}
		seen[f.Name] = true
	}
	if !seen[databaseFile] || s.ID == "" {
		return Set{}, fmt.Errorf("%w: %s has no database", ErrDamaged, setFile)
	}
	if !checkApps(s, seen) {
		return Set{}, fmt.Errorf("%w: the apps in %s don't fit to its files", ErrDamaged, setFile)
	}
	return s, nil
}

// gather puts a new set into folder. acasa keeps running: the database is a copy
// of one moment. Nobody can install or update acasa until the last app is packed too.
func (s *Server) gather(ctx context.Context, folder string, set Set) (Set, error) {
	files := []struct {
		name string
		fill func(io.Writer) error
	}{
		{databaseFile, func(w io.Writer) error { return s.acasad(ctx, nil, w, "--send-copy", "--database", s.database()) }},
		{auditFile, func(w io.Writer) error { return copyLines(filepath.Join(s.Paths.Hostd, auditFile), w) }},
	}
	for _, f := range files {
		made, err := writeNew(filepath.Join(folder, f.name), f.fill)
		if err != nil {
			return Set{}, fmt.Errorf("gather %s: %w", f.name, err)
		}
		if f.name == databaseFile && made.Size == 0 {
			return Set{}, errors.New("acasad sent an empty database")
		}
		set.Files = append(set.Files, made)
	}
	seen, err := s.gatherSeen(folder)
	if err != nil {
		return Set{}, fmt.Errorf("gather %s: %w", seenFile, err)
	}
	apps, packed, err := s.gatherApps(ctx, folder)
	if err != nil {
		return Set{}, fmt.Errorf("gather the apps: %w", err)
	}
	set.Apps, set.Files = apps, slices.Concat(set.Files, seen, packed)
	text, err := json.MarshalIndent(set, "", "  ")
	if err != nil {
		return Set{}, err
	}
	if _, err := writeNew(filepath.Join(folder, setFile), func(w io.Writer) error { _, err := w.Write(text); return err }); err != nil {
		return Set{}, err
	}
	return set, flush(folder)
}

// writeNew fills a new file, flushes it, and says what is in it.
func writeNew(path string, fill func(io.Writer) error) (File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // our own folder
	if err != nil {
		return File{}, err
	}
	sum := sha256.New()
	count := &counter{}
	err = fill(io.MultiWriter(&space.Writer{File: f}, sum, count))
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return File{}, err
	}
	return File{filepath.Base(path), count.n, hex.EncodeToString(sum.Sum(nil))}, nil
}

type counter struct{ n int64 }

func (c *counter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return len(p), nil
}

// copyLines copies the audit log up to its last whole line, because acasa-hostd
// may be writing the next one. A new server can be without one.
func copyLines(path string, w io.Writer) error {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0) //nolint:gosec // our own path
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a file", path)
	}
	end := info.Size()
	for b := make([]byte, 1); end > 0; end-- {
		if _, err := f.ReadAt(b, end-1); err != nil {
			return err
		}
		if b[0] == '\n' {
			break
		}
	}
	_, err = io.CopyN(w, f, end)
	return err
}

func flush(path string) error {
	f, err := os.Open(path) //nolint:gosec // our own path
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}
