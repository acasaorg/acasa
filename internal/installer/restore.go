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
	"time"

	"golang.org/x/sys/unix"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/hostd"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/release"
)

// Restore is one run of the command that gives acasa other data. While it is
// open, nobody installs or updates acasa.
type Restore struct {
	id     string
	from   string
	unlock func()
	out    say

	admins  []string // who may prove something now
	waiting bool     // or the server waits for its owner
	kept    []string // who could before the last restore, when that replaced the admins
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
	r = &Restore{id: rand.Text(), from: s.Version, unlock: unlock, out: sayTo(out)}
	r.admins, r.waiting = hostd.Admins(at.Hostd)
	r.kept, _ = hostd.Admins(at.BeforeRestore())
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

// ID is how acasa-hostd finds the result of this restore.
func (r *Restore) ID() string { return r.id }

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
	case before != nil && before.State && len(r.kept) > 0: // never credentials that were lost or damaged then
		return Return
	case r.waiting:
		return NewCode
	case slices.ContainsFunc(r.admins, func(id string) bool { return slices.Contains(restored, id) }):
		return Stay
	}
	return Leave
}

// ErrRestored means that the data is there, and something after that didn't work.
var ErrRestored = errors.New("the data is restored")

// Run replaces the data of acasa. tell gets the setup code when the server will wait
// for its owner. That is before anything changes, because the updater finishes also
// when nobody reads what this command says any more.
func (r *Restore) Run(ctx context.Context, admins Admins, tell func(code string)) error {
	if err := giveTo(release.Account, r.Database()); err != nil {
		return err
	}
	j := release.Journal{ID: r.id, From: r.from, To: r.from, Step: release.Asked, Restore: &release.Restore{}}
	kept := ""
	switch admins {
	case Stay:
	case NewCode, Leave:
		j.Restore.NewState, j.Restore.Admins = true, waitingForOwner
	case Return:
		j.Restore.NewState, j.Restore.Admins = true, "ready"
		kept = filepath.Join(at.BeforeRestore(), "state")
	}
	if err := j.Save(at.Updater); err != nil {
		return errors.Join(err, j.Forget(at))
	}
	code, err := r.prepareAdmins(ctx, j, kept)
	if err != nil {
		return errors.Join(err, j.Forget(at))
	}
	if code != "" {
		tell(code)
	}
	r.out("Restoring. acasa can't be reached for some seconds")
	return r.hand(ctx, j)
}

const waitingForOwner = "waiting" // as acasad says it

func (r *Restore) prepareAdmins(ctx context.Context, j release.Journal, kept string) (code string, err error) {
	// acasa-hostd changes no admin after it has seen the journal. It may have looked
	// just before, and answers when it is done with that.
	if err := settled(ctx); err != nil {
		return "", err
	}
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

func settled(ctx context.Context) error {
	conn, err := grpc.NewClient("unix:"+at.HostSocket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err = hostdv1.NewHostServiceClient(conn).GetStatus(ctx, &hostdv1.GetStatusRequest{})
	if status.Code(err) == codes.Unavailable { // it doesn't run, so it changes nothing
		return nil
	}
	return err
}

func (r *Restore) hand(ctx context.Context, j release.Journal) error {
	if err := startUpdater(context.WithoutCancel(ctx), j); err != nil {
		return err
	}
	result, err := follow(ctx, j.ID)
	if err != nil {
		return err
	}
	if !result.Worked {
		return fmt.Errorf("the restore didn't work, so the data from before is back. Why: %s", result.Reason)
	}
	if err := whetherItRuns(ctx); err != nil {
		return fmt.Errorf("%w, but %w", ErrRestored, err)
	}
	return nil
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
