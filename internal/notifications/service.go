package notifications

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/live"
	"github.com/acasaorg/acasa/internal/notifications/store"
)

const (
	defaultSendTimeout = 10 * time.Second
	defaultListLimit   = 100
	maxListLimit       = 200
	kept               = 365 * 24 * time.Hour
	alwaysKept         = 500
)

// Service stores alerts in the inbox and delivers them to enabled channels.
type Service struct {
	db          *database.DB
	read        *store.Queries
	hub         *live.Hub
	httpClient  *http.Client
	now         func() time.Time
	sendTimeout time.Duration
	build       func(kind Kind, cfg ChannelConfig, secret string) (Channel, error)

	ctx     context.Context
	stop    context.CancelFunc
	wg      sync.WaitGroup // what is being sent
	wake    chan struct{}
	stopped chan struct{} // closed when the loop has ended

	flushing sync.Mutex // only one writes at a time what the database is missing

	mu       sync.Mutex
	closed   bool
	resume   bool // what waited before the start isn't read yet
	queue    []*waiting
	busy     map[string]bool // channels that are sending
	channels []store.NotificationChannel
	unsaved  []Alert
	outcomes map[delivery]outcome
}

// New creates a notifications service backed by db and publishing live alert
// events to hub (which may be nil in tests).
func New(db *database.DB, hub *live.Hub) *Service {
	ctx, stop := context.WithCancel(context.Background())
	client := defaultHTTPClient()
	s := &Service{
		db:          db,
		read:        store.New(db.Read()),
		hub:         hub,
		httpClient:  client,
		now:         time.Now,
		sendTimeout: defaultSendTimeout,
		build: func(kind Kind, cfg ChannelConfig, secret string) (Channel, error) {
			return buildChannel(kind, cfg, secret, client)
		},
		ctx:      ctx,
		stop:     stop,
		wake:     make(chan struct{}, 1),
		stopped:  make(chan struct{}),
		busy:     map[string]bool{},
		outcomes: map[delivery]outcome{},
	}
	go s.loop()
	return s
}

// Prune removes alerts older than one year, but never the newest 500: with a
// wrong clock, all could look old. Errors are logged only so startup is never
// blocked by retention cleanup.
func (s *Service) Prune(ctx context.Context) {
	cutoff := s.now().Add(-kept).UnixMilli()
	if err := s.db.Write(ctx, func(tx *sql.Tx) error {
		return store.New(tx).DeleteOldAlerts(ctx, store.DeleteOldAlertsParams{Before: cutoff, Always: alwaysKept})
	}); err != nil {
		slog.Error("old alerts can't be deleted", "error", err)
	}
}

// Close stops in-flight deliveries and waits for them. What wasn't sent stays in
// the database for the next start.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.stop()
	s.wg.Wait()
	<-s.stopped
	s.flush(s.ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.unsaved) > 0 {
		slog.Error("alerts are lost, because the database can't be written", "alerts", len(s.unsaved))
		s.unsaved = nil
	}
}

// Notify writes the alert to the inbox, together with the channels that should
// get it, publishes it to live readers, and sends it beside. A channel that fails
// is tried again, see pauses. When the database can't be written, the alert goes
// out all the same, and reaches the inbox later.
func (s *Service) Notify(ctx context.Context, accountID string, severity Severity, code string, params map[string]string) (Alert, error) {
	code = strings.TrimSpace(code)
	if !severity.Valid() || code == "" || len(code) > maxCodeLength || hasControlChars(code) {
		return Alert{}, ErrInvalidAlert
	}
	cleanParams := make(map[string]string, len(params))
	if len(params) > maxParamEntries {
		return Alert{}, ErrInvalidAlert
	}
	for k, v := range params {
		k = strings.TrimSpace(k)
		if k == "" || hasControlChars(k) || len(v) > maxParamValue {
			return Alert{}, ErrInvalidAlert
		}
		cleanParams[k] = v
	}
	now := time.UnixMilli(s.now().UnixMilli())
	alert := Alert{
		ID:        rand.Text(),
		AccountID: accountID,
		Severity:  severity,
		Code:      code,
		Params:    cleanParams,
		CreatedAt: now,
	}
	var channels []string
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		q := store.New(tx)
		if err := createAlert(ctx, q, alert); err != nil {
			return err
		}
		enabled, err := q.ListEnabledChannels(ctx)
		if err != nil {
			return err
		}
		channels = targets(enabled, severity)
		for _, id := range channels {
			if err := q.CreateWaiting(ctx, store.CreateWaitingParams{AlertID: alert.ID, ChannelID: id, NextAt: now.UnixMilli()}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		if ctx.Err() != nil || database.IsRefused(err) || !s.hold(alert) {
			return Alert{}, err
		}
		slog.Error("an alert can't be saved, so it is only sent for now", "alert", alert.ID, "code", code, "error", err)
	} else {
		s.publish(alert)
		s.mu.Lock()
		for _, id := range channels {
			s.enqueue(&waiting{alert: alert, channel: id, next: now})
		}
		s.mu.Unlock()
	}
	s.dispatch()
	s.poke()
	return alert, nil
}

func (s *Service) publish(alert Alert) {
	if s.hub == nil {
		return
	}
	copied := alert
	copied.Params = maps.Clone(alert.Params)
	s.hub.Publish(live.Event{Key: "alert " + alert.ID, Data: copied, Account: alert.AccountID})
}

// ListAlerts returns the newest alerts. An empty accountID returns all alerts
// (for admins); a non-empty accountID returns only that account's alerts.
func (s *Service) ListAlerts(ctx context.Context, accountID string, limit int) ([]Alert, error) {
	if limit <= 0 {
		limit = defaultListLimit
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}
	var rows []store.Alert
	var err error
	if accountID == "" {
		rows, err = s.read.ListAlerts(ctx, int64(limit))
	} else {
		rows, err = s.read.ListAlertsOf(ctx, store.ListAlertsOfParams{
			AccountID: sql.NullString{String: accountID, Valid: true},
			Limit:     int64(limit),
		})
	}
	if err != nil {
		return nil, err
	}
	out := make([]Alert, len(rows))
	for i, row := range rows {
		out[i] = alertFromStore(row)
	}
	return out, nil
}

// GetAlert returns one alert if the caller may see it.
func (s *Service) GetAlert(ctx context.Context, accountID, id string) (Alert, error) {
	row, err := s.read.GetAlert(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Alert{}, ErrAlertNotFound
	}
	if err != nil {
		return Alert{}, err
	}
	if accountID != "" && row.AccountID.String != accountID {
		return Alert{}, ErrAlertNotFound
	}
	return alertFromStore(row), nil
}

// CountUnread returns the number of unread alerts visible to accountID (all when empty).
func (s *Service) CountUnread(ctx context.Context, accountID string) (int64, error) {
	if accountID == "" {
		return s.read.CountUnreadAlerts(ctx)
	}
	return s.read.CountUnreadAlertsOf(ctx, sql.NullString{String: accountID, Valid: true})
}

// MarkRead marks a single alert as read and returns its updated state.
func (s *Service) MarkRead(ctx context.Context, accountID, id string) (Alert, error) {
	now := s.now().UnixMilli()
	var row store.Alert
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		q := store.New(tx)
		var n int64
		var execErr error
		if accountID == "" {
			n, execErr = q.MarkAlertRead(ctx, store.MarkAlertReadParams{ReadAt: sql.NullInt64{Int64: now, Valid: true}, ID: id})
		} else {
			n, execErr = q.MarkAlertReadOf(ctx, store.MarkAlertReadOfParams{
				ReadAt:    sql.NullInt64{Int64: now, Valid: true},
				ID:        id,
				AccountID: sql.NullString{String: accountID, Valid: true},
			})
		}
		if execErr != nil {
			return execErr
		}
		if n == 0 {
			return ErrAlertNotFound
		}
		row, execErr = q.GetAlert(ctx, id)
		return execErr
	})
	if err != nil {
		return Alert{}, err
	}
	alert := alertFromStore(row)
	s.publish(alert)
	return alert, nil
}

// MarkAllRead marks all visible unread alerts as read.
func (s *Service) MarkAllRead(ctx context.Context, accountID string) error {
	now := sql.NullInt64{Int64: s.now().UnixMilli(), Valid: true}
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		q := store.New(tx)
		if accountID == "" {
			return q.MarkAllAlertsRead(ctx, now)
		}
		return q.MarkAllAlertsReadOf(ctx, store.MarkAllAlertsReadOfParams{
			ReadAt:    now,
			AccountID: sql.NullString{String: accountID, Valid: true},
		})
	})
	if err == nil {
		s.publishRefresh(accountID)
	}
	return err
}

// DeleteAlert removes an alert from the inbox.
func (s *Service) DeleteAlert(ctx context.Context, accountID, id string) error {
	var n int64
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		q := store.New(tx)
		var execErr error
		if accountID == "" {
			n, execErr = q.DeleteAlert(ctx, id)
		} else {
			n, execErr = q.DeleteAlertOf(ctx, store.DeleteAlertOfParams{
				ID:        id,
				AccountID: sql.NullString{String: accountID, Valid: true},
			})
		}
		return execErr
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrAlertNotFound
	}
	s.forget(func(d delivery) bool { return d.alert == id })
	s.publishRefresh(accountID)
	return nil
}

func (s *Service) publishRefresh(accountID string) {
	if s.hub == nil {
		return
	}
	s.hub.Publish(live.Event{Key: "alerts-refresh " + accountID, Data: AlertRefresh{}, Account: accountID})
}

// ListDeliveries returns per-channel delivery results for an alert visible to accountID.
func (s *Service) ListDeliveries(ctx context.Context, accountID, alertID string) ([]Delivery, error) {
	if _, err := s.GetAlert(ctx, accountID, alertID); err != nil {
		return nil, err
	}
	rows, err := s.read.ListDeliveriesForAlert(ctx, alertID)
	if err != nil {
		return nil, err
	}
	out := make([]Delivery, len(rows))
	for i, row := range rows {
		out[i] = Delivery{
			AlertID:     row.AlertDelivery.AlertID,
			ChannelID:   row.AlertDelivery.ChannelID,
			State:       row.AlertDelivery.State,
			ErrorCode:   row.AlertDelivery.ErrorCode,
			AttemptedAt: time.UnixMilli(row.AlertDelivery.AttemptedAt),
		}
		if row.NextAt.Valid {
			out[i].NextAt = time.UnixMilli(row.NextAt.Int64)
		}
	}
	return out, nil
}

// ListChannels returns all configured channels without their secrets.
func (s *Service) ListChannels(ctx context.Context) ([]ChannelRecord, error) {
	rows, err := s.read.ListChannels(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ChannelRecord, len(rows))
	for i, row := range rows {
		rec, err := channelFromStore(row)
		if err != nil {
			return nil, err
		}
		out[i] = rec
	}
	return out, nil
}

// CreateChannel validates and stores a new notification channel.
func (s *Service) CreateChannel(ctx context.Context, in ChannelInput) (ChannelRecord, error) {
	name := strings.TrimSpace(in.Name)
	if !in.Kind.Valid() || len(in.Secret) > maxSecret || name == "" || len(name) > maxChannelName || hasControlChars(name) {
		return ChannelRecord{}, ErrInvalidChannel
	}
	minSev := in.MinSeverity
	if minSev == "" {
		minSev = SeverityInfo
	}
	if !minSev.Valid() {
		return ChannelRecord{}, ErrInvalidChannel
	}
	cfg := in.Config
	if err := normalizeAndValidateConfig(in.Kind, &cfg); err != nil {
		return ChannelRecord{}, err
	}
	rawCfg, err := json.Marshal(cfg)
	if err != nil {
		return ChannelRecord{}, err
	}
	now := s.now().UnixMilli()
	id := rand.Text()
	var enabled int64
	if in.Enabled {
		enabled = 1
	}
	err = s.db.Write(ctx, func(tx *sql.Tx) error {
		return store.New(tx).CreateChannel(ctx, store.CreateChannelParams{
			ID:          id,
			Kind:        string(in.Kind),
			Name:        name,
			Enabled:     enabled,
			MinSeverity: string(minSev),
			Config:      string(rawCfg),
			Secret:      in.Secret,
			CreatedAt:   now,
			UpdatedAt:   now,
		})
	})
	if err != nil {
		return ChannelRecord{}, err
	}
	s.rememberChannels(ctx)
	row, err := s.read.GetChannel(ctx, id)
	if err != nil {
		return ChannelRecord{}, err
	}
	return channelFromStore(row)
}

// UpdateChannel updates a channel's settings. Its secret stays unless in.SetSecret
// is true, and so does the address of a webhook when it is empty.
func (s *Service) UpdateChannel(ctx context.Context, id string, in ChannelInput) (ChannelRecord, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > maxChannelName || hasControlChars(name) || len(in.Secret) > maxSecret {
		return ChannelRecord{}, ErrInvalidChannel
	}
	var updated store.NotificationChannel
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		q := store.New(tx)
		existing, err := q.GetChannel(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrChannelNotFound
		}
		if err != nil {
			return err
		}
		kind := Kind(existing.Kind)
		if in.Kind != "" && in.Kind != kind {
			return ErrInvalidChannel
		}
		minSev := in.MinSeverity
		if minSev == "" {
			minSev = Severity(existing.MinSeverity)
		}
		if !minSev.Valid() {
			return ErrInvalidChannel
		}
		var existingCfg ChannelConfig
		if err := json.Unmarshal([]byte(existing.Config), &existingCfg); err != nil {
			return err
		}
		cfg := in.Config
		if cfg.Webhook != nil && strings.TrimSpace(cfg.Webhook.URL) == "" && existingCfg.Webhook != nil {
			cfg.Webhook = existingCfg.Webhook // it is secret, so nobody can send it back
		}
		if err := normalizeAndValidateConfig(kind, &cfg); err != nil {
			return err
		}
		rawCfg, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		if !in.SetSecret && existing.Secret != "" && destinationChanged(kind, existingCfg, cfg) {
			// Require replacing or clearing the stored secret when repointing a channel
			// or downgrading SMTP transport encryption.
			return ErrInvalidChannel
		}
		secret := existing.Secret
		if in.SetSecret {
			secret = in.Secret
		}
		var enabled int64
		if in.Enabled {
			enabled = 1
		}
		now := s.now().UnixMilli()
		n, err := q.UpdateChannel(ctx, store.UpdateChannelParams{
			Name:        name,
			Enabled:     enabled,
			MinSeverity: string(minSev),
			Config:      string(rawCfg),
			Secret:      secret,
			UpdatedAt:   now,
			ID:          id,
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrChannelNotFound
		}
		updated, err = q.GetChannel(ctx, id)
		return err
	})
	if err != nil {
		return ChannelRecord{}, err
	}
	s.rememberChannels(ctx)
	s.mu.Lock()
	s.hurry(id) // it may work now
	s.mu.Unlock()
	s.dispatch()
	return channelFromStore(updated)
}

// DeleteChannel deletes a notification channel.
func (s *Service) DeleteChannel(ctx context.Context, id string) error {
	var n int64
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		var execErr error
		n, execErr = store.New(tx).DeleteChannel(ctx, id)
		return execErr
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrChannelNotFound
	}
	s.rememberChannels(ctx)
	s.forget(func(d delivery) bool { return d.channel == id })
	return nil
}

// TestChannel sends a test alert synchronously to verify a channel's settings
// without adding a noisy entry to the inbox.
func (s *Service) TestChannel(ctx context.Context, id string) error {
	row, err := s.read.GetChannel(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrChannelNotFound
	}
	if err != nil {
		return err
	}
	var cfg ChannelConfig
	if err := json.Unmarshal([]byte(row.Config), &cfg); err != nil {
		return ErrInvalidChannel
	}
	sender, err := s.build(Kind(row.Kind), cfg, row.Secret)
	if err != nil {
		return err
	}
	sendCtx, cancel := context.WithTimeout(ctx, s.sendTimeout)
	sendErr := sender.Send(sendCtx, Alert{
		ID:        rand.Text(),
		Severity:  SeverityInfo,
		Code:      "test_alert",
		Params:    map[string]string{},
		CreatedAt: time.UnixMilli(s.now().UnixMilli()),
	})
	cancel()
	if ctx.Err() != nil || errors.Is(sendErr, context.Canceled) {
		return context.Canceled
	}

	errCode := errorCode(sendErr)
	var sentAt int64
	if sendErr == nil {
		sentAt = s.now().UnixMilli()
	}
	saveCtx, saveCancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = s.db.Write(saveCtx, func(tx *sql.Tx) error {
		return store.New(tx).RecordChannelResult(saveCtx, store.RecordChannelResultParams{
			LastErrorCode: errCode,
			Column2:       sentAt,
			LastSentAt:    sql.NullInt64{Int64: sentAt, Valid: sentAt != 0},
			ID:            id,
		})
	})
	saveCancel()
	if sendErr != nil {
		return ErrDeliveryFailed
	}
	return nil
}

func alertFromStore(row store.Alert) Alert {
	params := map[string]string{}
	if row.Params != "" {
		_ = json.Unmarshal([]byte(row.Params), &params)
	}
	if params == nil {
		params = map[string]string{}
	}
	a := Alert{
		ID:        row.ID,
		AccountID: row.AccountID.String,
		Severity:  Severity(row.Severity),
		Code:      row.Code,
		Params:    params,
		CreatedAt: time.UnixMilli(row.CreatedAt),
	}
	if row.ReadAt.Valid {
		a.ReadAt = time.UnixMilli(row.ReadAt.Int64)
	}
	return a
}

func channelFromStore(row store.NotificationChannel) (ChannelRecord, error) {
	var cfg ChannelConfig
	if err := json.Unmarshal([]byte(row.Config), &cfg); err != nil {
		return ChannelRecord{}, err
	}
	rec := ChannelRecord{
		ID:            row.ID,
		Kind:          Kind(row.Kind),
		Name:          row.Name,
		Enabled:       row.Enabled != 0,
		MinSeverity:   Severity(row.MinSeverity),
		Config:        cfg,
		HasSecret:     row.Secret != "",
		LastErrorCode: row.LastErrorCode,
		CreatedAt:     time.UnixMilli(row.CreatedAt),
		UpdatedAt:     time.UnixMilli(row.UpdatedAt),
	}
	if row.LastSentAt.Valid {
		rec.LastSentAt = time.UnixMilli(row.LastSentAt.Int64)
	}
	return rec, nil
}

func destinationChanged(kind Kind, oldCfg, newCfg ChannelConfig) bool {
	switch kind {
	case KindEmail:
		if oldCfg.Email == nil || newCfg.Email == nil {
			return true
		}
		if !strings.EqualFold(oldCfg.Email.Host, newCfg.Email.Host) ||
			oldCfg.Email.Port != newCfg.Email.Port ||
			oldCfg.Email.Username != newCfg.Email.Username {
			return true
		}
		return oldCfg.Email.TLSMode != TLSModeNone && newCfg.Email.TLSMode == TLSModeNone
	case KindNtfy:
		if oldCfg.Ntfy == nil || newCfg.Ntfy == nil {
			return true
		}
		return oldCfg.Ntfy.Server != newCfg.Ntfy.Server
	case KindWebhook:
		if oldCfg.Webhook == nil || newCfg.Webhook == nil {
			return true
		}
		return oldCfg.Webhook.URL != newCfg.Webhook.URL
	default:
		return true
	}
}
