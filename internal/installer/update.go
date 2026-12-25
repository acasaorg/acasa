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

// Update hands a newer version over to acasa-updater, and says how it ended.
// Nothing changes until everything fits. The steps are in
// docs/design/2026-12-24-self-update.md.
func Update(ctx context.Context, archive string, out io.Writer) error {
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(out, format+"\n", args...) }
	if os.Geteuid() != 0 {
		return errors.New("this needs root. Use: sudo acasa update <archive>")
	}
	unix.Umask(0o022)
	unlock, err := alone()
	if err != nil {
		return err
	}
	defer unlock()
	if err := forgetUnstarted(ctx); err != nil {
		return err
	}
	from, err := mayUpdate()
	if err != nil {
		return err
	}
	say("Unpacking %s", filepath.Base(archive))
	to, target, err := release.Unpack(archive, at)
	if err != nil {
		return err
	}
	if semver.Compare(to, from) <= 0 {
		err := fmt.Errorf("this is acasa %s, and %s is installed already", to, from)
		return errors.Join(err, release.RemoveAll(release.Staged(target)))
	}
	if err := noForeignUnits(at.Current, release.Staged(target)); err != nil {
		return errors.Join(err, release.RemoveAll(release.Staged(target)))
	}
	if err := release.Place(target); err != nil {
		return err
	}
	j := release.Journal{ID: rand.Text(), From: from, To: to, Step: release.Asked}
	if err := j.Save(at.Updater); err != nil {
		return err
	}
	say("Updating acasa from %s to %s. It can't be reached for some seconds", from, to)
	if err := startUpdater(context.WithoutCancel(ctx), j, target); err != nil {
		return err
	}
	r, err := follow(ctx, j.ID)
	if err != nil {
		return err
	}
	if !r.Worked {
		return fmt.Errorf("the update didn't work, so acasa %s is back with all its data. Why: %s", from, r.Reason)
	}
	say("acasa %s is running", to)
	return whetherItRuns(ctx)
}

// startUpdater doesn't stop for Ctrl+C, because then nobody would know whether
// the updater runs.
func startUpdater(ctx context.Context, j release.Journal, target string) error {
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
		return errors.Join(err, readErr, errors.New("the update stopped in the middle. Restart the server, and the old version comes back"))
	}
	return errors.Join(err, release.RemoveAll(target), j.Close(at.Updater))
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
	return errors.Join(release.RemoveAll(at.Release(j.To)), j.Close(at.Updater))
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
	var disk unix.Statfs_t
	if err := unix.Statfs(at.Home, &disk); err != nil {
		return "", err
	}
	var data int64
	for _, name := range []string{"acasa.db", "acasa.db-wal"} {
		if info, err := os.Lstat(filepath.Join(at.Core, name)); err == nil {
			data += info.Size()
		}
	}
	want := release.MaxSize + 2*uint64(data)                   //nolint:gosec // never negative
	if free := disk.Bavail * uint64(disk.Bsize); free < want { //nolint:gosec // never negative
		return "", fmt.Errorf("only %d MB are free, and an update needs %d MB", free>>20, want>>20)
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
			return nil, errors.New("the updater has stopped. Restart the server, and the old version comes back")
		}
		select {
		case <-ctx.Done():
			return nil, errors.New("the update goes on without this command")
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
