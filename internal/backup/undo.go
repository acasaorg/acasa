package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/acasaorg/acasa/internal/backup/dbcopy"
	"github.com/acasaorg/acasa/internal/release"
)

// keepBefore is how long a restore can be undone. Only a person notices that it
// was the wrong backup.
const keepBefore = 30 * 24 * time.Hour

// ErrNoBefore means that there is nothing to go back to.
var ErrNoBefore = errors.New("there is no data from before a restore. It stays for 30 days, or until the next restore")

// Before describes the data from before the last restore.
func (s *Server) Before() (release.Before, error) {
	before, err := release.LoadBefore(s.Paths.BeforeRestore())
	if err != nil {
		return release.Before{}, err
	}
	if before == nil || !before.Database {
		return release.Before{}, ErrNoBefore
	}
	return *before, nil
}

// forgetBefore deletes the data from before a restore when it is old enough. Another
// restore, also one that waits for an answer, keeps it away.
func (s *Server) forgetBefore(now time.Time) error {
	unlock, err := s.nothingElse()
	if err != nil {
		return err
	}
	defer unlock()
	if err := errors.Join(release.RemoveOld(s.own()), s.forgetUnpacked()); err != nil { // after a power cut
		return err
	}
	before, err := release.LoadBefore(s.Paths.BeforeRestore())
	if err != nil || before == nil || now.Sub(before.Time) < keepBefore {
		return err
	}
	return release.Clear(s.Paths.BeforeRestore())
}

// Undo is Fetch for the data from before the last restore.
func (s *Server) Undo(ctx context.Context, to string) (accounts []dbcopy.Account, err error) {
	err = s.alone(func() error {
		old := filepath.Join(s.Paths.BeforeRestore(), databaseFile)
		// acasad stopped while it wrote, if this has something in it. SQLite
		// needs it then, and our database never has the other kind.
		if size, err := sizeOf(old + "-journal"); err != nil || size > 0 {
			return errors.Join(err, errors.New("the database from before the restore isn't complete"))
		}
		size, err := sizeOf(old + "-wal")
		if err != nil {
			return err
		}
		file, err := openNormal(old)
		if err != nil {
			return err
		}
		defer func() { _ = file.Close() }()
		var in io.Reader = file
		end := int64(0)
		if size > 0 {
			wal, err := openNormal(old + "-wal")
			if err != nil {
				return err
			}
			defer func() { _ = wal.Close() }()
			info, err := file.Stat()
			if err != nil {
				return err
			}
			in, end = io.MultiReader(file, wal), info.Size()
		}
		if accounts, err = s.prepareFrom(ctx, in, end, filepath.Join(s.work(), "restored")); err != nil {
			return err
		}
		return s.handOver(to)
	})
	return accounts, err
}

func sizeOf(path string) (int64, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// openNormal refuses what acasad could have put there to make root read another
// file.
func openNormal(path string) (*os.File, error) {
	f, err := openOnly(path)
	if err != nil {
		return nil, err
	}
	var info unix.Stat_t
	err = unix.Fstat(int(f.Fd()), &info) //nolint:gosec // a file number always fits
	if err == nil && (info.Mode&unix.S_IFMT != unix.S_IFREG || info.Nlink != 1) {
		err = fmt.Errorf("%s is not a normal file", path)
	}
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

// Accounts returns who has an account now.
func (s *Server) Accounts(ctx context.Context) (accounts []dbcopy.Account, err error) {
	err = s.alone(func() error {
		copied := filepath.Join(s.work(), "now")
		if _, err := writeNew(copied, func(w io.Writer) error {
			return s.acasad(ctx, nil, w, "--send-copy", "--database", s.database())
		}); err != nil {
			return err
		}
		accounts, err = s.prepare(ctx, copied, filepath.Join(s.work(), "restored"))
		return err
	})
	return accounts, err
}
