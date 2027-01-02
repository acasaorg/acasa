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
	"maps"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/jobs/store"
	"github.com/acasaorg/acasa/internal/live"
)

const (
	kept    = 365 * 24 * time.Hour
	maxList = 200
	// A job that ends acasad each time, for example by using all memory, must
	// not do so forever.
	maxRestarts = 5
	saveEvery   = 5 * time.Minute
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
	// out itself what is already done, even when it is everything.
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
	unsaved map[string]Job  // finished, but the disk refused to save it
}

// New needs every kind of job, or old jobs of a missing one can't go on.
func New(db *database.DB, hub *live.Hub, kinds ...Kind) *Service {
	s := &Service{db: db, read: store.New(db.Read()), hub: hub, kinds: map[string]Kind{}, now: time.Now, running: map[string]*Job{}, unsaved: map[string]Job{}}
	s.ctx, s.stop = context.WithCancel(context.Background())
	for _, k := range kinds {
		s.kinds[k.Name] = k
	}
	return s
}

// Resume finds an end for the jobs that were running when acasad stopped. Call
// it once, before anything starts a job. Problems go to the log only: somebody
// with a full disk needs the web interface more than ever.
func (s *Service) Resume(ctx context.Context) {
	rows, err := s.read.ListRunningJobs(ctx)
	if err != nil {
		slog.Error("the jobs of last time can't be read", "error", err)
	}
	for _, row := range rows {
		job := fromStore(row)
		if ctx.Err() != nil {
			return // acasad stops already, and the next start does this
		}
		if kind, ok := s.kinds[row.Kind]; ok && kind.Again && s.mayRestart(row.ID) {
			s.run(kind, &job, []byte(row.Input))
			continue
		}
		job.State = Interrupted
		s.finish(ctx, job)
	}
	err = s.db.Write(ctx, func(tx *sql.Tx) error {
		return store.New(tx).DeleteOldJobs(ctx, s.now().Add(-kept).UnixMilli())
	})
	if err != nil {
		slog.Error("old jobs can't be deleted", "error", err)
	}
	s.wg.Go(func() { s.keepSaving(saveEvery) })
}

// keepSaving saves ends as soon as the disk has space again, also when nobody
// starts another job.
func (s *Service) keepSaving(every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
			s.saveEnds(s.ctx)
		}
	}
}

func (s *Service) mayRestart(id string) bool {
	ctx := context.Background() // or a stop in this moment would end the job for good
	var restarts int64
	err := s.db.Write(ctx, func(tx *sql.Tx) (err error) {
		restarts, err = store.New(tx).RestartJob(ctx, id)
		return err
	})
	if err != nil {
		slog.Error("a job can't begin again", "job", id, "error", err)
	}
	return err == nil && restarts <= maxRestarts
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
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return Job{}, live.ErrClosed
	}
	s.wg.Add(1) // Close waits, so a saved job also runs
	s.mu.Unlock()
	defer s.wg.Done()

	s.saveEnds(ctx) // one of them may block this subject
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
	s.run(k, &job, raw)
	return started, nil
}

func (s *Service) run(kind Kind, job *Job, input []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running[job.ID] = job
	s.wg.Go(func() { s.work(kind, job, input) })
	s.publish(*job)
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
		s.pause(job.ID)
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
	s.finish(context.Background(), end)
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

// pause also forgets the restarts: only stops without a word, one after the
// other, say that the job itself is the problem.
func (s *Service) pause(id string) {
	err := s.db.Write(context.Background(), func(tx *sql.Tx) error { return store.New(tx).ForgetRestarts(context.Background(), id) })
	if err != nil {
		slog.Error("the restarts of a job can't be reset", "job", id, "error", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.running, id)
}

// finish saves the end first and tells it afterwards. When the disk is full, the
// end stays in memory, and saveEnds tries again.
func (s *Service) finish(ctx context.Context, job Job) {
	job.FinishedAt = time.UnixMilli(s.now().UnixMilli())
	err := s.save(ctx, job)
	if err != nil {
		slog.Error("the end of a job can't be saved yet", "job", job.ID, "state", job.State, "error", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.unsaved[job.ID] = job
	}
	delete(s.running, job.ID)
	s.publish(job)
}

func (s *Service) saveEnds(ctx context.Context) {
	s.mu.Lock()
	ends := slices.Collect(maps.Values(s.unsaved))
	s.mu.Unlock()
	for _, job := range ends {
		if err := s.save(ctx, job); err != nil {
			slog.Error("the end of a job still can't be saved", "job", job.ID, "error", err)
			return
		}
		s.mu.Lock()
		delete(s.unsaved, job.ID)
		s.mu.Unlock()
	}
}

func (s *Service) save(ctx context.Context, job Job) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		return store.New(tx).FinishJob(ctx, store.FinishJobParams{
			ID: job.ID, State: string(job.State), ErrorCode: job.ErrorCode, Step: job.Step, Done: job.Done, Total: job.Total,
			FinishedAt: sql.NullInt64{Int64: job.FinishedAt.UnixMilli(), Valid: true},
		})
	})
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
	s.saveEnds(context.Background())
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
	return s.current(rows), nil
}

// Before returns the jobs of everybody that come after this one in List, which
// are the older ones. A job from the far future gives the newest.
func (s *Service) Before(ctx context.Context, job Job, limit int) ([]Job, error) {
	rows, err := s.read.ListJobsBefore(ctx, store.ListJobsBeforeParams{CreatedAt: job.CreatedAt.UnixMilli(), ID: job.ID, Max: int64(limit)})
	if err != nil {
		return nil, err
	}
	return s.current(rows), nil
}

// Newest returns the newest job of each subject that begins with this, such as
// "app:", by its subject.
func (s *Service) Newest(ctx context.Context, subjects string) (map[string]Job, error) {
	rows, err := s.read.ListNewestJobs(ctx, subjects+"*")
	if err != nil {
		return nil, err
	}
	out := make(map[string]Job, len(rows))
	for _, job := range s.current(rows) {
		out[job.Subject] = job
	}
	return out, nil
}

// current adds what the database doesn't know yet.
func (s *Service) current(rows []store.Job) []Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := make([]Job, len(rows))
	for i, row := range rows {
		list[i] = fromStore(row)
		if job, ok := s.running[row.ID]; ok && list[i].State == Running {
			list[i] = *job
		}
		if job, ok := s.unsaved[row.ID]; ok {
			list[i] = job
		}
	}
	return list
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
	if w.service.running[w.job.ID] != w.job {
		return // a part of the job goes on after its end
	}
	w.job.Step, w.job.Done, w.job.Total = step, done, total
	w.service.publish(*w.job)
}
