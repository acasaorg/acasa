// Package appupdate has the order in which an app is updated, and comes back when
// that fails. Each step is saved before it begins, so a power cut at any moment ends
// in the new version or in the old one with its data.
// See docs/architecture/app-updates.md.
package appupdate

import (
	"context"
	"time"
)

// Step is how far an update got.
type Step string

// The steps of an update, in their order. Returning only comes when the new version
// has touched the data.
const (
	Stopping    Step = "stopping"     // the containers go, and then the folder is copied
	Starting    Step = "starting"     // the copy is complete, and the new version may change the data
	Returning   Step = "returning"    // the copy comes back
	StartingOld Step = "starting_old" // the folder is the old one
	Done        Step = "done"
)

// Result is how an update ended.
type Result string

// The results of an update.
const (
	Updated  Result = "updated"
	Kept     Result = "kept"     // the new version never started
	Returned Result = "returned" // the data is from before the update
)

// Interrupted is the reason when the power or acasa-hostd went away.
const Interrupted = "INTERRUPTED"

// Update is the journal of one update.
type Update struct {
	ID     string    `json:"id"`
	App    string    `json:"app"`
	From   string    `json:"from"`
	To     string    `json:"to"`
	Step   Step      `json:"step"`
	Result Result    `json:"result,omitempty"` // known before the end, when it goes back
	Reason string    `json:"reason,omitempty"`
	Began  time.Time `json:"began"`
	Ended  time.Time `json:"ended,omitzero"`
	// Previous is the ID of the update before, whose copies stay when this one never
	// touched the data.
	Previous string `json:"previous,omitempty"`
}

// Open says whether there is still something to do.
func (u Update) Open() bool { return u.Step != "" && u.Step != Done }

// Server does the steps. Each one can come again after a power cut in its middle.
type Server interface {
	// Save has the journal on the disk when it returns.
	Save(u Update) error
	// TakeDown removes the containers. There is nothing to do without a folder.
	TakeDown(ctx context.Context, u Update) error
	// Copy has a complete copy of the folder on the disk when it returns.
	Copy(ctx context.Context, u Update) error
	// UseNew makes the folder one of the new version.
	UseNew(ctx context.Context, u Update) error
	// BringBack moves the folder aside and puts a copy of the copy in its place.
	BringBack(ctx context.Context, u Update) error
	// MakeRoom deletes what the new version or half a copy uses, when err came because
	// the disk is full. It says whether another try makes sense.
	MakeRoom(ctx context.Context, u Update, err error) bool
	// Start waits until this version, whose folder is there, passes its check.
	Start(ctx context.Context, u Update, version string) error
	// Reason is the code for what went wrong.
	Reason(err error) string
}

// Run updates an app. With an error and no step, nothing has happened. With a step,
// Finish has to go on later.
func Run(ctx context.Context, s Server, u *Update) error {
	if err := enter(s, u, Stopping); err != nil {
		return err
	}
	err := s.TakeDown(ctx, *u)
	if err == nil {
		err = s.Copy(ctx, *u)
	}
	if err == nil {
		err = enter(s, u, Starting)
	}
	if err == nil {
		err = s.UseNew(ctx, *u)
	}
	if err == nil {
		err = s.Start(ctx, *u, u.To)
	}
	if err == nil {
		done := *u
		done.Result = Updated
		if err = enter(s, &done, Done); err == nil {
			*u = done
			return nil
		}
	}
	u.Reason = s.Reason(err)
	return Finish(ctx, s, u)
}

// Finish goes back to the old version from wherever an update is. An error means
// that it has to be called again.
func Finish(ctx context.Context, s Server, u *Update) error {
	if u.Open() && u.Reason == "" {
		u.Reason = Interrupted
	}
	err := goBack(ctx, s, u)
	// A new version that has filled the disk would otherwise leave no space even for
	// the journal.
	if err != nil && s.MakeRoom(ctx, *u, err) {
		err = goBack(ctx, s, u)
	}
	return err
}

func goBack(ctx context.Context, s Server, u *Update) error {
	switch u.Step {
	case Stopping:
		u.Result = Kept
		if err := enter(s, u, StartingOld); err != nil {
			return err
		}
	case Starting:
		u.Result = Returned
		if err := enter(s, u, Returning); err != nil {
			return err
		}
	}
	if u.Step == Returning {
		if err := s.TakeDown(ctx, *u); err != nil {
			return err
		}
		if err := s.BringBack(ctx, *u); err != nil {
			return err
		}
		if err := enter(s, u, StartingOld); err != nil {
			return err
		}
	}
	if u.Step == StartingOld {
		if err := s.Start(ctx, *u, u.From); err != nil {
			return err
		}
		return enter(s, u, Done)
	}
	return nil
}

func enter(s Server, u *Update, step Step) error {
	next := *u
	next.Step = step
	if err := s.Save(next); err != nil {
		return err
	}
	*u = next
	return nil
}
