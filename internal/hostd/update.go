package hostd

import (
	"errors"
	"fmt"
	"log/slog"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/acasaorg/acasa/internal/release"
)

const (
	actionUpdate  = "update-acasa"
	actionRestore = "restore-acasa" // other data for the same version
)

// notDuringUpdate refuses a change that going back would undo.
func (s *Server) notDuringUpdate() error {
	j, err := release.OpenUpdate(s.updater)
	if err != nil {
		return internal(fmt.Errorf("nobody knows whether an update is open. %s can't be used: %w. This says more: journalctl -u %s -u %s",
			release.JournalPath(s.updater), err, release.UpdateUnit, release.RecoverUnit))
	}
	if j != nil && !j.Step.Known() {
		return refuse(codes.FailedPrecondition, "UPDATE_OPEN", fmt.Sprintf("an update is open, but %s has the unknown step %q, so it can't go on by itself. This says more: journalctl -u %s -u %s",
			release.JournalPath(s.updater), j.Step, release.UpdateUnit, release.RecoverUnit))
	}
	if j != nil {
		return errUpdateOpen()
	}
	return nil
}

// unlessUpdating is for the way back in, which a damaged journal must not close
// for good. The updater holds a lock while it runs, and can still go back then. If
// it doesn't run, it can't: it would have to read the journal first.
func (s *Server) unlessUpdating() (journalDamaged bool, err error) {
	if _, err := release.OpenUpdate(s.updater); !errors.Is(err, release.ErrDamaged) {
		return false, s.notDuringUpdate()
	}
	running, err := release.Locked(s.updateLock)
	if err != nil {
		return false, internal(fmt.Errorf("nobody knows whether an update is running: %w", err))
	}
	if running {
		return false, errUpdateOpen()
	}
	return true, nil
}

func errUpdateOpen() error {
	return refuse(codes.FailedPrecondition, "UPDATE_OPEN", "acasa is being updated")
}

// noteUpdate adds the end of the last update to the audit log, once. The updater
// can't do it, because only one program may write there.
func (s *Server) noteUpdate() {
	r, err := release.LastUpdate(s.updater)
	if err != nil {
		slog.Error("can't read how the last update ended", "error", err)
		return
	}
	if r == nil || r.ID == s.notedUpdate {
		return
	}
	action := actionUpdate
	if r.Restored {
		action = actionRestore
	}
	known := false
	if r.ID != s.missingUpdate { // this reads the whole log
		if known, err = s.audit.has(func(e entry) bool { return e.Action == action && e.Details["update"] == r.ID }); err != nil {
			slog.Error("can't read the audit log", "error", err)
			return
		}
	}
	if !known {
		s.missingUpdate = r.ID
		e := entry{Time: r.Time, Version: s.version, Action: action, Result: resultDone, Details: details{"update": r.ID, "from": r.From, "to": r.To}}
		if !r.Worked {
			e.Result, e.Details["reason"] = resultFailed, r.Reason
		}
		number, err := s.audit.add(e)
		if err != nil {
			slog.Error("the last update may be missing in the audit log", "error", err)
		}
		if number == 0 {
			return // the next page tries again
		}
		// Otherwise it is written, and at most the flush failed.
	}
	s.notedUpdate, s.installing = r.ID, time.Time{}
}
