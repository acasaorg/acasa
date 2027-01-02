package updates

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/acasaorg/acasa/internal/release"
)

// A restore gives other data to the version that is installed. It only moves
// files, so the data from before is never read or copied, and a damaged one comes
// back as it was. Steps and reasons: docs/design/2027-01-02-restore-in-the-updater.md.

// besides are the files that SQLite may have next to the database. They belong to
// it, except for -shm, which it makes again.
var besides = []string{"-wal", "-journal"}

// setup is the other half of the admins: the code for a server without an owner.
const setup = "setup.json"

// admins are the files of acasa-hostd that a restore can replace, and whether they
// were there before.
func admins(had release.Restore) map[string]bool {
	if !had.NewState {
		return nil
	}
	return map[string]bool{state: had.HadState, setup: had.HadSetup}
}

func (u Updater) runRestore(ctx context.Context, j *release.Journal) error {
	if j.Step != release.Asked {
		return u.finishRestore(ctx, interrupted(*j), true)
	}
	if err := u.forwardRestore(ctx, j); err != nil {
		if ctx.Err() != nil {
			return err // the server is shutting down. Recover goes back at its next start
		}
		slog.Error("the restore didn't work, going back", "error", err)
		j.Reason = oneLine(err.Error())
	}
	return u.finishRestore(ctx, *j, true)
}

func (u Updater) forwardRestore(ctx context.Context, j *release.Journal) error {
	p := u.Paths
	units, err := release.UnitsOf(p.Release(j.To))
	if err != nil {
		return err
	}
	kept := filepath.Dir(p.BeforeRestore())
	if err := oneDisk(p.Core, p.Hostd, p.Updater, kept); err != nil {
		return err
	}
	if err := normalFile(filepath.Join(p.Incoming(), database)); err != nil {
		return fmt.Errorf("the restored database: %w", err)
	}
	port, err := freePort(ctx)
	if err != nil {
		return err
	}
	before, err := u.stateBefore(ctx)
	if err != nil {
		slog.Warn("nobody knows what the admins were before", "error", err)
		before = stateDamaged
	}
	after := j.Restore.Admins
	if after == "" {
		after = before
	}
	// Whatever is there later comes back, so nothing of an earlier restore may be.
	if err := release.Clear(p.Aside()); err != nil {
		return err
	}
	if err := os.Mkdir(p.Aside(), 0o700); err != nil {
		return err
	}
	if err := release.Flush(p.Updater); err != nil {
		return err
	}

	next := *j.Restore
	next.Before = before
	j.Restore = &next
	if err := u.step(j, release.Copy); err != nil {
		return err
	}
	if err := u.System.Stop(ctx, release.ToStop(units.All())...); err != nil {
		return err
	}
	if err := release.Reserve(filepath.Join(p.Updater, reserve), u.Reserve); err != nil {
		return err
	}
	had := next
	if had.HadDatabase, err = exists(filepath.Join(p.Core, database)); err != nil {
		return err
	}
	if had.HadState, err = exists(filepath.Join(p.Hostd, state)); err != nil {
		return err
	}
	if had.HadSetup, err = exists(filepath.Join(p.Hostd, setup)); err != nil {
		return err
	}
	if err := u.moveAside(had); err != nil {
		return err
	}

	// Until the data has proved itself, nobody can visit acasa. So nobody loses a
	// change when it goes back.
	if err := p.OnlyHere(port); err != nil {
		return err
	}
	if err := u.System.Reload(ctx); err != nil {
		return err
	}
	j.Restore = &had
	if err := u.step(j, release.Switch); err != nil {
		// It can be on the disk already, and only the flush failed. Everything from
		// before is aside, so going back from this step is right in both cases.
		j.Step = release.Switch
		return err
	}
	if err := u.moveIn(had); err != nil {
		return err
	}
	if err := u.System.Start(ctx, units.Starting()...); err != nil {
		return err
	}
	if err := u.System.Works(ctx, j.To, after, port, units.Starting()); err != nil {
		return err
	}
	return u.step(j, release.Keep)
}

func normalFile(path string) error {
	var info unix.Stat_t
	if err := unix.Lstat(path, &info); err != nil {
		return err
	}
	if info.Mode&unix.S_IFMT != unix.S_IFREG || info.Nlink != 1 || info.Size == 0 {
		return errors.New("it is not a normal file")
	}
	return nil
}

// move puts a file or folder in a place where nothing is, if it is there at all.
func move(from, to string) error {
	if there, err := exists(from); err != nil || !there {
		return err
	}
	if there, err := exists(to); err != nil {
		return err
	} else if there {
		return fmt.Errorf("%s is in the way", to)
	}
	return release.Replace(from, to)
}

// moveAside takes the data from before away. Nothing new is there yet, so a
// power cut in the middle needs only the same moves back.
func (u Updater) moveAside(had release.Restore) error {
	p := u.Paths
	for _, end := range append([]string{""}, besides...) {
		if err := move(filepath.Join(p.Core, database+end), filepath.Join(p.Aside(), database+end)); err != nil {
			return err
		}
	}
	for name := range admins(had) {
		if err := move(filepath.Join(p.Hostd, name), filepath.Join(p.Aside(), name)); err != nil {
			return err
		}
	}
	return release.Flush(p.Home, p.Updater)
}

// moveIn puts the new data in its place.
func (u Updater) moveIn(had release.Restore) error {
	p := u.Paths
	if err := release.Clear(filepath.Join(p.Core, database+"-shm")); err != nil {
		return err
	}
	// The database last: without it, acasad would begin with an empty one, but it
	// doesn't start before this has ended or gone back.
	for _, end := range append(append([]string{}, besides...), "") {
		if err := move(filepath.Join(p.Incoming(), database+end), filepath.Join(p.Core, database+end)); err != nil {
			return err
		}
	}
	for name := range admins(had) {
		if err := move(filepath.Join(p.Incoming(), name), filepath.Join(p.Hostd, name)); err != nil {
			return err
		}
	}
	return release.Flush(p.Home, p.Updater)
}

// finishRestore ends a restore from any step, as finish does for an update.
func (u Updater) finishRestore(ctx context.Context, j release.Journal, start bool) error {
	p := u.Paths
	units, err := release.UnitsOf(p.Release(j.To))
	if err != nil {
		return err
	}
	switch j.Step {
	case release.Asked, release.Undone: // the data from before is there
	case release.Copy:
		if start {
			if err := u.System.Stop(ctx, release.ToStop(units.All())...); err != nil {
				return err
			}
		}
		if err := u.putBack(); err != nil {
			return err
		}
	case release.Switch, release.Undo:
		if err := u.undoRestore(ctx, &j, start, units); err != nil {
			return err
		}
	case release.Keep:
		return u.keepRestore(ctx, j, start)
	default:
		return fmt.Errorf("the journal has the unknown step %q, so nothing changes", j.Step)
	}
	if err := release.Remove(p.Private); err != nil {
		return err
	}
	u.removeCopies()
	warn("the restored data stays", release.RemoveAll(p.Incoming()))
	warn("a folder stays", release.RemoveEmpty(p.Aside()))
	u.sweep()
	u.end(j, false)
	var startErr error
	if start {
		if err := u.System.Reload(ctx); err != nil {
			return err
		}
		startErr = u.System.Start(ctx, u.ours(units)...)
	}
	warn("can't flush the disk", release.Flush(p.Home, p.Updater))
	closeErr := j.Close(p.Updater)
	if !start {
		warn("the restore stays open until the next start of the server", closeErr)
		return nil
	}
	return errors.Join(startErr, closeErr)
}

// putBack moves everything from aside to its place, where nothing is. What is
// missing there is in its place already. The database goes first: when it has gone,
// nobody deletes what is next to it any more.
func (u Updater) putBack() error {
	p := u.Paths
	for _, end := range append([]string{""}, besides...) {
		if err := move(filepath.Join(p.Aside(), database+end), filepath.Join(p.Core, database+end)); err != nil {
			return err
		}
	}
	for _, name := range []string{state, setup} {
		if err := move(filepath.Join(p.Aside(), name), filepath.Join(p.Hostd, name)); err != nil {
			return err
		}
	}
	return release.Flush(p.Home, p.Updater)
}

func (u Updater) undoRestore(ctx context.Context, j *release.Journal, running bool, units release.Units) error {
	p, had := u.Paths, *j.Restore
	if running {
		if err := u.System.Stop(ctx, release.ToStop(units.All())...); err != nil {
			return err
		}
	}
	oldDatabase := filepath.Join(p.Aside(), database)
	if j.Step == release.Switch {
		// From the next step on, a missing one means that it is in its place.
		must := map[string]bool{oldDatabase: had.HadDatabase}
		for name, was := range admins(had) {
			must[filepath.Join(p.Aside(), name)] = was
		}
		for path, must := range must {
			if there, err := exists(path); err != nil {
				return err
			} else if must && !there {
				return fmt.Errorf("the data from before the restore is lost, so nothing changes: %s is missing", path)
			}
		}
	}
	if err := release.RemoveAll(filepath.Join(p.Updater, reserve)); err != nil {
		return err
	}
	if err := release.Flush(p.Updater); err != nil {
		return err
	}
	if err := u.step(j, release.Undo); err != nil {
		return err
	}

	there, err := exists(oldDatabase)
	if err != nil {
		return err
	}
	if there || !had.HadDatabase {
		// Beside the old database, SQLite would write the changes in the first file
		// into it.
		for _, end := range []string{"-wal", "-shm", "-journal", ""} {
			if err := release.Clear(filepath.Join(p.Core, database+end)); err != nil {
				return err
			}
			if err := release.Flush(p.Core); err != nil { // in this order, also on the disk
				return err
			}
		}
	}
	for name, was := range admins(had) {
		if there, err = exists(filepath.Join(p.Aside(), name)); err != nil {
			return err
		}
		if there || !was {
			if err := release.RemoveAll(filepath.Join(p.Hostd, name)); err != nil {
				return err
			}
		}
	}
	if err := u.putBack(); err != nil {
		return err
	}
	return u.step(j, release.Undone)
}

// keepRestore ends a restore that worked. The journal stays until the data from
// before is where --undo finds it.
func (u Updater) keepRestore(ctx context.Context, j release.Journal, start bool) error {
	p := u.Paths
	u.removeCopies()
	u.end(j, true)
	var startErr error
	if start {
		startErr = u.open(ctx, j.To)
		if ctx.Err() != nil {
			return startErr
		}
	} else if err := release.Remove(p.Private); err != nil {
		return err
	}
	keepErr := u.keepAside(j)
	if keepErr == nil {
		warn("a part of the restored data stays", release.RemoveAll(p.Incoming()))
		u.sweep()
		keepErr = errors.Join(release.Flush(p.Home, p.Updater), j.Close(p.Updater))
	}
	if !start {
		// The new data has proved itself, so acasa starts in any case.
		warn("the restore stays open until the next start of the server", keepErr)
		return nil
	}
	return errors.Join(startErr, keepErr)
}

// sweep deletes what a power cut left while an older copy was being deleted. It has
// passwords in it, as hashes.
func (u Updater) sweep() {
	warn("an old copy stays", release.RemoveOld(u.Paths.Updater, filepath.Dir(u.Paths.BeforeRestore())))
}

// keepAside replaces the data from before the last restore by that from before
// this one.
func (u Updater) keepAside(j release.Journal) error {
	p := u.Paths
	if there, err := exists(p.Aside()); err != nil || !there { // an earlier run has moved it
		return err
	}
	had := j.Restore
	about := release.Before{Time: u.Now().UTC(), Version: j.From, Admins: had.Before, Database: had.HadDatabase, State: had.NewState && had.HadState}
	if err := about.Save(p.Aside()); err != nil {
		return err
	}
	// acasad could write into it once, so it can be anything.
	if err := release.Clear(p.BeforeRestore()); err != nil {
		return err
	}
	return release.Replace(p.Aside(), p.BeforeRestore())
}
