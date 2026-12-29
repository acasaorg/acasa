package notifications

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/notifications/store"
)

// pauses come after each failed try, about three days in all. Counting tries and
// not days keeps a wrong clock from ending them early.
var pauses = []time.Duration{
	time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 3 * time.Hour,
	6 * time.Hour, 12 * time.Hour, 24 * time.Hour, 24 * time.Hour,
}

const (
	longestPause = 24 * time.Hour
	saveTimeout  = 5 * time.Second
	// lookAgain is also how soon a changed clock is noticed.
	lookAgain = time.Minute
	// maxUnsaved limits the memory while the database can't be written.
	maxUnsaved = 100
)

// waiting is one alert that one channel hasn't received yet.
type waiting struct {
	alert    Alert
	channel  string
	attempts int
	next     time.Time
}

func (w *waiting) due(now time.Time) bool {
	// Further away than any pause: the clock was ahead and went back.
	return !now.Before(w.next) || w.next.Sub(now) > longestPause
}

type delivery struct{ alert, channel string }

// outcome is what one try changes in the database.
type outcome struct {
	code     string // "" when it was sent
	at       int64
	attempts int
	next     int64 // 0 when nothing more is tried
	gone     bool  // the channel is off, or one of both was deleted, so there was no try
}

// Resume deletes old alerts and goes on with what was waiting when acasad stopped.
func (s *Service) Resume(ctx context.Context) {
	s.Prune(ctx)
	s.mu.Lock()
	s.resume = true
	s.mu.Unlock()
	s.load(ctx)
	s.dispatch()
	s.poke()
}

func (s *Service) load(ctx context.Context) {
	s.rememberChannels(ctx)
	rows, err := s.read.ListWaiting(ctx)
	if err != nil {
		slog.Error("the alerts that are still to be sent can't be read", "error", err)
		return // the loop tries again
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resume = false
	for _, row := range rows {
		s.enqueue(&waiting{alertFromStore(row.Alert), row.ChannelID, int(row.Attempts), time.UnixMilli(row.NextAt)})
	}
}

// rememberChannels keeps a copy for the time when the database can't be read.
func (s *Service) rememberChannels(ctx context.Context) {
	channels, err := s.read.ListEnabledChannels(ctx)
	if err != nil {
		slog.Error("notification channels can't be read", "error", err)
		return
	}
	s.mu.Lock()
	s.channels = channels
	s.mu.Unlock()
}

func targets(channels []store.NotificationChannel, severity, recoveredFrom Severity) []string {
	var ids []string
	for _, ch := range channels {
		minSev := Severity(ch.MinSeverity)
		if severity.AtLeast(minSev) || (recoveredFrom != "" && recoveredFrom.AtLeast(minSev)) {
			ids = append(ids, ch.ID)
		}
	}
	return ids
}

// hold keeps an alert that the database couldn't take. It is sent all the same:
// the alert may be about this very disk.
func (s *Service) hold(alert Alert, recoveredFrom Severity) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || len(s.unsaved) >= maxUnsaved {
		return false
	}
	s.unsaved = append(s.unsaved, alert)
	if alert.AccountID == "" {
		for _, id := range targets(s.channels, alert.Severity, recoveredFrom) {
			s.enqueue(&waiting{alert: alert, channel: id, next: alert.CreatedAt})
		}
	}
	return true
}

// enqueue needs s.mu.
func (s *Service) enqueue(w *waiting) {
	if !slices.ContainsFunc(s.queue, func(o *waiting) bool { return o.alert.ID == w.alert.ID && o.channel == w.channel }) {
		s.queue = append(s.queue, w)
	}
}

// loop waits for the next try. The sending itself happens beside it, so that one
// slow channel doesn't hold up the others.
func (s *Service) loop() {
	defer close(s.stopped)
	for {
		var timer <-chan time.Time
		if d := s.untilNext(); d > 0 {
			timer = time.After(d)
		}
		select {
		case <-s.ctx.Done():
			return
		case <-s.wake:
		case <-timer:
		}
		s.mu.Lock()
		resume := s.resume
		s.mu.Unlock()
		if resume {
			s.load(s.ctx)
		}
		s.flush(s.ctx)
		s.dispatch()
	}
}

func (s *Service) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// untilNext is 0 when nothing waits.
func (s *Service) untilNext() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queue) == 0 {
		if s.resume || len(s.unsaved) > 0 || len(s.outcomes) > 0 {
			return lookAgain
		}
		return 0
	}
	now, wait := s.now(), lookAgain
	for _, w := range s.queue {
		if !s.busy[w.channel] {
			wait = min(wait, w.next.Sub(now))
		}
	}
	return max(wait, 100*time.Millisecond)
}

// dispatch starts everything that is due, one message at a time for each channel.
func (s *Service) dispatch() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || len(s.queue) == 0 {
		return
	}
	now := s.now()
	due := map[string][]*waiting{}
	for _, w := range s.queue {
		if !s.busy[w.channel] && w.due(now) {
			due[w.channel] = append(due[w.channel], w)
		}
	}
	for channel, list := range due {
		s.busy[channel] = true
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.send(channel, list)
			s.mu.Lock()
			delete(s.busy, channel)
			s.mu.Unlock()
			s.poke()
		}()
	}
}

func (s *Service) send(channel string, list []*waiting) {
	for _, w := range list {
		s.mu.Lock()
		stillWaits := slices.Contains(s.queue, w)
		s.mu.Unlock()
		if !stillWaits {
			continue // somebody deleted the alert
		}
		row, ok := s.channelNow(channel)
		if !ok || s.isGone(w.alert.ID) {
			s.finish(w, outcome{gone: true})
			continue
		}
		err := s.try(row, w.alert)
		// A stop isn't a failure. It is sent after the next start.
		if s.ctx.Err() != nil {
			return
		}
		if errors.Is(err, context.Canceled) {
			s.mu.Lock()
			w.next = s.now().Add(pauses[0])
			s.mu.Unlock()
			continue
		}
		code := errorCode(err)
		if code != "" {
			slog.Warn("notification delivery failed", "alert", w.alert.ID, "channel", row.ID, "kind", row.Kind, "code", code, "attempt", w.attempts+1)
		}
		s.finish(w, outcome{code: code})
	}
}

// channelNow returns the channel as it is now, because an admin may have
// corrected or switched it off while the alert waited.
func (s *Service) channelNow(id string) (store.NotificationChannel, bool) {
	ctx, cancel := context.WithTimeout(s.ctx, saveTimeout)
	defer cancel()
	row, err := s.read.GetChannel(ctx, id)
	if err == nil {
		return row, row.Enabled != 0
	}
	if errors.Is(err, sql.ErrNoRows) {
		return store.NotificationChannel{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ch := range s.channels {
		if ch.ID == id {
			return ch, true
		}
	}
	return store.NotificationChannel{ID: id}, true // fails, and is tried again
}

// isGone is for alerts that went away with their account.
func (s *Service) isGone(alert string) bool {
	s.mu.Lock()
	unsaved := slices.ContainsFunc(s.unsaved, func(a Alert) bool { return a.ID == alert })
	s.mu.Unlock()
	if unsaved {
		return false
	}
	ctx, cancel := context.WithTimeout(s.ctx, saveTimeout)
	defer cancel()
	_, err := s.read.GetAlert(ctx, alert)
	return errors.Is(err, sql.ErrNoRows)
}

func (s *Service) try(row store.NotificationChannel, alert Alert) error {
	var cfg ChannelConfig
	if err := json.Unmarshal([]byte(row.Config), &cfg); err != nil {
		return ErrInvalidChannel
	}
	sender, err := s.build(Kind(row.Kind), cfg, row.Secret)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(s.ctx, s.sendTimeout)
	defer cancel()
	return sender.Send(ctx, alert)
}

func (s *Service) finish(w *waiting, o outcome) {
	s.mu.Lock()
	now := s.now()
	w.attempts++
	o.at, o.attempts = now.UnixMilli(), w.attempts
	if o.code != "" && w.attempts <= len(pauses) {
		w.next = now.Add(pauses[w.attempts-1])
		o.next = w.next.UnixMilli()
	} else {
		s.queue = slices.DeleteFunc(s.queue, func(other *waiting) bool { return other == w })
	}
	if o.code == "" && !o.gone {
		s.hurry(w.channel) // it works again
	}
	s.outcomes[delivery{w.alert.ID, w.channel}] = o
	s.mu.Unlock()
	s.flush(s.ctx)
}

// hurry makes everything due that waits for this channel. It needs s.mu.
func (s *Service) hurry(channel string) {
	now := s.now()
	for _, w := range s.queue {
		if w.channel == channel {
			w.next = now
		}
	}
}

// forget is for alerts and channels that somebody deleted. The database forgets
// them by itself.
func (s *Service) forget(gone func(delivery) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queue = slices.DeleteFunc(s.queue, func(w *waiting) bool { return gone(delivery{w.alert.ID, w.channel}) })
	for d := range s.outcomes {
		if gone(d) {
			delete(s.outcomes, d)
		}
	}
}

// flush writes what the database doesn't know yet. What fails stays in memory.
func (s *Service) flush(ctx context.Context) {
	s.flushing.Lock()
	defer s.flushing.Unlock()

	s.mu.Lock()
	unsaved := slices.Clone(s.unsaved)
	s.mu.Unlock()
	for _, alert := range unsaved {
		s.mu.Lock()
		var rows []store.CreateWaitingParams
		for _, w := range s.queue {
			if w.alert.ID == alert.ID {
				rows = append(rows, store.CreateWaitingParams{AlertID: alert.ID, ChannelID: w.channel, Attempts: int64(w.attempts), NextAt: w.next.UnixMilli()})
			}
		}
		s.mu.Unlock()
		err := s.write(ctx, func(ctx context.Context, q *store.Queries) error {
			if err := createAlert(ctx, q, alert); err != nil {
				return err
			}
			for _, row := range rows {
				if _, err := q.GetChannel(ctx, row.ChannelID); errors.Is(err, sql.ErrNoRows) {
					continue // deleted in the meantime
				}
				if err := q.CreateWaiting(ctx, row); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil && !database.IsRefused(err) {
			return // the rest would fail too
		}
		s.mu.Lock()
		s.unsaved = slices.DeleteFunc(s.unsaved, func(a Alert) bool { return a.ID == alert.ID })
		s.mu.Unlock()
		if err == nil {
			s.publish(alert)
		}
	}

	s.mu.Lock()
	outcomes := make(map[delivery]outcome, len(s.outcomes))
	for d, o := range s.outcomes {
		if !slices.ContainsFunc(s.unsaved, func(a Alert) bool { return a.ID == d.alert }) {
			outcomes[d] = o
		}
	}
	s.mu.Unlock()
	for d, o := range outcomes {
		err := s.write(ctx, func(ctx context.Context, q *store.Queries) error { return saveOutcome(ctx, q, d, o) })
		if err != nil && !database.IsRefused(err) {
			slog.Error("the result of sending an alert can't be saved", "alert", d.alert, "channel", d.channel, "error", err)
			return
		}
		s.mu.Lock()
		if s.outcomes[d] == o {
			delete(s.outcomes, d)
		}
		s.mu.Unlock()
	}
}

func (s *Service) write(ctx context.Context, fn func(context.Context, *store.Queries) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	return s.db.Write(ctx, func(tx *sql.Tx) error { return fn(ctx, store.New(tx)) })
}

func saveOutcome(ctx context.Context, q *store.Queries, d delivery, o outcome) error {
	if o.next == 0 {
		if err := q.DeleteWaiting(ctx, store.DeleteWaitingParams{AlertID: d.alert, ChannelID: d.channel}); err != nil {
			return err
		}
	} else if err := q.UpdateWaiting(ctx, store.UpdateWaitingParams{
		Attempts: int64(o.attempts), NextAt: o.next, AlertID: d.alert, ChannelID: d.channel,
	}); err != nil {
		return err
	}
	if o.gone {
		return nil
	}
	state, sentAt := "failed", int64(0)
	if o.code == "" {
		state, sentAt = "sent", o.at
	}
	if err := q.RecordChannelResult(ctx, store.RecordChannelResultParams{
		LastErrorCode: o.code, Column2: sentAt, LastSentAt: sql.NullInt64{Int64: sentAt, Valid: sentAt != 0}, ID: d.channel,
	}); err != nil {
		return err
	}
	if _, err := q.GetAlert(ctx, d.alert); errors.Is(err, sql.ErrNoRows) {
		return nil // deleted while it was sent
	}
	return q.UpsertDelivery(ctx, store.UpsertDeliveryParams{
		AlertID: d.alert, ChannelID: d.channel, State: state, ErrorCode: o.code, AttemptedAt: o.at,
	})
}

func createAlert(ctx context.Context, q *store.Queries, alert Alert) error {
	params, err := json.Marshal(alert.Params)
	if err != nil {
		return err
	}
	return q.CreateAlert(ctx, store.CreateAlertParams{
		ID:        alert.ID,
		AccountID: sql.NullString{String: alert.AccountID, Valid: alert.AccountID != ""},
		Severity:  string(alert.Severity),
		Code:      alert.Code,
		Params:    string(params),
		CreatedAt: alert.CreatedAt.UnixMilli(),
	})
}
