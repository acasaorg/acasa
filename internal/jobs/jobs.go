// Package jobs runs long work, shows its progress, and finds a clean end for it
// when acasad stops in the middle.
package jobs

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/jobs/store"
	"github.com/acasaorg/acasa/internal/live"
)

const (
	kept    = 365 * 24 * time.Hour
	maxList = 200
)

// State says whether a job is still running.
type State string

// The states. Only a running job changes again.
const (
	Running State = "running"
	Done    State = "done"
	Failed  State = "failed"
	// Interrupted means that acasad stopped in the middle, and that this kind of
	// job can't go on by itself.
	Interrupted State = "interrupted"
)

// Job is one piece of long work.
type Job struct {
	ID         string
	Kind       string
	Subject    string
	State      State
	ErrorCode  string // only for Failed
	Step       string // a code that the apps translate
	Done       int64
	Total      int64  // 0 when nobody knows
	Account    string // who started it. Empty is acasa itself
	CreatedAt  time.Time
	FinishedAt time.Time // zero while it runs
}

// Kind is one sort of job. Features bring their own.
type Kind struct {
	Name string
	// Again runs the job from the beginning after a restart. Run must then find
	// out itself what is already done.
	Again bool
	Run   func(ctx context.Context, w *Work) error
}

// Error is a failure that a person can understand. Any other error becomes
// "internal_error" for the person, and a line in the log.
type Error struct{ Code string }

func (e *Error) Error() string { return e.Code }

// ErrBusy says that a job already works on the same subject.
var ErrBusy = errors.New("jobs: another job works on this")

// Service runs the jobs.
type Service struct {
	db    *database.DB
	read  *store.Queries
	hub   *live.Hub
	kinds map[string]Kind
	now   func() time.Time

	ctx  context.Context // ends when acasad stops
	stop context.CancelFunc
	wg   sync.WaitGroup

	mu      sync.Mutex
	stopped bool
	running map[string]*Job // with the progress, which is saved only at the end
}

// New needs every kind of job, or old jobs of a missing one can't go on.
func New(db *database.DB, hub *live.Hub, kinds ...Kind) *Service {
	s := &Service{db: db, read: store.New(db.Read()), hub: hub, kinds: map[string]Kind{}, now: time.Now, running: map[string]*Job{}}
	s.ctx, s.stop = context.WithCancel(context.Background())
	for _, k := range kinds {
		s.kinds[k.Name] = k
	}
	return s
}

// Resume finds an end for the jobs that were running when acasad stopped. Call
// it once, before anything starts a job.
func (s *Service) Resume(ctx context.Context) error {
	rows, err := s.read.ListRunningJobs(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		job := fromStore(row)
		if kind, ok := s.kinds[row.Kind]; ok && kind.Again {
			if err := s.run(kind, &job, []byte(row.Input)); err != nil {
				return err
			}
			continue
		}
		job.State = Interrupted
		if err := s.finish(ctx, &job); err != nil {
			return err
		}
	}
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		return store.New(tx).DeleteOldJobs(ctx, s.now().Add(-kept).UnixMilli())
	})
}

// Start saves a job and runs it. The subject is what it works on, such as an
// app: a second job for it is refused with ErrBusy. The input must not hold
// secrets, because it is saved. An empty account means acasa itself.
func (s *Service) Start(ctx context.Context, kind, subject, account string, input any) (Job, error) {
	k, ok := s.kinds[kind]
	if !ok {
		return Job{}, fmt.Errorf("jobs: unknown kind %q", kind)
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return Job{}, err
	}
	job := Job{ID: rand.Text(), Kind: kind, Subject: subject, State: Running, Account: account, CreatedAt: time.UnixMilli(s.now().UnixMilli())}
	err = s.db.Write(ctx, func(tx *sql.Tx) error {
		q := store.New(tx)
		busy, err := q.IsSubjectBusy(ctx, subject)
		if err != nil {
			return err
		}
		if busy {
			return ErrBusy
		}
		return q.CreateJob(ctx, store.CreateJobParams{
			ID: job.ID, Kind: kind, Subject: subject, Input: string(raw),
			AccountID: sql.NullString{String: account, Valid: account != ""}, CreatedAt: job.CreatedAt.UnixMilli(),
		})
	})
	if err != nil {
		return Job{}, err
	}
	started := job
	return started, s.run(k, &job, raw)
}

func (s *Service) run(kind Kind, job *Job, input []byte) error {
	s.mu.Lock()
	if s.stopped { // the job is saved, and the next start takes care of it
		s.mu.Unlock()
		return live.ErrClosed
	}
	s.running[job.ID] = job
	s.wg.Go(func() { s.work(kind, job, input) })
	s.publish(*job)
	s.mu.Unlock()
	return nil
}

func (s *Service) work(kind Kind, job *Job, input []byte) {
	err := safely(func() error { return kind.Run(s.ctx, &Work{service: s, job: job, input: input}) })

	s.mu.Lock()
	end := *job
	s.mu.Unlock()
	var known *Error
	switch {
	case err == nil:
		end.State = Done
	case s.ctx.Err() != nil && kind.Again:
		s.forget(job.ID)
		return // stays "running" in the database, and runs again after the restart
	case s.ctx.Err() != nil:
		end.State = Interrupted
	case errors.As(err, &known):
		end.State, end.ErrorCode = Failed, known.Code
	default:
		end.State, end.ErrorCode = Failed, "internal_error"
	}
	if end.State == Failed {
		slog.Error("a job failed", "job", job.ID, "kind", job.Kind, "subject", job.Subject, "error", err)
	}
	// Also while acasad stops, so not with s.ctx.
	if err := s.finish(context.Background(), &end); err != nil {
		slog.Error("the end of a job can't be saved", "job", job.ID, "state", end.State, "error", err)
	}
}

// safely turns a panic into an error, so that one job can't stop acasad.
func safely(run func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v\n%s", p, debug.Stack())
		}
	}()
	return run()
}

func (s *Service) forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.running, id)
}

// finish saves the end first and tells it afterwards.
func (s *Service) finish(ctx context.Context, job *Job) error {
	job.FinishedAt = time.UnixMilli(s.now().UnixMilli())
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		return store.New(tx).FinishJob(ctx, store.FinishJobParams{
			ID: job.ID, State: string(job.State), ErrorCode: job.ErrorCode, Step: job.Step, Done: job.Done, Total: job.Total,
			FinishedAt: sql.NullInt64{Int64: job.FinishedAt.UnixMilli(), Valid: true},
		})
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.running, job.ID)
	s.publish(*job)
	return err
}

func (s *Service) publish(job Job) {
	s.hub.Publish(live.Event{Key: "job " + job.ID, Data: job, Account: job.Account})
}

// Close asks every job to stop, and waits until it did.
func (s *Service) Close() {
	s.mu.Lock()
	s.stopped = true
	s.mu.Unlock()
	s.stop()
	s.wg.Wait()
}

// List returns the newest jobs, running ones with their progress. An empty
// account sees all of them.
func (s *Service) List(ctx context.Context, account string) ([]Job, error) {
	var rows []store.Job
	var err error
	if account == "" {
		rows, err = s.read.ListJobs(ctx, maxList)
	} else {
		rows, err = s.read.ListJobsOf(ctx, store.ListJobsOfParams{AccountID: sql.NullString{String: account, Valid: true}, Limit: maxList})
	}
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list := make([]Job, len(rows))
	for i, row := range rows {
		list[i] = fromStore(row)
		if job, ok := s.running[row.ID]; ok && list[i].State == Running {
			list[i] = *job
		}
	}
	return list, nil
}

func fromStore(row store.Job) Job {
	job := Job{
		ID: row.ID, Kind: row.Kind, Subject: row.Subject, State: State(row.State), ErrorCode: row.ErrorCode, Step: row.Step,
		Done: row.Done, Total: row.Total, Account: row.AccountID.String, CreatedAt: time.UnixMilli(row.CreatedAt),
	}
	if row.FinishedAt.Valid {
		job.FinishedAt = time.UnixMilli(row.FinishedAt.Int64)
	}
	return job
}

// Work is what a running job gets.
type Work struct {
	service *Service
	job     *Job
	input   []byte
}

// Input reads what Start was given.
func (w *Work) Input(into any) error { return json.Unmarshal(w.input, into) }

// Progress says what happens now. The step is a code, such as "downloading".
// The total is 0 when nobody knows it.
func (w *Work) Progress(step string, done, total int64) {
	w.service.mu.Lock()
	defer w.service.mu.Unlock()
	w.job.Step, w.job.Done, w.job.Total = step, done, total
	w.service.publish(*w.job)
}
