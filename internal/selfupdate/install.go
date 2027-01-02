package selfupdate

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
	"github.com/acasaorg/acasa/internal/jobs"
	"github.com/acasaorg/acasa/internal/live"
	"github.com/acasaorg/acasa/internal/selfupdate/store"
)

// JobKind is the name of the only job here.
const JobKind = "update-acasa"

const (
	subject = "acasa"
	// shown is how long a download that failed stays on the page.
	shown = 24 * time.Hour
	// pause is the time between two questions to acasa-hostd.
	pause = 500 * time.Millisecond
	// hostGone is how long acasa-hostd may be away, for example to restart.
	hostGone = 5 * time.Minute
)

// What a person can do something about.
var (
	ErrChanged   = &accounts.Error{Code: "update_changed"} // it isn't offered any more
	ErrNoSpace   = &accounts.Error{Code: "no_space"}
	ErrUntrusted = &accounts.Error{Code: "update_untrusted"}
	// ErrUnreachable means that acasa-hostd has no list that is new enough.
	ErrUnreachable = &accounts.Error{Code: "update_unreachable"}
)

// Why a job ended.
var (
	errStopped   = &jobs.Error{Code: "stopped"}
	errProofGone = &jobs.Error{Code: "proof_gone"} // the admin has to give their password again
	errWentBack  = &jobs.Error{Code: "went_back"}
	errHostDown  = &jobs.Error{Code: accounts.ErrHostDown.Code}
)

// Updating tells every open page that the server goes away for a moment. An
// empty version means that it doesn't happen after all.
type Updating struct{ Version string }

type input struct {
	Version string `json:"version"`
	After   int64  `json:"after"` // the last number in the audit log before it
}

// Kind is the job that downloads a version, and waits for the end of the update.
// That end comes when acasad has been replaced, so the job begins again.
func (s *Service) Kind() jobs.Kind { return jobs.Kind{Name: JobKind, Again: true, Run: s.run} }

// UseJobs needs the service that knows Kind.
func (s *Service) UseJobs(j *jobs.Service) { s.jobs = j }

func planFor(version string) *hostdv1.MakePlanRequest {
	return &hostdv1.MakePlanRequest{Action: &hostdv1.MakePlanRequest_UpdateAcasa{UpdateAcasa: &hostdv1.UpdateAcasa{Version: version}}}
}

// Start downloads and installs the version that the admin has seen. The password
// goes to acasa-hostd, which approves exactly this version for an hour.
func (s *Service) Start(ctx context.Context, who accounts.Session, address, text, version string) (Status, error) {
	now, err := s.Status(ctx)
	if err != nil {
		return Status{}, err
	}
	switch {
	case now.Job != nil && now.Job.State == jobs.Running:
		return Status{}, accounts.ErrUpdating
	case now.Offer == nil || now.Offer.Version != version:
		return Status{}, ErrChanged
	case now.Offer.Missing > 0:
		return Status{}, ErrNoSpace
	}
	in := input{Version: version, After: s.history.last()}
	if err := s.Accounts.Prove(ctx, who, address, text, planFor(version)); err != nil {
		switch accounts.HostReason(err) {
		case "NOT_OFFERED", "NO_CHANNEL":
			return Status{}, ErrChanged
		case "NO_SPACE":
			return Status{}, ErrNoSpace
		case "LIST_ENDED", "LIST_MISSING", "LIST_OLD":
			return Status{}, ErrUnreachable
		case "LIST_UNTRUSTED", "LIST_CLOCK":
			return Status{}, ErrUntrusted
		}
		return Status{}, err
	}
	// The browser may be gone already, but the admin has decided.
	ctx = context.WithoutCancel(ctx)
	if _, err := s.jobs.Start(ctx, JobKind, subject, who.Account.ID, in); err != nil {
		if errors.Is(err, jobs.ErrBusy) {
			err = accounts.ErrUpdating
		}
		return Status{}, err
	}
	return s.tell(ctx)
}

// Stop ends the download, and nothing has changed. After that, it is too late.
func (s *Service) Stop(ctx context.Context) error {
	// First, because the job may ask acasa-hostd before this has its answer.
	s.setStopped(true)
	if _, err := s.Host.CancelUpdate(ctx, &hostdv1.CancelUpdateRequest{}); err != nil {
		s.setStopped(false)
		if accounts.HostReason(err) == "UPDATE_OPEN" {
			return accounts.ErrUpdating
		}
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stop != nil {
		s.stop()
	}
	return nil
}

// SawResult is for a result that an admin has read. It isn't shown again.
func (s *Service) SawResult(ctx context.Context, number int64) (Status, error) {
	if err := s.write(ctx, func(q *store.Queries) error { return q.SetSeenResult(ctx, number) }); err != nil {
		return Status{}, err
	}
	return s.tell(ctx)
}

// job returns the newest one, if it matters.
func (s *Service) job(ctx context.Context) (*jobs.Job, error) {
	if s.jobs == nil {
		return nil, nil
	}
	list, err := s.jobs.List(ctx, "")
	if err != nil {
		return nil, err
	}
	for _, j := range list {
		if j.Kind != JobKind {
			continue
		}
		if j.State == jobs.Running || j.State == jobs.Failed && s.now().Sub(j.FinishedAt) < shown {
			return &j, nil
		}
		break
	}
	return nil, nil
}

func (s *Service) setStop(stop func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stop, s.stopped = stop, false
}

func (s *Service) setStopped(stopped bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = stopped
}

func (s *Service) wasStopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}

// run finds out each time from acasa-hostd how far everything is, because it may
// begin again at any moment.
func (s *Service) run(ctx context.Context, w *jobs.Work) (err error) {
	var in input
	if err := w.Input(&in); err != nil {
		return err
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	s.setStop(func() { stop(errStopped) })
	defer s.setStop(nil)

	told := false
	defer func() {
		if told && err != nil && ctx.Err() == nil {
			s.Hub.Publish(live.Event{Key: "updating", Data: Updating{}, Everybody: true})
		}
	}()
	restarted := false
	for lastAnswer := time.Now(); ; {
		now, err := s.Host.GetUpdate(ctx, &hostdv1.GetUpdateRequest{})
		// The updater writes how it ended before it has cleaned up. Until then, the
		// update is still open, and nobody could start another one.
		if err == nil && now.GetState() != hostdv1.UpdateState_UPDATE_STATE_INSTALLING {
			// After GetUpdate, so that an update that has just ended is in it.
			var history went
			if history, err = s.history.read(ctx, s.Host); err == nil {
				// Also one that somebody started in the terminal meanwhile.
				if r := history.last; r != nil && r.Number > in.After {
					if !r.Worked {
						return errWentBack
					}
					return nil
				}
			}
		}
		switch {
		case ctx.Err() != nil:
			return context.Cause(ctx)
		case err != nil && time.Since(lastAnswer) > hostGone:
			return errHostDown
		case err != nil: // it restarts, too
		case now.GetState() == hostdv1.UpdateState_UPDATE_STATE_INSTALLING:
			lastAnswer = time.Now()
			w.Progress("installing", 0, 0)
			if !told {
				told = true
				s.Hub.Publish(live.Event{Key: "updating", Data: Updating{Version: in.Version}, Everybody: true})
			}
		case now.GetState() == hostdv1.UpdateState_UPDATE_STATE_APPROVED && now.GetVersion() == in.Version:
			lastAnswer = time.Now()
			err := s.download(ctx, w, now)
			switch accounts.HostReason(err) {
			case "WRONG_CHECKSUM", "TOO_LONG":
				// What was here from before may be damaged, for example by a power cut.
				if now.GetReceived() == 0 || restarted {
					return &jobs.Error{Code: ErrUntrusted.Code}
				}
				restarted = true
			case "NO_SPACE":
				return &jobs.Error{Code: ErrNoSpace.Code}
			case "FAILED":
				return err
			}
			if err != nil {
				slog.Warn("the download of a new version stopped", "error", err)
			} else {
				continue // to say at once that it installs
			}
		case s.wasStopped():
			return errStopped
		default:
			return errProofGone
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(pause):
		}
	}
}

// download passes the archive on to acasa-hostd, which has its size and its
// checksum from the list.
func (s *Service) download(ctx context.Context, w *jobs.Work, now *hostdv1.GetUpdateResponse) error {
	ctx, stop := context.WithDeadline(ctx, now.GetExpiresAt().AsTime())
	defer stop()
	stream, err := s.Host.SendRelease(ctx)
	if err != nil {
		return err
	}
	from, size := now.GetReceived(), now.GetSize()
	w.Progress("downloading", from, size)
	err = s.Source.Archive(ctx, now.GetVersion(), from, size, time.Hour, func(data []byte) error {
		if err := stream.Send(&hostdv1.SendReleaseRequest{Offset: from, Data: data}); err != nil {
			return err
		}
		from += int64(len(data))
		w.Progress("downloading", from, size)
		return nil
	})
	if err != nil && !errors.Is(err, io.EOF) { // EOF means that acasa-hostd has more to say
		return err
	}
	res, err := stream.CloseAndRecv()
	if err == nil && !res.GetStarted() {
		err = status.Error(codes.Aborted, "a part of the archive is missing")
	}
	return err
}
