package updates

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/acasaorg/acasa/internal/release"
)

// stateBefore is what the new version must know about the admins, too. Somebody
// may also update because the old version doesn't run. Then the file tells it.
func (u Updater) stateBefore(ctx context.Context) (string, error) {
	port, err := u.Paths.Port()
	if err == nil {
		var state string
		if state, err = u.System.State(ctx, port); err == nil {
			return state, nil
		}
	}
	slog.Warn("the old version doesn't say whether it has admins", "error", err)
	saved, err := os.ReadDir(filepath.Join(u.Paths.Hostd, state))
	if err != nil {
		return "", err
	}
	if len(saved) == 0 {
		return stateWaiting, nil
	}
	return stateReady, nil
}

// trial begins the names of the units that only try the new updater.
const trial = "acasa-trial-"

func trialName(unit string) string { return trial + strings.TrimPrefix(unit, "acasa-") }

// tryUpdater proves that the updater of a new version starts, with the limits of
// its own units. After the update, it is the one that has to bring a later
// version back, and that every start of the server can depend on.
//
// The new "recover" does nothing here: this run holds the lock.
func (u Updater) tryUpdater(ctx context.Context, version string) error {
	from := u.Paths.Release(version)
	program := filepath.Join(from, "bin/acasa-updater")
	if got, err := u.System.Version(ctx, program); err != nil {
		return err
	} else if want := "acasa-updater " + version; got != want {
		return fmt.Errorf("it says that it is %q", got)
	}
	texts, names := map[string]string{}, []string{}
	for unit, change := range map[string][2]string{
		release.RecoverUnit: {" recover", " recover"},
		release.UpdateUnit:  {" run", " version"}, // it would refuse to run twice
	} {
		text, err := os.ReadFile(filepath.Join(from, "units", unit)) //nolint:gosec // our own path
		if err != nil {
			return err
		}
		installed := filepath.Join(u.Paths.Updater, "acasa-updater")
		if !strings.Contains(string(text), installed+change[0]) {
			return fmt.Errorf("%s doesn't start %s%s", unit, installed, change[0])
		}
		name := trialName(unit)
		texts[name] = strings.ReplaceAll(string(text), installed+change[0], program+change[1]) + trialEnd
		names = append(names, name)
	}
	return errors.Join(u.runTrial(ctx, texts, names), u.endTrial(context.WithoutCancel(ctx), names))
}

// trialEnd comes after the unit's own lines, and wins. systemd then waits until
// the program has ended, and tells whether it worked.
const trialEnd = `
[Unit]
StartLimitIntervalSec=0
[Service]
Type=oneshot
Restart=no
TimeoutStartSec=30
`

func (u Updater) runTrial(ctx context.Context, texts map[string]string, names []string) error {
	for name, text := range texts {
		if err := release.WriteFile(filepath.Join(u.Paths.Runtime, name), []byte(text), 0o644); err != nil {
			return err
		}
	}
	if err := u.System.Reload(ctx); err != nil {
		return err
	}
	// An updater that was killed can have left them running, and then a start does nothing.
	if err := u.System.Stop(ctx, names...); err != nil {
		return err
	}
	return u.System.Start(ctx, names...)
}

func (u Updater) endTrial(ctx context.Context, names []string) error {
	err := u.System.Stop(ctx, names...)
	for _, name := range names {
		err = errors.Join(err, release.Remove(filepath.Join(u.Paths.Runtime, name)))
	}
	return errors.Join(err, u.System.Reload(ctx))
}
