package installer

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/mod/semver"
	"golang.org/x/sys/unix"

	"github.com/acasaorg/acasa/internal/platform"
	"github.com/acasaorg/acasa/internal/release"
)

// Update hands the newer version in an archive over to acasa-updater, and says
// how it ended. Nothing changes until everything fits. The steps are in
// docs/design/2026-12-24-self-update.md.
func Update(ctx context.Context, archive string, out io.Writer) error {
	from, unlock, err := begin(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	_, err = replace(ctx, from, archive, "", sayTo(out))
	return err
}

// UpdateDownloaded is Update for the archive that acasa-hostd has checked. The
// web interface shows how it ends, so every early end must be written down, too.
func UpdateDownloaded(ctx context.Context, out io.Writer) error {
	if err := wantRoot(); err != nil {
		return err
	}
	archive, version, err := release.Downloaded(at.Hostd)
	started := false
	if err == nil {
		started, err = updateDownloaded(ctx, archive, version, sayTo(out))
	}
	if err != nil && !started {
		err = errors.Join(err, endEarly(version, err))
	}
	return err
}

func updateDownloaded(ctx context.Context, archive, version string, say say) (started bool, err error) {
	from, unlock, err := begin(ctx)
	if err != nil {
		return false, err
	}
	defer unlock()
	return replace(ctx, from, archive, version, say)
}

// endEarly deletes the archive, and says why nothing has changed. When another
// update is open, that one has its own end.
func endEarly(version string, why error) error {
	var err error
	if version != "" {
		err = release.Remove(release.Archive(at.Hostd, version)) // first, because the disk may be full
	}
	if j, openErr := release.OpenUpdate(at.Updater); openErr != nil || j != nil {
		return errors.Join(err, openErr)
	}
	s, stateErr := at.LoadState()
	r := release.Result{ID: rand.Text(), From: s.Version, To: version, Reason: why.Error(), Time: time.Now()}
	return errors.Join(err, stateErr, r.Save(at.Updater))
}

type say func(format string, args ...any)

func sayTo(out io.Writer) say {
	return func(format string, args ...any) { _, _ = fmt.Fprintf(out, format+"\n", args...) }
}

func wantRoot() error {
	if os.Geteuid() != 0 {
		return errors.New("this needs root. Use: sudo acasa update")
	}
	return nil
}

// begin returns the installed version when an update may start now.
func begin(ctx context.Context) (from string, unlock func(), err error) {
	if err := wantRoot(); err != nil {
		return "", nil, err
	}
	unix.Umask(0o022)
	unlock, err = alone()
	if err != nil {
		return "", nil, err
	}
	if err = forgetUnstarted(ctx); err == nil {
		from, err = mayUpdate()
	}
	if err != nil {
		unlock()
		return "", nil, err
	}
	return from, unlock, nil
}

// replace installs an archive. With want, somebody has downloaded it, so it must
// hold that version, and it is deleted as soon as it is unpacked. started says
// that the updater takes care of the end.
func replace(ctx context.Context, from, archive, want string, say say) (started bool, err error) {
	say("Unpacking %s", filepath.Base(archive))
	to, target, err := release.Unpack(archive, at)
	if want != "" {
		err = errors.Join(err, release.Remove(archive)) // it takes space
	}
	if err != nil {
		return false, err
	}
	if want != "" && to != want {
		err = fmt.Errorf("this is acasa %s, but it should be %s", to, want)
	} else if semver.Compare(to, from) <= 0 {
		err = fmt.Errorf("this is acasa %s, and %s is installed already", to, from)
	}
	if err != nil {
		return false, errors.Join(err, release.RemoveAll(release.Staged(target)))
	}
	if err := noForeignUnits(at.Current, release.Staged(target)); err != nil {
		return false, errors.Join(err, release.RemoveAll(release.Staged(target)))
	}
	j := release.Journal{ID: rand.Text(), From: from, To: to, Step: release.Asked}
	if err := j.Begin(at); err != nil {
		err = errors.Join(err, j.Forget(at))
		return stillOpen(), err
	}
	say("Updating acasa from %s to %s. It can't be reached for some seconds", from, to)
	if err := startUpdater(context.WithoutCancel(ctx), j); err != nil {
		return stillOpen(), err
	}
	r, err := follow(ctx, j.ID)
	if err != nil {
		return true, err
	}
	if !r.Worked {
		return true, fmt.Errorf("the update didn't work, so acasa %s is back with all its data. Why: %s", from, r.Reason)
	}
	say("acasa %s is running", to)
	return true, whetherItRuns(ctx)
}

// stillOpen says whether the end of an update that didn't start comes later.
func stillOpen() bool {
	j, err := release.OpenUpdate(at.Updater)
	return err != nil || j != nil
}

// startUpdater doesn't stop for Ctrl+C, because then nobody would know whether
// the updater runs.
func startUpdater(ctx context.Context, j release.Journal) error {
	// Without this, systemd refuses the sixth update in five minutes.
	_ = platform.Systemctl(ctx, "reset-failed", release.UpdateUnit)
	err := platform.Systemctl(ctx, "start", release.UpdateUnit)
	if err == nil {
		return nil
	}
	if stopErr := platform.Systemctl(ctx, "stop", release.UpdateUnit); stopErr != nil {
		return errors.Join(err, stopErr)
	}
	now, readErr := release.OpenUpdate(at.Updater)
	if readErr != nil || now == nil || now.Step != release.Asked {
		return errors.Join(err, readErr, errors.New("the updater stopped in the middle. Restart the server, and everything from before comes back"))
	}
	return errors.Join(err, j.Forget(at))
}

// forgetUnstarted cleans up after a command that was killed before the updater
// ran. Any other open update is left alone.
func forgetUnstarted(ctx context.Context) error {
	j, err := release.OpenUpdate(at.Updater)
	if err != nil || j == nil || j.Step != release.Asked {
		return err
	}
	if _, err := platform.Running(ctx, release.UpdateUnit); err == nil {
		return nil // mayUpdate refuses
	}
	if err := platform.Systemctl(ctx, "stop", release.UpdateUnit); err != nil {
		return err
	}
	if j, err = release.OpenUpdate(at.Updater); err != nil || j == nil || j.Step != release.Asked {
		return err
	}
	return j.Forget(at)
}

func mayUpdate() (version string, err error) {
	if err := noOpenUpdate(); err != nil {
		return "", err
	}
	s, err := at.LoadState()
	if err != nil {
		return "", err
	}
	if !s.Finished {
		return "", errors.New("acasa isn't installed completely. Run the installer again")
	}
	// Before the space is counted, because it can be a whole release.
	if err := at.RemoveLeftovers(s.Version); err != nil {
		return "", err
	}
	free, needed, err := at.Space()
	if err != nil {
		return "", err
	}
	if free < needed {
		return "", fmt.Errorf("only %d MB are free, and an update needs %d MB", free>>20, needed>>20)
	}
	return s.Version, nil
}

// follow waits until the updater has closed the journal.
func follow(ctx context.Context, id string) (*release.Result, error) {
	stopped := 0
	for {
		j, err := release.OpenUpdate(at.Updater)
		if err != nil {
			return nil, err
		}
		if j == nil {
			r, err := release.LastUpdate(at.Updater)
			if err == nil && (r == nil || r.ID != id) {
				err = errors.New("the updater didn't say how it ended. This shows more: journalctl -u " + release.UpdateUnit)
			}
			return r, err
		}
		// It starts again by itself a second after a crash.
		if _, err := platform.Running(ctx, release.UpdateUnit); err == nil {
			stopped = 0
		} else if stopped++; stopped > 10 && ctx.Err() == nil {
			if j.Step == release.Keep {
				return nil, errors.New("the updater has stopped after everything worked. Restart the server, and it finishes")
			}
			return nil, errors.New("the updater has stopped. Restart the server, and everything from before comes back")
		}
		select {
		case <-ctx.Done():
			return nil, errors.New("the updater goes on without this command")
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// whetherItRuns is for the case that another program took the port meanwhile.
func whetherItRuns(ctx context.Context) error {
	port, err := at.Port()
	if err != nil {
		return err
	}
	return waitForAnswer(ctx, port)
}
