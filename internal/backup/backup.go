// Package backup makes backups of acasa's own data with restic, tests them, and
// reads them back. docs/architecture/backups.md
package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/acasaorg/acasa/internal/backup/dbcopy"
	"github.com/acasaorg/acasa/internal/backup/space"
	"github.com/acasaorg/acasa/internal/platform"
	"github.com/acasaorg/acasa/internal/release"
)

// Server is what a backup needs to know about this server.
type Server struct {
	Paths   release.Paths
	Restic  string // the program
	Version string // of acasa

	busy   time.Duration // to wait for an app that is being changed
	hostd  func() (h host, hangUp func() error, err error)
	acasad func(ctx context.Context, in io.Reader, out io.Writer, args ...string) error
}

// New describes a server. programs is the folder with acasad and acasa-restic.
func New(paths release.Paths, programs, version string) *Server {
	return &Server{
		Paths: paths, Restic: filepath.Join(programs, "acasa-restic"), Version: version, busy: busyTime,
		hostd: func() (host, func() error, error) { return dial(paths.HostSocket) },
		acasad: func(ctx context.Context, in io.Reader, out io.Writer, args ...string) error {
			return platform.PipeAs(ctx, release.Account, in, out, filepath.Join(programs, "acasad"), args...)
		},
	}
}

func (s *Server) database() string { return filepath.Join(s.Paths.Core, databaseFile) }
func (s *Server) own() string      { return filepath.Join(s.Paths.Home, "backup") }
func (s *Server) work() string     { return filepath.Join(s.own(), "work") }
func (s *Server) root() string     { return filepath.Join(s.own(), "root") } // what restic sees as "/"

// ErrUpdateOpen means that an update has not finished. The version wouldn't fit
// to the data.
var ErrUpdateOpen = errors.New("an update of acasa isn't finished")

// alone runs do while no other backup runs on this server, and deletes what it
// left in its folder.
func (s *Server) alone(do func() error) (err error) {
	defer func() { err = space.Full(err) }()
	for _, folder := range []string{s.own(), s.root()} {
		if err := os.Mkdir(folder, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	unlock, err := lock(filepath.Join(s.own(), "lock"))
	if err != nil {
		return err
	}
	defer unlock()
	if err := os.RemoveAll(s.work()); err != nil { // after a power cut
		return err
	}
	if err := os.Mkdir(s.work(), 0o700); err != nil {
		return err
	}
	return errors.Join(do(), os.RemoveAll(s.work()))
}

func lock(path string) (unlock func(), err error) {
	unlock, free, err := release.Lock(path)
	if err == nil && !free {
		err = ErrBusy
	}
	return unlock, err
}

// Create makes an empty folder ready for backups, and returns its ID. It is the
// only one that does: later, an empty folder means that the disk is missing.
func (s *Server) Create(ctx context.Context, folder string, key Key) (p Place, err error) {
	p = Place{Folder: folder, Key: key}
	err = s.alone(func() error {
		if err := checkFolder(folder, s.Paths.Home); err != nil {
			return err
		}
		if empty, err := isEmpty(folder); err != nil {
			return err
		} else if !empty {
			return unusable("there is something in it already")
		}
		if err := space.Need(folder, 0); err != nil {
			return err
		}
		if err := s.restic(ctx, p, true, "", io.Discard, maxOutput, "init", "--repository-version", "2"); err != nil {
			return err
		}
		if err := forget(ctx, folder); err != nil {
			return err
		}
		p.ID, err = s.repositoryID(ctx, p)
		return err
	})
	return p, err
}

// Good is a backup that passed its test.
type Good struct {
	Snapshot string
	Set      Set
	Accounts []dbcopy.Account

	blocked map[string][]string // versions, by app
}

// Make makes a backup and tests it. Only what it returns without an error counts
// as a backup.
func (s *Server) Make(ctx context.Context, p Place) (good Good, err error) {
	err = s.alone(func() error {
		if err := s.look(ctx, p); err != nil {
			return err
		}
		// Only what a run on this server left when it was stopped.
		if err := s.restic(ctx, p, true, "", io.Discard, maxOutput, "unlock"); err != nil {
			return err
		}
		if err := removeHalfWritten(ctx, p.Folder); err != nil {
			return err
		}
		files := filepath.Join(s.work(), "set")
		set, err := s.gatherAlone(ctx, files)
		if err != nil {
			return err
		}
		names := []string{setFile}
		for _, f := range set.Files {
			names = append(names, f.Name)
		}
		last, err := s.history(p)
		if err != nil {
			last = history{} // then it needs more space than it has to
		}
		if err := space.Need(p.Folder, grows(set.Files, last.Apps)); err != nil {
			return err
		}
		watched, stop := space.Watch(ctx, p.Folder)
		snapshot, err := s.save(watched, p, files, names)
		if full := stop(); full != nil {
			err = full
		}
		if err != nil {
			return fmt.Errorf("make the backup: %w", err)
		}
		if err := forget(ctx, p.Folder); err != nil {
			return err
		}
		want, err := os.ReadFile(filepath.Join(files, setFile)) //nolint:gosec // our own path
		if err != nil {
			return err
		}
		good, err = s.test(ctx, p, snapshot, want)
		if err != nil {
			return fmt.Errorf("test the new backup: %w", err)
		}
		return nil
	})
	if err != nil {
		return Good{}, err
	}
	return good, nil
}

// nothingElse keeps every command away that changes the installation or its data.
func (s *Server) nothingElse() (unlock func(), err error) {
	unlock, err = lock(s.Paths.Alone)
	if errors.Is(err, ErrBusy) {
		return nil, errors.New("acasa is being installed, updated, restored or removed right now")
	}
	if err != nil {
		return nil, err
	}
	// Also a journal that can't be read is an open update.
	if open, err := release.OpenUpdate(s.Paths.Updater); err != nil || open != nil {
		unlock()
		return nil, errors.Join(ErrUpdateOpen, err)
	}
	return unlock, nil
}

// gatherAlone keeps installs and updates away while the set is gathered.
func (s *Server) gatherAlone(ctx context.Context, folder string) (Set, error) {
	unlock, err := s.nothingElse()
	if err != nil {
		return Set{}, err
	}
	defer unlock()
	server, err := s.serverID()
	if err != nil {
		return Set{}, err
	}
	if err := os.Mkdir(folder, 0o700); err != nil {
		return Set{}, err
	}
	return s.gather(ctx, folder, Set{Format: format, ID: rand.Text(), MadeAt: time.Now().UTC().Truncate(time.Second), Version: s.Version, Server: server})
}

// serverID is random, so that a list with backups of two servers can tell them apart.
func (s *Server) serverID() (string, error) {
	path := filepath.Join(s.own(), "server-id")
	text, err := os.ReadFile(path) //nolint:gosec // our own path
	if err == nil && len(text) > 0 {
		return strings.TrimSpace(string(text)), nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	id := rand.Text()
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) { // an empty one, after a power cut
		return "", err
	}
	_, err = writeNew(path, func(w io.Writer) error { _, err := io.WriteString(w, id+"\n"); return err })
	return id, errors.Join(err, flush(s.own()))
}

// List returns all entries, also of backups that never passed their test.
func (s *Server) List(ctx context.Context, p Place) (entries []Entry, err error) {
	err = s.alone(func() error {
		if err := s.look(ctx, p); err != nil {
			return err
		}
		entries, err = s.entries(ctx, p)
		return err
	})
	return entries, err
}

// Test reads a backup as a restore would, and compares it with its own list.
func (s *Server) Test(ctx context.Context, p Place, snapshot string) (Good, error) {
	return s.Fetch(ctx, p, snapshot, "")
}

// Fetch is Test, and leaves the database in a new file, ready for this version
// of acasa. It doesn't touch the database that acasa uses.
func (s *Server) Fetch(ctx context.Context, p Place, snapshot, to string) (good Good, err error) {
	if !hash.MatchString(snapshot) {
		return Good{}, errors.New("this is not the ID of a backup")
	}
	err = s.alone(func() error {
		if err := s.look(ctx, p); err != nil {
			return err
		}
		if good, err = s.test(ctx, p, snapshot, nil); err != nil || to == "" {
			return err
		}
		return s.handOver(to)
	})
	if err != nil {
		return Good{}, err
	}
	return good, nil
}

// handOver copies the prepared database into a new file.
func (s *Server) handOver(to string) error {
	from, err := os.Open(filepath.Join(s.work(), "restored"))
	if err != nil {
		return err
	}
	defer func() { _ = from.Close() }()
	if _, err := writeNew(to, func(w io.Writer) error { _, err := io.Copy(w, from); return err }); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			err = errors.Join(err, os.Remove(to))
		}
		return err
	}
	return flush(filepath.Dir(to))
}

// test reads every file of a backup back. want is the set.json that must be in
// it, or nil. The prepared database stays in work.
func (s *Server) test(ctx context.Context, p Place, snapshot string, want []byte) (Good, error) {
	var text bytes.Buffer
	if err := s.read(ctx, p, snapshot, setFile, &text, maxSetFile); err != nil {
		return Good{}, damaged(setFile, err)
	}
	if want != nil && !bytes.Equal(text.Bytes(), want) {
		return Good{}, fmt.Errorf("%w: it holds another set", ErrDamaged)
	}
	set, err := parseSet(text.Bytes())
	if err != nil {
		return Good{}, err
	}
	names, err := s.names(ctx, p, snapshot)
	if err != nil {
		return Good{}, damaged("its list", err)
	}
	expected := []string{setFile}
	for _, f := range set.Files {
		expected = append(expected, f.Name)
	}
	slices.Sort(names)
	slices.Sort(expected)
	if !slices.Equal(names, expected) {
		return Good{}, fmt.Errorf("%w: it holds %q instead of %q", ErrDamaged, names, expected)
	}

	back := filepath.Join(s.work(), "back")
	if err := os.Mkdir(back, 0o700); err != nil {
		return Good{}, err
	}
	for _, f := range set.Files {
		if isAppFile(f.Name) { // too large to write it once more
			got, err := s.readSum(ctx, p, snapshot, f)
			if err != nil {
				return Good{}, damaged(f.Name, err)
			}
			if got != f {
				return Good{}, fmt.Errorf("%w: %s isn't the file that was backed up", ErrDamaged, f.Name)
			}
			continue
		}
		if err := space.Need(back, f.Size); err != nil {
			return Good{}, err
		}
		got, err := writeNew(filepath.Join(back, f.Name), func(w io.Writer) error {
			return s.read(ctx, p, snapshot, f.Name, w, f.Size)
		})
		if err != nil {
			return Good{}, damaged(f.Name, err)
		}
		if got != f {
			return Good{}, fmt.Errorf("%w: %s isn't the file that was backed up", ErrDamaged, f.Name)
		}
	}
	accounts, err := s.prepare(ctx, filepath.Join(back, databaseFile), filepath.Join(s.work(), "restored"))
	if errors.Is(err, ErrNewer) {
		err = fmt.Errorf("%w: acasa %s", err, set.Version)
	}
	if err != nil {
		return Good{}, err
	}
	blocked, err := blockedIn(filepath.Join(back, seenFile))
	return Good{snapshot, set, accounts, blocked}, err
}

// readSum reads a file of a backup and says what is in it.
func (s *Server) readSum(ctx context.Context, p Place, snapshot string, f File) (File, error) {
	sum, count := sha256.New(), &counter{}
	err := s.read(ctx, p, snapshot, f.Name, io.MultiWriter(sum, count), f.Size)
	return File{f.Name, count.n, hex.EncodeToString(sum.Sum(nil))}, err
}

// damaged marks what restic couldn't read. A full disk here, a wrong key, or a
// restic that was stopped from outside is no damage.
func damaged(what string, err error) error {
	var exit *platform.Exit
	if (errors.As(err, &exit) && (exit.Code == 1 || exit.Code == 3)) || errors.Is(err, errTooLong) {
		return fmt.Errorf("%w: %s: %w", ErrDamaged, what, err)
	}
	return err
}

// prepare gives a database to acasad, which brings it up to date and checks it.
func (s *Server) prepare(ctx context.Context, from, to string) (accounts []dbcopy.Account, err error) {
	in, err := openOnly(from)
	if err != nil {
		return nil, err
	}
	defer func() { _ = in.Close() }()
	return s.prepareFrom(ctx, in, 0, to)
}

// prepareFrom does it with a database, and its -wal when size says where that begins.
func (s *Server) prepareFrom(ctx context.Context, in io.Reader, size int64, to string) (accounts []dbcopy.Account, err error) {
	args := []string{"--prepare-copy", "--database", s.database()}
	if size > 0 {
		args = append(args, "--database-size", strconv.FormatInt(size, 10))
	}
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // our own path
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, out.Close()) }()

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	r, w := io.Pipe()
	ended := make(chan error, 1)
	go func() {
		err := s.acasad(ctx, in, w, args...)
		_ = w.CloseWithError(err)
		ended <- err
	}()
	accounts, received := dbcopy.Receive(r, out)
	if received == nil {
		_, received = io.Copy(io.Discard, r) // until it has ended
	}
	_ = r.CloseWithError(received)
	if received != nil {
		stop()
	}
	err = <-ended
	if received != nil { // it has the reason, also when acasad failed first
		err = received
	}
	var exit *platform.Exit
	if errors.As(err, &exit) && exit.Code == dbcopy.ExitNewer {
		return nil, ErrNewer
	}
	if err != nil {
		return nil, fmt.Errorf("acasad can't use this database: %w", err)
	}
	return accounts, nil
}

// CheckAll reads everything in the folder. Make tests only the new backup, and
// restic's quick check doesn't notice a changed byte.
func (s *Server) CheckAll(ctx context.Context, p Place) error {
	return s.alone(func() error {
		if err := s.look(ctx, p); err != nil {
			return err
		}
		if err := forget(ctx, p.Folder); err != nil {
			return err
		}
		_, err := s.ask(ctx, p, "check", "--read-data")
		return damaged("reading everything", err)
	})
}
