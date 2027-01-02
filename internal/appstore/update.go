package appstore

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"golang.org/x/mod/semver"

	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

// updateWithin is for the people in an app before it is updated.
const updateWithin = 30 * time.Second

// LastUpdate is how the last update of an app ended, or that it hasn't yet.
type LastUpdate struct {
	ID       string
	From, To string
	Ended    time.Time // zero while it is open
	Worked   bool
	Reason   string // the code of an Error, when it didn't work
}

func lastUpdate(u *hostdv1.AppUpdate) *LastUpdate {
	if u == nil {
		return nil
	}
	out := &LastUpdate{ID: u.GetId(), From: u.GetFromVersion(), To: u.GetToVersion()}
	if u.GetResult() == hostdv1.AppUpdateResult_APP_UPDATE_RESULT_UNSPECIFIED {
		return out
	}
	out.Ended, out.Worked = u.GetEndedAt().AsTime(), u.GetResult() == hostdv1.AppUpdateResult_APP_UPDATE_RESULT_UPDATED
	if !out.Worked {
		if out.Reason = codeFor(u.GetReason()); out.Reason == "" {
			out.Reason = ErrUpdateFailed.Code
		}
	}
	return out
}

// UpdateTo returns the version to which an app can be updated now, or nothing. Only
// with a running app can somebody see whether the new version works.
func (a App) UpdateTo(offered string) string {
	if a.State == StateRunning && a.Installed() && semver.Compare("v"+offered, "v"+a.Version) > 0 {
		return offered
	}
	return ""
}

// Warn tells the admins that an update didn't work. With a zero Ended, not even the
// old version came back.
type Warn func(ctx context.Context, app string, last LastUpdate)

// UseWarn says how the admins hear of an update that didn't work.
func (r *Runner) UseWarn(w Warn) { r.warn = w }

// update never tries a second time by itself: when a newer update than the one before
// this job has ended, that was ours. acasa-hostd ends it also without acasad.
func (r *Runner) update(ctx context.Context, in input) error {
	r.told(in.App, in.Before)
	app, err := r.endOfUpdate(ctx, in.App)
	if err != nil {
		return err
	}
	if ended, err := r.updated(ctx, app, in); ended {
		return err
	}
	switch {
	case !app.Installed():
		return ErrNotInstalled
	case app.State == StateUpdateStuck:
		return ErrUpdateStuck
	case app.UpdateTo(in.Version) == "":
		return ErrNoUpdate
	}
	list, manifest, compose, err := r.release(ctx, in)
	if err != nil {
		return err
	}
	if _, err := r.host.PrepareAppUpdate(ctx, &hostdv1.PrepareAppUpdateRequest{
		AppId: in.App, Version: in.Version, CatalogueEnvelope: list, ManifestJson: manifest, ComposeYaml: compose,
	}); err != nil {
		return err
	}
	// What somebody saves during the check would be lost when it goes back.
	if err := r.gate.Close(ctx, in.App, updateWithin); err != nil && !errors.Is(err, accounts.ErrNotFound) {
		slog.Warn("an app can't be updated, because somebody may still be inside", "app", in.App, "error", err)
		return ErrInUse
	}
	r.changed() // it can't be opened now
	_, failed := r.host.UpdateApp(ctx, &hostdv1.UpdateAppRequest{AppId: in.App, Version: in.Version})
	if app, err = r.endOfUpdate(ctx, in.App); err != nil {
		return err
	}
	if ended, err := r.updated(ctx, app, in); ended {
		return err
	}
	return failed
}

// updated says how the update of this job ended, if it has.
func (r *Runner) updated(ctx context.Context, app App, in input) (ended bool, _ error) {
	last := app.LastUpdate
	switch {
	case last == nil || last.ID == in.Before:
		return false, nil
	case last.Worked:
		return true, nil
	}
	r.warn(ctx, in.App, *last)
	r.told(in.App, last.ID)
	if app.State == StateUpdateStuck {
		return true, ErrUpdateStuck
	}
	return true, ErrUpdateFailed
}

func (r *Runner) told(app, update string) {
	r.mu.Lock()
	r.updates[app] = update
	r.mu.Unlock()
}

// afterUpdate opens the door that an update has closed, however the app is now: it
// may be starting again, or Docker may be away. And it warns when the job couldn't.
func (r *Runner) afterUpdate(ctx context.Context, app App) error {
	r.mu.Lock()
	known, ours := r.updates[app.ID]
	r.mu.Unlock()
	if !ours {
		return nil
	}
	if last := app.LastUpdate; last != nil && last.ID != known && !last.Worked {
		r.warn(ctx, app.ID, *last)
		r.told(app.ID, last.ID)
	}
	if app.State == StateUpdateStuck {
		return nil
	}
	if app.Installed() {
		if err := r.gate.Open(ctx, app.ID); err != nil && !errors.Is(err, accounts.ErrNotFound) {
			return err
		}
	}
	r.mu.Lock()
	delete(r.updates, app.ID)
	r.mu.Unlock()
	return nil
}

// endOfUpdate waits while acasa-hostd updates an app. That can take as long as its
// data needs for a copy, and acasa-hostd gives up by itself.
func (r *Runner) endOfUpdate(ctx context.Context, id string) (App, error) {
	for {
		app, err := r.app(ctx, id)
		if err != nil || app.State != StateUpdating {
			return app, err
		}
		select {
		case <-ctx.Done():
			return app, ctx.Err()
		case <-time.After(r.pause):
		}
	}
}
