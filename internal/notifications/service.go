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

	ctx  context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup

	mu     sync.Mutex
	closed bool
}

// New creates a notifications service backed by db and publishing live alert
// events to hub (which may be nil in tests).
func New(db *database.DB, hub *live.Hub) *Service {
	ctx, stop := context.WithCancel(context.Background())
	client := defaultHTTPClient()
	return &Service{
		db:          db,
		read:        store.New(db.Read()),
		hub:         hub,
		httpClient:  client,
		now:         time.Now,
		sendTimeout: defaultSendTimeout,
		build: func(kind Kind, cfg ChannelConfig, secret string) (Channel, error) {
			return buildChannel(kind, cfg, secret, client)
		},
		ctx:  ctx,
		stop: stop,
	}
}

// Prune removes alerts older than one year. Errors are logged only so startup
// is never blocked by retention cleanup.
func (s *Service) Prune(ctx context.Context) {
	cutoff := s.now().Add(-kept).UnixMilli()
	if err := s.db.Write(ctx, func(tx *sql.Tx) error {
		return store.New(tx).DeleteOldAlerts(ctx, cutoff)
	}); err != nil {
		slog.Error("old alerts can't be deleted", "error", err)
	}
}

// Close stops in-flight deliveries and waits for them to finish.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.stop()
	s.wg.Wait()
}

// Notify always writes the alert to the inbox first, publishes it to live
// readers, and then dispatches it to matching enabled channels asynchronously.
// A failing channel never removes or blocks the inbox entry.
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
	rawParams, err := json.Marshal(cleanParams)
	if err != nil {
		return Alert{}, err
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
	err = s.db.Write(ctx, func(tx *sql.Tx) error {
		return store.New(tx).CreateAlert(ctx, store.CreateAlertParams{
			ID:        alert.ID,
			AccountID: sql.NullString{String: accountID, Valid: accountID != ""},
			Severity:  string(severity),
			Code:      code,
			Params:    string(rawParams),
			CreatedAt: now.UnixMilli(),
		})
	})
	if err != nil {
		return Alert{}, err
	}
	s.publish(alert)

	channels, err := s.read.ListEnabledChannels(ctx)
	if err != nil {
		slog.Error("notification channels can't be read", "alert", alert.ID, "error", err)
		return alert, nil
	}
	var targets []store.NotificationChannel
	for _, ch := range channels {
		if alert.Severity.AtLeast(Severity(ch.MinSeverity)) {
			targets = append(targets, ch)
		}
	}
	if len(targets) == 0 {
		return alert, nil
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return alert, nil
	}
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		s.deliver(alert, targets)
	}()
	return alert, nil
}

func (s *Service) deliver(alert Alert, channels []store.NotificationChannel) {
	for _, ch := range channels {
		if s.ctx.Err() != nil {
			return
		}
		var cfg ChannelConfig
		var sendErr error
		if err := json.Unmarshal([]byte(ch.Config), &cfg); err != nil {
			sendErr = ErrInvalidChannel
		} else {
			sender, err := s.build(Kind(ch.Kind), cfg, ch.Secret)
			if err != nil {
				sendErr = err
			} else {
				sendCtx, cancel := context.WithTimeout(s.ctx, s.sendTimeout)
				sendErr = sender.Send(sendCtx, alert)
				cancel()
			}
		}
		// Never record bogus failures caused by clean shutdown cancellation.
		if s.ctx.Err() != nil || errors.Is(sendErr, context.Canceled) {
			return
		}

		state := "sent"
		errCode := ""
		var sentAt int64
		now := s.now().UnixMilli()
		if sendErr != nil {
			state = "failed"
			errCode = errorCode(sendErr)
			slog.Warn("notification delivery failed", "alert", alert.ID, "channel", ch.ID, "kind", ch.Kind, "code", errCode)
		} else {
			sentAt = now
		}

		saveCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := s.db.Write(saveCtx, func(tx *sql.Tx) error {
			q := store.New(tx)
			if err := q.UpsertDelivery(saveCtx, store.UpsertDeliveryParams{
				AlertID:     alert.ID,
				ChannelID:   ch.ID,
				State:       state,
				ErrorCode:   errCode,
				AttemptedAt: now,
			}); err != nil {
				return err
			}
			return q.RecordChannelResult(saveCtx, store.RecordChannelResultParams{
				LastErrorCode: errCode,
				Column2:       sentAt,
				LastSentAt:    sql.NullInt64{Int64: sentAt, Valid: sentAt != 0},
				ID:            ch.ID,
			})
		})
		cancel()
		if err != nil {
			slog.Error("notification delivery result can't be saved", "alert", alert.ID, "channel", ch.ID, "error", err)
		}
	}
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
			AlertID:     row.AlertID,
			ChannelID:   row.ChannelID,
			State:       row.State,
			ErrorCode:   row.ErrorCode,
			AttemptedAt: time.UnixMilli(row.AttemptedAt),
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
	if !in.Kind.Valid() || name == "" || len(name) > maxChannelName || hasControlChars(name) {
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
	row, err := s.read.GetChannel(ctx, id)
	if err != nil {
		return ChannelRecord{}, err
	}
	return channelFromStore(row)
}

// UpdateChannel updates a channel's settings. Its secret is preserved unless in.SetSecret is true.
func (s *Service) UpdateChannel(ctx context.Context, id string, in ChannelInput) (ChannelRecord, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > maxChannelName || hasControlChars(name) {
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
		cfg := in.Config
		if err := normalizeAndValidateConfig(kind, &cfg); err != nil {
			return err
		}
		rawCfg, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		var existingCfg ChannelConfig
		if err := json.Unmarshal([]byte(existing.Config), &existingCfg); err != nil {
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
