// Package dbcopy is the part of a backup that opens acasa.db. It runs as the
// user of acasad, never as root, and talks to the backup only through its input
// and output. docs/architecture/backups.md
package dbcopy

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/backup/dbcopy/store"
	"github.com/acasaorg/acasa/internal/backup/space"
	"github.com/acasaorg/acasa/internal/database"
)

// ExitNewer is how acasad ends when the database belongs to a newer acasa.
const ExitNewer = 10

// Account is somebody in a database.
type Account struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

// header is the first line that Prepare writes. The database follows.
type header struct {
	Size     int64     `json:"size"`
	Accounts []Account `json:"accounts"`
}

const maxHeader = 4 << 20

// Send writes a copy of the database to out, while acasad keeps running.
func Send(ctx context.Context, file string, out io.Writer) error {
	return inFolder(file+".backup", func(folder string) error {
		var size int64
		for _, end := range []string{"", "-wal"} {
			info, err := os.Stat(file + end)
			if err == nil {
				size += info.Size()
			} else if end == "" || !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if err := space.Need(folder, size); err != nil {
			return err
		}
		path := filepath.Join(folder, "copy")
		if err := database.CopyFile(ctx, file, path); err != nil {
			return err
		}
		return send(path, out)
	})
}

// Prepare reads a database from a backup, brings its tables up to date, checks
// it, ends its sessions and jobs, removes the admins' links to remote access
// providers, and writes the result to out. It works in a
// folder beside file, and never opens file itself. With size, only so many bytes
// are the database, and its -wal follows.
func Prepare(ctx context.Context, file string, in io.Reader, size int64, out io.Writer) error {
	return inFolder(file+".prepare", func(folder string) error {
		before, after := filepath.Join(folder, "before"), filepath.Join(folder, "after")
		main := in
		if size > 0 {
			main = io.LimitReader(in, size)
		}
		size, err := save(before, main)
		if err != nil {
			return err
		}
		if main != in {
			wal, err := save(before+"-wal", in)
			if err != nil {
				return err
			}
			size += wal
		}
		if err := space.Need(folder, 2*size); err != nil {
			return err
		}
		accounts, err := prepare(ctx, before, after)
		if err != nil {
			return err
		}
		info, err := os.Stat(after)
		if err != nil {
			return err
		}
		line, err := json.Marshal(header{info.Size(), accounts})
		if err != nil {
			return err
		}
		if _, err := out.Write(append(line, '\n')); err != nil {
			return err
		}
		return send(after, out)
	})
}

func prepare(ctx context.Context, before, after string) (accounts []Account, err error) {
	d, err := database.Open(ctx, before, db.Migrations())
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, d.Close()) }()
	if err := d.CheckAll(ctx, db.Migrations()); err != nil {
		return nil, err
	}
	err = d.Write(ctx, func(tx *sql.Tx) error {
		q := store.New(tx)
		now := sql.NullInt64{Int64: time.Now().UnixMilli(), Valid: true}
		// An old link to a remote access provider would open an admin's account
		// without the password that acasa-hostd knows, and old paired devices
		// could resurrect a phone that was revoked after the backup. The same is
		// true for the tokens of AI tools. A door could lead to whatever has that
		// port now, and it opens again when acasa-hostd says that the app runs.
		// Remote access needs a new approval, because no backup has the identity of
		// the server in its network.
		return errors.Join(
			q.EndSessions(ctx),
			q.EndDevices(ctx),
			q.EndPairingSessions(ctx),
			q.InterruptJobs(ctx, now),
			q.UnlinkAdmins(ctx),
			q.EndMCPTokens(ctx),
			q.TurnMCPOff(ctx),
			q.TurnRemoteAccessOff(ctx),
			q.CloseDoors(ctx),
		)
	})
	if err != nil {
		return nil, err
	}
	rows, err := store.New(d.Read()).ListAccounts(ctx)
	if err != nil {
		return nil, err
	}
	accounts = make([]Account, len(rows))
	for i, row := range rows {
		accounts[i] = Account(row)
	}
	return accounts, d.Copy(ctx, after) // without what was deleted
}

// Receive reads what Prepare wrote, and saves the database in a new file.
func Receive(in io.Reader, file *os.File) ([]Account, error) {
	r := bufio.NewReader(in)
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if line = append(line, part...); len(line) > maxHeader {
			return nil, errors.New("acasad sent a list of accounts that is too long")
		}
		if err == nil {
			break
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, fmt.Errorf("acasad sent no database: %w", err)
		}
	}
	var h header
	if err := json.Unmarshal(line, &h); err != nil {
		return nil, fmt.Errorf("acasad sent something else: %w", err)
	}
	if err := space.Need(file.Name(), h.Size); err != nil {
		return nil, err
	}
	n, err := io.Copy(&space.Writer{File: file}, io.LimitReader(r, h.Size+1))
	if err != nil {
		return nil, err
	}
	if n != h.Size {
		return nil, fmt.Errorf("acasad announced %d bytes and sent %d", h.Size, n)
	}
	return h.Accounts, file.Sync()
}

// inFolder gives work a new, empty folder, and deletes it afterwards. One that a
// power cut left is deleted first, because it holds password hashes.
func inFolder(folder string, work func(string) error) error {
	if !filepath.IsAbs(folder) {
		return fmt.Errorf("%s is not an absolute path", folder)
	}
	if err := os.RemoveAll(folder); err != nil {
		return err
	}
	if err := os.Mkdir(folder, 0o700); err != nil {
		return err
	}
	return errors.Join(work(folder), os.RemoveAll(folder))
}

func save(path string, in io.Reader) (int64, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // our own folder
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(&space.Writer{File: f}, in)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, errors.New("the database is empty") // SQLite would take it for a new one
	}
	return n, nil
}

func send(path string, out io.Writer) error {
	f, err := os.Open(path) //nolint:gosec // our own folder
	if err != nil {
		return err
	}
	_, err = io.Copy(out, f)
	return errors.Join(err, f.Close())
}
