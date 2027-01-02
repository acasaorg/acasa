package installer

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"

	"golang.org/x/sys/unix"

	"github.com/acasaorg/acasa/internal/hostd"
	"github.com/acasaorg/acasa/internal/release"
)

// Restore is one run of the command that gives acasa other data. While it is
// open, nobody installs or updates acasa.
type Restore struct {
	from   string
	unlock func()
	out    say

	admins  []string // who may prove something now
	waiting bool     // or the server waits for its owner
}

// BeginRestore looks whether a restore may start now. Nothing changes before Run.
func BeginRestore(ctx context.Context, out io.Writer) (r *Restore, err error) {
	unix.Umask(0o022)
	unlock, err := alone()
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			unlock()
		}
	}()
	if err := errors.Join(forgetUnstarted(ctx), noOpenUpdate()); err != nil {
		return nil, err
	}
	s, err := at.LoadState()
	if err != nil {
		return nil, err
	}
	if !s.Finished {
		return nil, errors.New("acasa isn't installed completely. Run the installer again")
	}
	if err := at.RemoveLeftovers(s.Version); err != nil {
		return nil, err
	}
	if err := os.Mkdir(at.Incoming(), 0o700); err != nil {
		return nil, err
	}
	r = &Restore{from: s.Version, unlock: unlock, out: sayTo(out)}
	r.admins, r.waiting = hostd.Admins(at.Hostd)
	return r, nil
}

// Close deletes what Run didn't use.
func (r *Restore) Close() error {
	defer r.unlock()
	if j, err := release.OpenUpdate(at.Updater); err != nil || j != nil {
		return nil //nolint:nilerr // it belongs to the updater now, or nobody knows
	}
	return release.RemoveAll(at.Incoming())
}

// Database is where the restored database has to be before Run.
func (r *Restore) Database() string { return filepath.Join(at.Incoming(), "acasa.db") }

// Admins is who may be an admin after the restore.
type Admins int

// What can happen to the admins.
const (
	Stay    Admins = iota // the ones of now
	NewCode               // the server still waits for its owner, and gets a new code
	Leave                 // none of them is in the restored data, so it waits for its owner
	Return                // the ones from before an earlier restore
)

// Plan says what happens to the admins. restored are the admins in the restored
// data. before is there when an earlier restore is undone.
func (r *Restore) Plan(restored []string, before *release.Before) Admins {
	switch {
	case before != nil && before.State && before.Admins != waitingForOwner:
		return Return
	case r.waiting:
		return NewCode
	case slices.ContainsFunc(r.admins, func(id string) bool { return slices.Contains(restored, id) }):
		return Stay
	}
	return Leave
}

// Run replaces the data of acasa, and returns a setup code when the server waits
// for its owner afterwards. With an error, the code counts only if the updater
// still finishes by itself.
func (r *Restore) Run(ctx context.Context, admins Admins, before *release.Before) (code string, err error) {
	if err := giveTo(release.Account, r.Database()); err != nil {
		return "", err
	}
	j := release.Journal{ID: rand.Text(), From: r.from, To: r.from, Step: release.Asked, Restore: &release.Restore{}}
	kept := ""
	switch admins {
	case Stay:
	case NewCode, Leave:
		j.Restore.NewState, j.Restore.Admins = true, waitingForOwner
	case Return:
		j.Restore.NewState, j.Restore.Admins = true, before.Admins
		kept = filepath.Join(at.BeforeRestore(), "state")
	}
	if err := j.Save(at.Updater); err != nil {
		return "", errors.Join(err, j.Forget(at))
	}
	// From here on, acasa-hostd changes no admin any more.
	if code, err = r.prepareAdmins(j, kept); err != nil {
		return "", errors.Join(err, j.Forget(at))
	}
	r.out("Restoring. acasa can't be reached for some seconds")
	return r.hand(ctx, j, code)
}

const waitingForOwner = "waiting" // as acasad says it

func (r *Restore) prepareAdmins(j release.Journal, kept string) (code string, err error) {
	if now, waiting := hostd.Admins(at.Hostd); waiting != r.waiting || !slices.Equal(now, r.admins) {
		return "", errors.New("somebody has just changed the admins, so nothing else changes. Start again")
	}
	if j.Restore.NewState {
		if code, err = hostd.StateForRestore(at.Hostd, kept, at.Incoming()); err != nil {
			return "", err
		}
	}
	return code, release.Flush(at.Updater)
}

func (r *Restore) hand(ctx context.Context, j release.Journal, code string) (string, error) {
	if err := startUpdater(context.WithoutCancel(ctx), j); err != nil {
		if stillOpen() {
			return code, err
		}
		return "", err
	}
	result, err := follow(ctx, j.ID)
	if err != nil {
		return code, err
	}
	if !result.Worked {
		return "", fmt.Errorf("the restore didn't work, so the data from before is back. Why: %s", result.Reason)
	}
	return code, whetherItRuns(ctx)
}

func giveTo(account, path string) error {
	u, err := user.Lookup(account)
	if err != nil {
		return err
	}
	uid, uidErr := strconv.Atoi(u.Uid)
	gid, gidErr := strconv.Atoi(u.Gid)
	if err := errors.Join(uidErr, gidErr); err != nil {
		return err
	}
	return os.Chown(path, uid, gid)
}
