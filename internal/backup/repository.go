package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/acasaorg/acasa/internal/platform"
)

// Place is a folder with backups.
type Place struct {
	Folder string
	ID     string // which restic made for it, so that no other folder takes its place
	Key    Key
}

var (
	// ErrWrongKey means that the backups belong to another recovery key.
	ErrWrongKey = errors.New("the recovery key doesn't open these backups")
	// ErrOtherBackups means that the folder has other backups than before.
	ErrOtherBackups = errors.New("this folder has other backups than the ones of this server")
	// ErrBusy means that another backup or restore is running.
	ErrBusy = errors.New("these backups are being used right now")
)

const tag = "acasa"

// errTooLong stops restic when it writes more than belongs there.
var errTooLong = errors.New("it is longer than it should be")

// restic runs one command, and gives its output to out, up to limit bytes.
func (s *Server) restic(ctx context.Context, p Place, write bool, files string, out io.Writer, limit int64, args ...string) error {
	limited := &limitWriter{w: out, left: limit}
	err := platform.Restic{
		Program: s.Restic, Repository: p.Folder, Write: write, Files: files, Root: s.root(),
		Key: p.Key.Reveal(), Args: args, Out: limited,
	}.Run(ctx)
	if limited.err != nil {
		return limited.err
	}
	var exit *platform.Exit
	if !errors.As(err, &exit) {
		return err
	}
	switch exit.Code {
	case 10:
		return ErrNoBackups
	case 11:
		return ErrBusy
	case 12:
		if !keysAreWhole(p.Folder) {
			return fmt.Errorf("%w: its files for the key have changed", ErrDamaged)
		}
		return ErrWrongKey
	}
	return exit // 3 too: something couldn't be read
}

type limitWriter struct {
	w    io.Writer
	left int64
	err  error
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.err == nil && int64(len(p)) > l.left {
		l.err = errTooLong
	}
	if l.err != nil {
		return 0, l.err
	}
	n, err := l.w.Write(p)
	l.left -= int64(n)
	l.err = err
	return n, err
}

const maxOutput = 16 << 20

// ask runs a command that only reads.
func (s *Server) ask(ctx context.Context, p Place, args ...string) ([]byte, error) {
	var out bytes.Buffer
	err := s.restic(ctx, p, false, "", &out, maxOutput, append(args, "--no-lock")...)
	return out.Bytes(), err
}

func (s *Server) repositoryID(ctx context.Context, p Place) (string, error) {
	out, err := s.ask(ctx, p, "cat", "config")
	if err != nil {
		return "", damaged("opening it", err)
	}
	var c struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(out, &c); err != nil || !hash.MatchString(c.ID) {
		return "", fmt.Errorf("%w: its configuration can't be read", ErrDamaged)
	}
	return c.ID, nil
}

// look checks the folder, the key, and that these are the backups from before.
func (s *Server) look(ctx context.Context, p Place) error {
	if err := checkFolder(p.Folder, s.Paths.Home); err != nil {
		return err
	}
	if err := checkContent(ctx, p.Folder); err != nil {
		return err
	}
	id, err := s.repositoryID(ctx, p)
	if err != nil {
		return err
	}
	if id != p.ID {
		return ErrOtherBackups
	}
	return nil
}

// Entry is one backup in the list. Only its test says whether it is good.
type Entry struct {
	Snapshot string // its ID in restic
	Time     time.Time
}

func (s *Server) entries(ctx context.Context, p Place) ([]Entry, error) {
	out, err := s.ask(ctx, p, "snapshots", "--tag", tag)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		ID   string    `json:"id"`
		Time time.Time `json:"time"`
	}
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("%w: its list can't be read", ErrDamaged)
	}
	entries := make([]Entry, len(rows))
	for i, r := range rows {
		if !hash.MatchString(r.ID) {
			return nil, fmt.Errorf("%w: its list can't be read", ErrDamaged)
		}
		entries[i] = Entry{r.ID, r.Time}
	}
	return entries, nil
}

// save makes a new entry out of the files in a folder.
func (s *Server) save(ctx context.Context, p Place, files string, names []string) (snapshot string, err error) {
	// With --force, restic reads every file. Otherwise it could take one for
	// unchanged, and keep the content from before.
	args := append([]string{"backup", "--force", "--quiet", "--tag", tag, "--host", tag, "--"}, names...)
	var out bytes.Buffer
	if err := s.restic(ctx, p, true, files, &out, maxOutput, args...); err != nil {
		return "", err
	}
	for line := range bytes.Lines(out.Bytes()) {
		var m struct {
			Type string `json:"message_type"`
			ID   string `json:"snapshot_id"`
		}
		if json.Unmarshal(line, &m) == nil && m.Type == "summary" && hash.MatchString(m.ID) {
			snapshot = m.ID
		}
	}
	if snapshot == "" {
		return "", errors.New("restic didn't say which backup it made")
	}
	return snapshot, nil
}

// names lists what a backup holds. Anything but files at the top is refused.
func (s *Server) names(ctx context.Context, p Place, snapshot string) ([]string, error) {
	out, err := s.ask(ctx, p, "ls", snapshot)
	if err != nil {
		return nil, err
	}
	var names []string
	for line := range bytes.Lines(out) {
		var n struct {
			Message string `json:"message_type"`
			Path    string `json:"path"`
			Type    string `json:"type"`
		}
		if err := json.Unmarshal(line, &n); err != nil {
			return nil, fmt.Errorf("%w: its files can't be listed", ErrDamaged)
		}
		if n.Message != "node" {
			continue
		}
		if n.Type != "file" || path.Dir(n.Path) != "/" {
			return nil, fmt.Errorf("%w: it holds %q, which doesn't belong there", ErrDamaged, n.Path)
		}
		names = append(names, strings.TrimPrefix(n.Path, "/"))
	}
	return names, nil
}

// read writes one file of a backup to w. restic compares each piece with its
// checksum. "restic restore" isn't used, because a prepared backup decides there
// where a file goes.
func (s *Server) read(ctx context.Context, p Place, snapshot, name string, w io.Writer, limit int64) error {
	return s.restic(ctx, p, false, "", w, limit, "dump", "--no-lock", snapshot, "/"+name)
}
