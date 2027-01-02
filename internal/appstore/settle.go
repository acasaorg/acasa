package appstore

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/gateway"
	"github.com/acasaorg/acasa/internal/jobs"
	"github.com/acasaorg/acasa/internal/live"
)

// leaveWithin is for the people in an app that stops.
const leaveWithin = 10 * time.Second

func (r *Runner) lockOf(id string) *sync.Mutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.busy[id] == nil {
		r.busy[id] = &sync.Mutex{}
	}
	return r.busy[id]
}

// settle makes the gateway match what acasa-hostd says about an app. It can run
// at any time and as often as it likes, with the lock of the app.
func (r *Runner) settle(ctx context.Context, id string) error {
	app, err := r.app(ctx, id)
	switch {
	case err != nil:
		return err
	case app.Removed || app.State == StateNotInstalled:
		if err := r.gate.Remove(ctx, id, leaveWithin); !errors.Is(err, accounts.ErrNotFound) {
			return err
		}
	case app.Installed() && app.State == StateRunning:
		if _, err := r.gate.Add(ctx, id, netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), app.Port)); err != nil {
			return err
		}
		if err := r.gate.Open(ctx, id); err != nil {
			return err
		}
	case app.State == StateUpdating || app.State == StateUpdateStuck || app.State == StateRestoring:
		r.settleAgain() // it opens when acasa-hostd is ready
		if err := r.gate.Close(ctx, id, leaveWithin); err != nil && !errors.Is(err, accounts.ErrNotFound) {
			return err
		}
		if app.State != StateUpdateStuck {
			return nil
		}
	}
	// An app that only stopped keeps its door, so it is back as soon as it runs.
	return r.afterUpdate(ctx, app)
}

// behindDoor lets the people in an app finish before it stops. The admin wants it
// to stop also when that doesn't work. If it doesn't stop, they can go on.
func (r *Runner) behindDoor(ctx context.Context, id string, stop func() error) error {
	known, err := r.gate.List(ctx, accounts.Account{Role: accounts.Admin})
	if err != nil {
		return err
	}
	wasOpen := slices.ContainsFunc(known, func(app gateway.App) bool { return app.ID == id && app.Open })
	if err := r.gate.Close(ctx, id, leaveWithin); err != nil && !errors.Is(err, accounts.ErrNotFound) {
		slog.Warn("an app stops, and somebody may still be inside", "app", id, "error", err)
	}
	err = stop()
	if err != nil && wasOpen && ctx.Err() == nil {
		return errors.Join(err, r.gate.Open(context.WithoutCancel(ctx), id))
	}
	return err
}

// changed tells every open page to ask again how the apps are.
func (r *Runner) changed() {
	r.hub.Publish(live.Event{Key: "apps", Data: Changed{}, Everybody: true})
}

// KeepSettled runs as long as acasad. It does what the jobs couldn't.
func (r *Runner) KeepSettled(ctx context.Context) {
	for {
		r.Settle(ctx)
		select {
		case <-ctx.Done():
			return
		case <-r.again:
		}
	}
}

func (r *Runner) settleAgain() {
	select {
	case r.again <- struct{}{}:
	default: // it comes anyway
	}
}

// Settle looks once at every app. After a power cut, the gateway may have missed
// something, and acasa-hostd and Docker may start later than acasad.
func (r *Runner) Settle(ctx context.Context) {
	for wait := r.pause; !r.settleAll(ctx); wait = min(2*wait, time.Minute) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// settleAll says whether nothing is left to do.
func (r *Runner) settleAll(ctx context.Context) bool {
	all, err := r.Apps(ctx)
	if err != nil {
		return false
	}
	known, err := r.gate.List(ctx, accounts.Account{Role: accounts.Admin})
	if err != nil {
		return false
	}
	for _, app := range known {
		if _, ok := all[app.ID]; !ok {
			all[app.ID] = App{State: StateNotInstalled} // settle asks again
		}
	}
	ready := true
	for id, app := range all {
		if app.State == StateNoDocker && !app.Removed {
			ready = false
			continue
		}
		if app.State == StateUpdating || app.State == StateUpdateStuck || app.State == StateRestoring {
			ready = false // it opens when that has ended
		}
		if app.State == StateStopped && app.ComesUp {
			ready = false // its door may be closed, as after a restore
		}
		lock := r.lockOf(id)
		if !lock.TryLock() {
			continue // the job does it at its end
		}
		newest, err := r.Jobs(ctx)
		if err == nil && newest[id].State != jobs.Running {
			err = r.settle(ctx, id)
		}
		lock.Unlock()
		after, listErr := r.gate.List(ctx, accounts.Account{Role: accounts.Admin})
		if listErr == nil && !slices.Equal(known, after) {
			known = after
			r.changed()
		}
		if err != nil {
			slog.Warn("the gateway doesn't match an app yet", "app", id, "error", err)
			ready = false
		}
	}
	return ready
}
