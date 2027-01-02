// Package updates replaces acasa with a newer version, and brings the old one
// back with its data when the new one doesn't work. Every step and its reason is
// in docs/design/2026-12-24-self-update.md.
package updates

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/acasaorg/acasa/internal/release"
)

// System is what the updater needs from Linux. Tests pretend it.
type System interface {
	Stop(ctx context.Context, units ...string) error
	Start(ctx context.Context, units ...string) error
	Enable(ctx context.Context, units ...string) error
	Disable(ctx context.Context, units ...string) error
	Reload(ctx context.Context) error
	// StartLater doesn't wait, for units that wait for the updater themselves.
	StartLater(ctx context.Context, units ...string) error
	// Version asks a program for its name and version.
	Version(ctx context.Context, program string) (string, error)
	// State is what acasa-hostd says about the admins, through acasad.
	State(ctx context.Context, port int) (string, error)
	// CopyDatabase runs a program as the user of acasad.
	CopyDatabase(ctx context.Context, acasad, database, to string) error
	// Works watches a version that has just started. It must still know the admins.
	Works(ctx context.Context, version, state string, port int, units []string) error
}

// Updater is one run of acasa-updater.
type Updater struct {
	Paths   release.Paths
	System  System
	Now     func() time.Time
	Reserve int64
}

const (
	database = "acasa.db"
	fresh    = "acasa.db.new" // the copy, until acasad has finished it
	state    = "state"        // the only folder of acasa-hostd that goes back
	reserve  = ".acasa-reserve"
)

// Reserve is the space that an update keeps free. Going back writes a few small
// files, also when the disk is full, so it first deletes files of this size.
const Reserve = 4 << 20

// Run carries out the update that waits in the journal. When an earlier run was
// interrupted, it goes back.
func (u Updater) Run(ctx context.Context) error {
	unlock, free, err := release.Lock(u.Paths.Lock) // so Recover knows that an update runs
	if err != nil {
		return err
	}
	if !free {
		return errors.New("another update is running")
	}
	defer unlock()
	j, err := release.OpenUpdate(u.Paths.Updater)
	if err != nil || j == nil {
		return err
	}
	if j.Restore != nil {
		return u.runRestore(ctx, j)
	}
	if j.Step != release.Asked {
		return u.finish(ctx, interrupted(*j), true)
	}
	if err := u.forward(ctx, j); err != nil {
		if ctx.Err() != nil {
			return err // the server is shutting down. Recover goes back at its next start
		}
		slog.Error("the update didn't work, going back", "version", j.To, "error", err)
		j.Reason = oneLine(err.Error())
		return u.finish(ctx, *j, true)
	}
	return u.finish(ctx, *j, true)
}

// Recover repairs the files at the start of the server, before the other
// programs. It never waits for them, because they wait for it.
func (u Updater) Recover(ctx context.Context) error {
	unlock, free, err := release.Lock(u.Paths.Lock)
	if err != nil || !free {
		return err // an update is running, and starts acasa itself
	}
	defer unlock()
	j, err := release.OpenUpdate(u.Paths.Updater)
	if err != nil || j == nil {
		return err
	}
	if j.Restore != nil {
		slog.Info("a restore was interrupted", "step", j.Step)
		return u.finishRestore(ctx, interrupted(*j), false)
	}
	slog.Info("an update was interrupted", "version", j.To, "step", j.Step)
	return u.finish(ctx, interrupted(*j), false)
}

func interrupted(j release.Journal) release.Journal {
	if j.Reason == "" && j.Step != release.Keep {
		j.Reason = "it was interrupted"
	}
	return j
}

func (u Updater) forward(ctx context.Context, j *release.Journal) error {
	p := u.Paths
	from, to := p.Release(j.From), p.Release(j.To)
	oldUnits, err := release.UnitsOf(from)
	if err != nil {
		return err
	}
	units, err := release.UnitsOf(to)
	if err != nil {
		return err
	}
	// The command has looked already. This is for a file that came since.
	if foreign, err := p.ForeignUnits(from, to); err != nil {
		return err
	} else if len(foreign) > 0 {
		return fmt.Errorf("this belongs to another service: %s", strings.Join(foreign, ", "))
	}
	if err := oneDisk(p.Core, p.Hostd, p.Updater); err != nil {
		return err
	}
	port, err := freePort(ctx)
	if err != nil {
		return err
	}
	before, err := u.stateBefore(ctx)
	if err != nil {
		return err
	}
	// Now, because acasa still runs, and nothing has to go back yet.
	if err := u.tryUpdater(ctx, j.To); err != nil {
		return fmt.Errorf("the updater of %s doesn't work: %w", j.To, err)
	}

	if err := u.step(j, release.Copy); err != nil {
		return err
	}
	if err := u.System.Stop(ctx, release.ToStop(oldUnits.All())...); err != nil {
		return err
	}
	if err := u.copyData(ctx, filepath.Join(from, "bin/acasad")); err != nil {
		return err
	}

	// Until it has proved itself, nobody can visit the new version. So nobody
	// loses a change when it goes back.
	if err := p.OnlyHere(port); err != nil {
		return err
	}
	if err := u.System.Reload(ctx); err != nil {
		return err
	}
	if err := u.step(j, release.Switch); err != nil {
		return err
	}
	if err := u.use(ctx, j.To, j.From); err != nil {
		return err
	}
	if err := u.System.Start(ctx, units.Starting()...); err != nil {
		return err
	}
	if err := u.System.Works(ctx, j.To, before, port, units.Starting()); err != nil {
		return err
	}
	return u.step(j, release.Keep)
}

// copyData copies everything that goes back. acasad copies its database itself,
// without root rights, and only root can reach the copy afterwards. So neither a
// mistake in the new version nor somebody who has taken it over can touch it.
func (u Updater) copyData(ctx context.Context, acasad string) error {
	p := u.Paths
	made, safe := filepath.Join(p.Core, fresh), filepath.Join(p.Updater, database)
	if err := release.Clear(made); err != nil {
		return err
	}
	if err := u.System.CopyDatabase(ctx, acasad, filepath.Join(p.Core, database), made); err != nil {
		return err
	}
	if err := release.Replace(made, safe); err != nil {
		return err
	}
	var info unix.Stat_t
	if err := unix.Lstat(safe, &info); err != nil {
		return err
	}
	if info.Mode&unix.S_IFMT != unix.S_IFREG || info.Nlink != 1 || info.Size == 0 {
		return errors.New("the copy of the database is not a normal file")
	}
	if err := release.CopyFolder(filepath.Join(p.Hostd, state), filepath.Join(p.Updater, state)); err != nil {
		return err
	}
	for _, folder := range []string{p.Updater, p.Units} {
		if err := release.Reserve(filepath.Join(folder, reserve), u.Reserve); err != nil {
			return err
		}
	}
	return release.Flush(p.Home, p.Updater, p.Units)
}

// oneDisk makes sure that the copies can be moved back.
func oneDisk(folders ...string) error {
	var first uint64
	for i, folder := range folders {
		var info unix.Stat_t
		if err := unix.Lstat(folder, &info); err != nil {
			return err
		}
		if i == 0 {
			first = info.Dev
		} else if info.Dev != first {
			return fmt.Errorf("%s is on another disk or subvolume than %s", folder, folders[0])
		}
	}
	return nil
}

func freePort(ctx context.Context) (int, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	address, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		return 0, errors.Join(errors.New("no port"), ln.Close())
	}
	return address.Port, ln.Close()
}

func (u Updater) step(j *release.Journal, step release.Step) error {
	next := *j
	next.Step = step
	if err := next.Save(u.Paths.Updater); err != nil {
		return err
	}
	*j = next
	return nil
}

// finish ends an update from any step. Everything in it can run again after
// another crash. With start, the programs run afterwards.
//
// The disk can be full, so it first deletes what nobody needs any more. After
// that, only what acasa can't run without may stop it.
func (u Updater) finish(ctx context.Context, j release.Journal, start bool) error {
	p := u.Paths
	switch j.Step {
	case release.Asked, release.Copy, release.Undone: // the old version is there
		if err := release.Remove(p.Private); err != nil {
			return err
		}
		if start {
			if err := u.System.Reload(ctx); err != nil {
				return err
			}
		}
	case release.Switch, release.Undo:
		if err := u.goBack(ctx, &j, start); err != nil {
			return err
		}
	case release.Keep:
		return u.keep(ctx, j, start)
	default:
		return fmt.Errorf("the journal has the unknown step %q, so nothing changes", j.Step)
	}
	u.removeCopies()
	u.end(j, false)
	u.clearCore()
	units, err := release.UnitsOf(p.Release(j.From))
	if err != nil {
		return err
	}
	var startErr error
	if start {
		// Its files are as before. So if it doesn't start, no updater can help.
		startErr = u.System.Start(ctx, u.ours(units)...)
	} else {
		u.startLater(ctx, units)
	}
	for _, path := range []string{p.Release(j.To), release.Staged(p.Release(j.To))} {
		warn("a part of the new version stays", release.RemoveAll(path))
	}
	warn("can't flush the disk", release.Flush(p.Home, p.Updater))
	closeErr := j.Close(p.Updater)
	if !start {
		warn("the update stays open until the next start of the server", closeErr)
		return nil
	}
	return errors.Join(startErr, closeErr)
}

// startLater is for units that weren't there when the server started, because the
// other version doesn't have them. systemd adds nothing to a start that is
// already going on.
func (u Updater) startLater(ctx context.Context, units release.Units) {
	warn("a unit starts only with the next start of the server", u.System.StartLater(ctx, u.ours(units)...))
}

// ours returns what starts with the server, without the files of somebody else
// that came in the middle of the update.
func (u Updater) ours(units release.Units) []string {
	return slices.DeleteFunc(units.Starting(), func(unit string) bool {
		ours, err := release.IsOurs(filepath.Join(u.Paths.Units, unit))
		return err == nil && !ours
	})
}

func warn(what string, err error) {
	if err != nil {
		slog.Warn(what, "error", err)
	}
}

// clearCore deletes half a copy while acasad is stopped. If acasad ran, it could
// put something else there at the same time. Nothing waits for this.
func (u Updater) clearCore() {
	for _, name := range []string{fresh, fresh + "-journal"} {
		if err := release.Clear(filepath.Join(u.Paths.Core, name)); err != nil {
			slog.Warn("half a copy of the database stays", "error", err)
		}
	}
}

// removeCopies also frees the reserves. A copy that stays does no harm: the next
// update replaces it.
func (u Updater) removeCopies() {
	p := u.Paths
	for _, folder := range []string{p.Updater, p.Units} {
		warn("a reserve stays", release.RemoveAll(filepath.Join(folder, reserve)))
	}
	// It came from acasad, so it can be anything.
	warn("the copy of the database stays", release.Clear(filepath.Join(p.Updater, database)))
	warn("the copy of the admins stays", release.RemoveAll(filepath.Join(p.Updater, state)))
	for _, unit := range []string{release.RecoverUnit, release.UpdateUnit} {
		warn("a unit of the trial stays until the next start", release.Remove(filepath.Join(p.Runtime, trialName(unit))))
	}
	warn("a file that was left over stays", release.RemoveNewFiles(p.Home, p.Releases, p.Updater, p.Units, filepath.Dir(p.PortFile)))
}

func (u Updater) goBack(ctx context.Context, j *release.Journal, running bool) error {
	p := u.Paths
	savedDatabase, savedState := filepath.Join(p.Updater, database), filepath.Join(p.Updater, state)
	if err := release.Whole(p.Release(j.From)); err != nil {
		return fmt.Errorf("acasa %s isn't there any more, so nothing changes: %w", j.From, err)
	}
	if running { // before anything else, because the new version could be what fills the disk
		if err := u.stopAll(ctx, j.From, j.To); err != nil {
			return err
		}
	}
	if j.Step == release.Switch {
		// From the next step on, a missing copy means that it is in its place.
		for _, path := range []string{savedDatabase, savedState} {
			if _, err := os.Lstat(path); err != nil {
				return fmt.Errorf("a copy is lost, so nothing changes: %w", err)
			}
		}
	}
	for _, folder := range []string{p.Updater, p.Units} {
		if err := release.RemoveAll(filepath.Join(folder, reserve)); err != nil {
			return err
		}
	}
	if err := release.Flush(p.Updater); err != nil {
		return err
	}
	if err := u.step(j, release.Undo); err != nil {
		return err
	}
	if there, err := exists(savedDatabase); err != nil {
		return err
	} else if there {
		// The new version's changes are in the first file. Beside the old
		// database, SQLite would write them into it. The others follow, because
		// anything could be in their place.
		for _, end := range []string{"-wal", "-shm", "-journal", ""} {
			if err := release.Clear(filepath.Join(p.Core, database+end)); err != nil {
				return err
			}
			if err := release.Flush(p.Core); err != nil { // in this order, also on the disk
				return err
			}
		}
		if err := release.Replace(savedDatabase, filepath.Join(p.Core, database)); err != nil {
			return err
		}
	}
	if there, err := exists(savedState); err != nil {
		return err
	} else if there {
		if err := release.RemoveAll(filepath.Join(p.Hostd, state)); err != nil {
			return err
		}
		if err := release.Replace(savedState, filepath.Join(p.Hostd, state)); err != nil {
			return err
		}
	}
	if err := release.Remove(p.Private); err != nil {
		return err
	}
	if err := u.use(ctx, j.From, j.To); err != nil {
		return err
	}
	u.end(*j, false)
	return u.step(j, release.Undone)
}

func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (u Updater) stopAll(ctx context.Context, versions ...string) error {
	var all []string
	for _, version := range versions {
		units, err := release.UnitsOf(u.Paths.Release(version))
		if err != nil {
			return err
		}
		for _, unit := range units.All() {
			if _, err := os.Lstat(filepath.Join(u.Paths.Units, unit)); err == nil && !slices.Contains(all, unit) {
				all = append(all, unit)
			}
		}
	}
	return u.System.Stop(ctx, release.ToStop(all)...)
}

// use makes one version the one that runs, and removes what only the other has.
func (u Updater) use(ctx context.Context, version, other string) error {
	p := u.Paths
	units, err := release.UnitsOf(p.Release(version))
	if err != nil {
		return err
	}
	others, err := release.UnitsOf(p.Release(other))
	if err != nil {
		return err
	}
	if err := p.SaveState(release.State{Version: version, Finished: true}); err != nil {
		return err
	}
	if err := release.Link(version, p.Current); err != nil {
		return err
	}
	for _, unit := range others.All() {
		path := filepath.Join(p.Units, unit)
		if there, err := exists(path); err != nil {
			return err
		} else if !there || slices.Contains(units.All(), unit) {
			continue
		}
		if ours, err := release.IsOurs(path); err != nil {
			return err
		} else if !ours {
			slog.Warn("a unit stays as it is, because it isn't acasa's", "path", path)
			continue
		}
		if err := u.System.Disable(ctx, unit); err != nil {
			return err
		}
		if err := release.Remove(path); err != nil {
			return err
		}
	}
	for _, unit := range units.All() {
		if err := p.PlaceUnit(p.Release(version), unit); err != nil {
			return err
		}
	}
	if err := u.System.Reload(ctx); err != nil {
		return err
	}
	if err := u.System.Enable(ctx, units.Starting()...); err != nil {
		return err
	}
	return release.Flush(p.Home, p.Updater, p.Units)
}

// keep cleans up behind an update that worked.
func (u Updater) keep(ctx context.Context, j release.Journal, start bool) error {
	p := u.Paths
	u.removeCopies()
	u.end(j, true)
	if start {
		startErr := u.open(ctx, j.To)
		if ctx.Err() != nil {
			return startErr
		}
		return errors.Join(startErr, u.replaceUpdater(ctx, j))
	}
	if err := release.Remove(p.Private); err != nil { // it is there when no restart came before
		return err
	}
	u.clearCore()
	units, err := release.UnitsOf(p.Release(j.To))
	if err != nil {
		return err
	}
	u.startLater(ctx, units)
	// The new version is whole and has proved itself, so it starts in any case.
	warn("the update stays open until the next start of the server", u.replaceUpdater(ctx, j))
	return nil
}

// replaceUpdater is the end of an update that worked. The journal stays until
// the updater and its units are the new ones.
func (u Updater) replaceUpdater(ctx context.Context, j release.Journal) error {
	p := u.Paths
	if err := p.RemoveOtherReleases(j.To); err != nil {
		return err
	}
	// Linux keeps the running one until it ends.
	if err := p.PlaceUpdater(p.Release(j.To)); err != nil {
		return err
	}
	if err := u.System.Reload(ctx); err != nil {
		return err
	}
	if err := u.System.Enable(ctx, release.RecoverUnit); err != nil {
		return err
	}
	if err := release.Flush(p.Home, p.Updater, p.Units); err != nil {
		return err
	}
	return j.Close(p.Updater)
}

// open lets everybody in again.
func (u Updater) open(ctx context.Context, version string) error {
	units, err := release.UnitsOf(u.Paths.Release(version))
	if err != nil {
		return err
	}
	if err := u.System.Stop(ctx, release.ToStop(units.All())...); err != nil {
		return err
	}
	u.clearCore()
	if err := release.Remove(u.Paths.Private); err != nil {
		return err
	}
	if err := u.System.Reload(ctx); err != nil {
		return err
	}
	return u.System.Start(ctx, units.Starting()...)
}

// end says how the update ended. It is only a message, so acasa also runs when
// there is no space for it.
func (u Updater) end(j release.Journal, worked bool) {
	r := release.Result{ID: j.ID, From: j.From, To: j.To, Worked: worked, Reason: j.Reason, Restored: j.Restore != nil, Time: u.Now().UTC()}
	if err := r.Save(u.Paths.Updater); err != nil {
		slog.Error("can't save how the update ended", "worked", worked, "reason", j.Reason, "error", err)
	}
}

func oneLine(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	return strings.ToValidUTF8(text[:min(len(text), 500)], "")
}

// Check watches a version that has just started: it answers, reaches
// acasa-hostd, and nothing stops for a while.
type Check struct {
	Get   func(ctx context.Context, url string, to any) error
	Start func(ctx context.Context, unit string) (id string, err error) // of a unit that runs
	Fails func(ctx context.Context, unit string) error                  // for one that may also end
	For   time.Duration
}

// What acasa-hostd says about the admins. These words are part of the API.
const (
	stateReady   = "ready"   // there are admins
	stateWaiting = "waiting" // for the first one
	stateDamaged = "damaged"
)

// State asks acasad.
func (c Check) State(ctx context.Context, port int) (string, error) {
	var setup struct{ State string }
	err := c.Get(ctx, fmt.Sprintf("http://127.0.0.1:%d/api/v1/setup", port), &setup)
	return setup.State, err
}

// Works returns why the version doesn't work.
func (c Check) Works(ctx context.Context, version, state string, port int, units []string) error {
	starts := map[string]string{}
	var others []string
	for _, unit := range units {
		if !release.Core(unit) {
			others = append(others, unit)
			continue
		}
		id, err := c.Start(ctx, unit)
		if err != nil {
			return err
		}
		starts[unit] = id
	}
	base := fmt.Sprintf("http://127.0.0.1:%d/api/v1/", port)
	end := time.Now().Add(c.For)
	for {
		var health struct{ Version string }
		if err := c.Get(ctx, base+"health", &health); err != nil {
			return fmt.Errorf("acasad doesn't answer: %w", err)
		}
		if health.Version != version {
			return fmt.Errorf("acasad says that it is %q", health.Version)
		}
		now, err := c.State(ctx, port)
		if err != nil {
			return fmt.Errorf("acasad doesn't reach acasa-hostd: %w", err)
		}
		// It may repair what was damaged before, and nothing else.
		if now != state && (state != stateDamaged || now != stateReady) {
			return fmt.Errorf("the admins were %q before, and are %q now", state, now)
		}
		for unit, id := range starts {
			if now, err := c.Start(ctx, unit); err != nil || now != id {
				return errors.Join(fmt.Errorf("%s stopped", unit), err)
			}
		}
		for _, unit := range others {
			if err := c.Fails(ctx, unit); err != nil {
				return err
			}
		}
		if time.Now().After(end) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
