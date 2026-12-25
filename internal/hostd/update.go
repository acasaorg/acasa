package hostd

import (
	"log/slog"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/acasaorg/acasa/internal/release"
)

const actionUpdate = "update-acasa"

// notDuringUpdate refuses a change that going back would undo.
func (s *Server) notDuringUpdate() error {
	j, err := release.OpenUpdate(s.updater)
	if err != nil {
		return internal(err)
	}
	if j != nil {
		return errUpdateOpen()
	}
	return nil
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
	known := false
	if r.ID != s.missingUpdate { // this reads the whole log
		if known, err = s.audit.has(func(e entry) bool { return e.Action == actionUpdate && e.Details["update"] == r.ID }); err != nil {
			slog.Error("can't read the audit log", "error", err)
			return
		}
	}
	if !known {
		s.missingUpdate = r.ID
		e := entry{Time: r.Time, Version: s.version, Action: actionUpdate, Result: resultDone, Details: details{"update": r.ID, "from": r.From, "to": r.To}}
		if !r.Worked {
			e.Result, e.Details["reason"] = resultFailed, r.Reason
		}
		if _, err := s.audit.add(e); err != nil {
			slog.Error("the last update is missing in the audit log", "error", err)
			return
		}
	}
	s.notedUpdate, s.installing = r.ID, time.Time{}
}
