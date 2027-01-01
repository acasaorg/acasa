package notifications

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/live"
)

func openTestService(t *testing.T) (*Service, *database.DB, *live.Hub) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "acasa.db")
	d, err := database.Open(t.Context(), path, db.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	hub := &live.Hub{}
	svc := New(d, hub)
	t.Cleanup(svc.Close)
	return svc, d, hub
}

func insertAccount(t *testing.T, d *database.DB, id, name string) {
	t.Helper()
	if err := d.Write(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(),
			`INSERT INTO accounts (id, name, name_key, role, created_at) VALUES (?, ?, ?, 'member', ?)`,
			id, name, name, time.Now().UnixMilli(),
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

type stubChannel struct {
	sent []Alert
	err  error
	done chan struct{}
}

func (c *stubChannel) Send(_ context.Context, alert Alert) error {
	c.sent = append(c.sent, alert)
	if c.done != nil {
		select {
		case c.done <- struct{}{}:
		default:
		}
	}
	return c.err
}

// Random IDs must not decide the order of channels made in the same millisecond.
func TestChannelsStayInTheOrderInWhichTheyWereAdded(t *testing.T) {
	svc, _ := openTestServiceWithClock(t, new(time.Unix(0, 0)))
	var want, got []string
	for i := range 8 {
		ch, err := svc.CreateChannel(t.Context(), ChannelInput{
			Kind: KindWebhook, Name: "Hook " + strconv.Itoa(i),
			Config: ChannelConfig{Webhook: &WebhookConfig{URL: "https://hook.example"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, ch.Name)
	}
	listed, err := svc.ListChannels(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range listed {
		got = append(got, ch.Name)
	}
	if !slices.Equal(got, want) {
		t.Errorf("channels are listed as %q, want %q", got, want)
	}
}

func TestAlertStaysInInboxWhenChannelFails(t *testing.T) {
	svc, _, hub := openTestService(t)
	reader := hub.Read("", true)
	defer reader.Close()

	failing := &stubChannel{err: &Error{Code: "http_error"}, done: make(chan struct{}, 1)}
	okCh := &stubChannel{done: make(chan struct{}, 1)}
	channels := map[string]*stubChannel{}

	svc.build = func(_ Kind, cfg ChannelConfig, _ string) (Channel, error) {
		return channels[cfg.Webhook.URL], nil
	}

	chFail, err := svc.CreateChannel(t.Context(), ChannelInput{
		Kind:        KindWebhook,
		Name:        "Broken hook",
		Enabled:     true,
		MinSeverity: SeverityInfo,
		Config:      ChannelConfig{Webhook: &WebhookConfig{URL: "https://fail.example/hook"}},
		Secret:      rand.Text(),
		SetSecret:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	channels["https://fail.example/hook"] = failing

	chOK, err := svc.CreateChannel(t.Context(), ChannelInput{
		Kind:        KindWebhook,
		Name:        "Critical only",
		Enabled:     true,
		MinSeverity: SeverityCritical,
		Config:      ChannelConfig{Webhook: &WebhookConfig{URL: "https://ok.example/hook"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	channels["https://ok.example/hook"] = okCh

	alert, err := svc.Notify(t.Context(), "", SeverityWarning, "disk_unhealthy", map[string]string{"disk": "sda"})
	if err != nil {
		t.Fatal(err)
	}

	select {
	case <-failing.done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for delivery")
	}
	svc.wg.Wait()

	// Alert must remain in the inbox even though delivery failed.
	got, err := svc.ListAlerts(t.Context(), ServerAlerts, 10)
	if err != nil || len(got) != 1 || got[0].ID != alert.ID {
		t.Fatalf("alerts = %+v, err = %v", got, err)
	}
	if len(okCh.sent) != 0 {
		t.Fatalf("critical-only channel received warning alert: %+v", okCh.sent)
	}

	deliveries, err := svc.ListDeliveries(t.Context(), ServerAlerts, alert.ID)
	if err != nil || len(deliveries) != 1 {
		t.Fatalf("deliveries = %+v, err = %v", deliveries, err)
	}
	if deliveries[0].ChannelID != chFail.ID || deliveries[0].State != "failed" || deliveries[0].ErrorCode != "http_error" {
		t.Fatalf("unexpected delivery: %+v", deliveries[0])
	}

	listed, err := svc.ListChannels(t.Context())
	if err != nil || len(listed) != 2 {
		t.Fatalf("channels = %+v, err = %v", listed, err)
	}
	if !listed[0].HasSecret || listed[0].LastErrorCode != "http_error" {
		t.Fatalf("expected has_secret and last_error_code on failing channel, got %+v", listed[0])
	}
	if listed[1].ID != chOK.ID || listed[1].HasSecret {
		t.Fatalf("unexpected second channel: %+v", listed[1])
	}

	events, _, err := reader.Next(t.Context())
	if err != nil || len(events) != 1 {
		t.Fatalf("events = %+v, err = %v", events, err)
	}
}

func TestAlertIsolationReadAndPrune(t *testing.T) {
	svc, d, _ := openTestService(t)
	insertAccount(t, d, "acc-admin", "admin")
	insertAccount(t, d, "acc-ana", "ana")
	insertAccount(t, d, "acc-ion", "ion")

	adminViewer := Viewer{AccountID: "acc-admin", Admin: true}
	anaViewer := Viewer{AccountID: "acc-ana"}
	ionViewer := Viewer{AccountID: "acc-ion"}

	// Server-wide channels must NOT receive personal member alerts.
	hookCh := &stubChannel{done: make(chan struct{}, 4)}
	svc.build = func(_ Kind, _ ChannelConfig, _ string) (Channel, error) {
		return hookCh, nil
	}
	ch, err := svc.CreateChannel(t.Context(), ChannelInput{
		Kind:        KindWebhook,
		Name:        "All server alerts",
		Enabled:     true,
		MinSeverity: SeverityInfo,
		Config:      ChannelConfig{Webhook: &WebhookConfig{URL: "https://server.example/hook"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	sysAlert, err := svc.Notify(t.Context(), "", SeverityCritical, "system_fault", nil)
	if err != nil {
		t.Fatal(err)
	}
	adminPersonal, err := svc.Notify(t.Context(), "acc-admin", SeverityInfo, "admin_personal", nil)
	if err != nil {
		t.Fatal(err)
	}
	anaAlert, err := svc.Notify(t.Context(), "acc-ana", SeverityInfo, "backup_done", nil)
	if err != nil {
		t.Fatal(err)
	}
	ionAlert, err := svc.Notify(t.Context(), "acc-ion", SeverityInfo, "backup_done", nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-hookCh.done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for server alert delivery")
	}
	svc.wg.Wait()
	if len(hookCh.sent) != 1 || hookCh.sent[0].ID != sysAlert.ID {
		t.Fatalf("server channel received personal alerts: %+v", hookCh.sent)
	}
	if err := svc.DeleteChannel(t.Context(), ch.ID); err != nil {
		t.Fatal(err)
	}

	// Member sees only their own alerts, never server or other members' alerts.
	anaList, err := svc.ListAlerts(t.Context(), anaViewer, 10)
	if err != nil || len(anaList) != 1 || anaList[0].ID != anaAlert.ID {
		t.Fatalf("ana alerts = %+v, err = %v", anaList, err)
	}
	if _, err := svc.MarkRead(t.Context(), anaViewer, sysAlert.ID); !errors.Is(err, ErrAlertNotFound) {
		t.Fatalf("member marked system alert read: %v", err)
	}
	if err := svc.DeleteAlert(t.Context(), anaViewer, sysAlert.ID); !errors.Is(err, ErrAlertNotFound) {
		t.Fatalf("member deleted system alert: %v", err)
	}

	// Admin sees server alerts plus their own personal alerts, NEVER another member's personal alerts.
	adminList, err := svc.ListAlerts(t.Context(), adminViewer, 10)
	if err != nil || len(adminList) != 2 {
		t.Fatalf("admin alerts = %+v, err = %v", adminList, err)
	}
	for _, a := range adminList {
		if a.ID == anaAlert.ID || a.ID == ionAlert.ID {
			t.Fatalf("admin saw member personal alert: %+v", a)
		}
	}
	if _, err := svc.GetAlert(t.Context(), adminViewer, anaAlert.ID); !errors.Is(err, ErrAlertNotFound) {
		t.Fatalf("admin read member personal alert: %v", err)
	}
	if _, err := svc.MarkRead(t.Context(), adminViewer, anaAlert.ID); !errors.Is(err, ErrAlertNotFound) {
		t.Fatalf("admin marked member personal alert read: %v", err)
	}
	if err := svc.DeleteAlert(t.Context(), adminViewer, anaAlert.ID); !errors.Is(err, ErrAlertNotFound) {
		t.Fatalf("admin deleted member personal alert: %v", err)
	}
	if _, err := svc.ListDeliveries(t.Context(), adminViewer, anaAlert.ID); !errors.Is(err, ErrAlertNotFound) {
		t.Fatalf("admin listed deliveries of member personal alert: %v", err)
	}
	// Server-only viewer excludes every account's personal alerts (even admin's).
	serverOnly, err := svc.ListAlerts(t.Context(), ServerAlerts, 10)
	if err != nil || len(serverOnly) != 1 || serverOnly[0].ID != sysAlert.ID {
		t.Fatalf("server-only alerts = %+v, err = %v", serverOnly, err)
	}

	if unread, err := svc.CountUnread(t.Context(), adminViewer); err != nil || unread != 2 {
		t.Fatalf("admin unread = %d, want 2 (server + own personal), err = %v", unread, err)
	}
	if unread, err := svc.CountUnread(t.Context(), ServerAlerts); err != nil || unread != 1 {
		t.Fatalf("server unread = %d, want 1, err = %v", unread, err)
	}

	updated, err := svc.MarkRead(t.Context(), anaViewer, anaAlert.ID)
	if err != nil || updated.ReadAt.IsZero() {
		t.Fatalf("MarkRead = %+v, err = %v", updated, err)
	}
	if unread, err := svc.CountUnread(t.Context(), anaViewer); err != nil || unread != 0 {
		t.Fatalf("ana unread = %d, err = %v", unread, err)
	}

	// Admin MarkAllRead must NOT mark ion's personal alert as read.
	if err := svc.MarkAllRead(t.Context(), adminViewer); err != nil {
		t.Fatal(err)
	}
	if unread, err := svc.CountUnread(t.Context(), adminViewer); err != nil || unread != 0 {
		t.Fatalf("admin unread after MarkAllRead = %d, err = %v", unread, err)
	}
	if unread, err := svc.CountUnread(t.Context(), ionViewer); err != nil || unread != 1 {
		t.Fatalf("ion unread after admin MarkAllRead = %d, want 1, err = %v", unread, err)
	}
	if _, err := svc.GetAlert(t.Context(), adminViewer, adminPersonal.ID); err != nil {
		t.Fatalf("admin lost own personal alert: %v", err)
	}

	// Prune removes alerts older than one year only.
	now := time.Now()
	var clockNs atomic.Int64
	clockNs.Store(now.UnixNano())
	// Use a dedicated service with a synchronized clock for retention testing.
	svc2 := New(d, &live.Hub{})
	svc2.now = func() time.Time { return time.Unix(0, clockNs.Load()) }
	t.Cleanup(svc2.Close)

	clockNs.Store(now.Add(-366 * 24 * time.Hour).UnixNano())
	oldAlert, err := svc2.Notify(t.Context(), "", SeverityInfo, "old_event", nil)
	if err != nil {
		t.Fatal(err)
	}
	clockNs.Store(now.UnixNano())
	svc2.Prune(t.Context())
	if _, err := svc2.GetAlert(t.Context(), ServerAlerts, oldAlert.ID); err != nil {
		t.Fatalf("one of the newest is gone, although only the clock may be wrong: %v", err)
	}
	if err := d.Write(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
			INSERT INTO alerts (id, severity, code, created_at) SELECT 'n' || i, 'info', 'x', ? FROM n`, alwaysKept-3, now.UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	svc2.Prune(t.Context()) // 497 newer ones
	if _, err := svc2.GetAlert(t.Context(), ServerAlerts, oldAlert.ID); err != nil {
		t.Fatalf("gone too early: %v", err)
	}
	for range 3 {
		if _, err := svc2.Notify(t.Context(), "", SeverityInfo, "newer", nil); err != nil {
			t.Fatal(err)
		}
	}
	svc2.Prune(t.Context())
	if _, err := svc2.GetAlert(t.Context(), ServerAlerts, oldAlert.ID); !errors.Is(err, ErrAlertNotFound) {
		t.Fatalf("expected old alert pruned, got %v", err)
	}
	if _, err := svc2.GetAlert(t.Context(), ServerAlerts, sysAlert.ID); err != nil {
		t.Fatalf("expected recent alert kept, got %v", err)
	}
}

func TestChannelSecretLifecycleAndTestSend(t *testing.T) {
	svc, _, _ := openTestService(t)
	var gotSecret string
	var sendErr error
	svc.build = func(_ Kind, _ ChannelConfig, secret string) (Channel, error) {
		gotSecret = secret
		return &stubChannel{err: sendErr}, nil
	}

	firstSecret := rand.Text()
	ch, err := svc.CreateChannel(t.Context(), ChannelInput{
		Kind:        KindNtfy,
		Name:        "My phone",
		Enabled:     true,
		MinSeverity: SeverityWarning,
		Config:      ChannelConfig{Ntfy: &NtfyConfig{Server: "https://ntfy.example", Topic: "acasa-alerts"}},
		Secret:      firstSecret,
		SetSecret:   true,
	})
	if err != nil || !ch.HasSecret {
		t.Fatalf("CreateChannel = %+v, err = %v", ch, err)
	}

	// Updating without SetSecret keeps the original secret.
	ch, err = svc.UpdateChannel(t.Context(), ch.ID, ChannelInput{
		Name:        "Phone renamed",
		Enabled:     true,
		MinSeverity: SeverityInfo,
		Config:      ChannelConfig{Ntfy: &NtfyConfig{Server: "https://ntfy.example", Topic: "acasa-alerts"}},
		SetSecret:   false,
	})
	if err != nil || !ch.HasSecret {
		t.Fatalf("UpdateChannel keep secret = %+v, err = %v", ch, err)
	}
	if err := svc.TestChannel(t.Context(), ch.ID); err != nil {
		t.Fatal(err)
	}
	if gotSecret != firstSecret {
		t.Fatalf("secret was not preserved")
	}

	// Repointing a channel with a stored secret without replacing or clearing it is rejected.
	if _, err := svc.UpdateChannel(t.Context(), ch.ID, ChannelInput{
		Name:        "Phone renamed",
		Enabled:     true,
		MinSeverity: SeverityInfo,
		Config:      ChannelConfig{Ntfy: &NtfyConfig{Server: "https://other.example", Topic: "acasa-alerts"}},
		SetSecret:   false,
	}); !errors.Is(err, ErrInvalidChannel) {
		t.Fatalf("expected ErrInvalidChannel when changing destination with kept secret, got %v", err)
	}

	// Changing kind is rejected.
	if _, err := svc.UpdateChannel(t.Context(), ch.ID, ChannelInput{
		Kind:   KindWebhook,
		Name:   "Phone renamed",
		Config: ChannelConfig{Webhook: &WebhookConfig{URL: "https://hook.example"}},
	}); !errors.Is(err, ErrInvalidChannel) {
		t.Fatalf("expected ErrInvalidChannel when changing kind, got %v", err)
	}

	// TestChannel failure records error code without adding an alert to the inbox.
	sendErr = &Error{Code: "timeout"}
	if err := svc.TestChannel(t.Context(), ch.ID); !errors.Is(err, ErrDeliveryFailed) {
		t.Fatalf("expected ErrDeliveryFailed, got %v", err)
	}
	alerts, err := svc.ListAlerts(t.Context(), ServerAlerts, 10)
	if err != nil || len(alerts) != 0 {
		t.Fatalf("expected empty inbox after TestChannel, got %+v, err = %v", alerts, err)
	}

	// Clearing the secret updates HasSecret to false.
	ch, err = svc.UpdateChannel(t.Context(), ch.ID, ChannelInput{
		Name:      "Phone renamed",
		Enabled:   true,
		Config:    ChannelConfig{Ntfy: &NtfyConfig{Server: "https://ntfy.example", Topic: "acasa-alerts"}},
		Secret:    "",
		SetSecret: true,
	})
	if err != nil || ch.HasSecret {
		t.Fatalf("expected secret cleared, got %+v, err = %v", ch, err)
	}
	if err := svc.DeleteChannel(t.Context(), ch.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteChannel(t.Context(), ch.ID); !errors.Is(err, ErrChannelNotFound) {
		t.Fatalf("expected ErrChannelNotFound, got %v", err)
	}
}

func TestCancellationDoesNotRecordFailure(t *testing.T) {
	svc, _, _ := openTestService(t)
	canceledErr := &stubChannel{err: context.Canceled}
	svc.build = func(_ Kind, _ ChannelConfig, _ string) (Channel, error) {
		return canceledErr, nil
	}

	ch, err := svc.CreateChannel(t.Context(), ChannelInput{
		Kind:        KindWebhook,
		Name:        "Hook",
		Enabled:     true,
		MinSeverity: SeverityInfo,
		Config:      ChannelConfig{Webhook: &WebhookConfig{URL: "https://hook.example"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := svc.TestChannel(ctx, ch.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	listed, err := svc.ListChannels(t.Context())
	if err != nil || len(listed) != 1 || listed[0].LastErrorCode != "" {
		t.Fatalf("expected empty last_error_code after cancellation, got %+v (err=%v)", listed, err)
	}

	// Background deliver cancellation during shutdown writes no failed delivery row.
	alert, err := svc.Notify(t.Context(), "", SeverityInfo, "test_shutdown", nil)
	if err != nil {
		t.Fatal(err)
	}
	svc.wg.Wait()
	deliveries, err := svc.ListDeliveries(t.Context(), ServerAlerts, alert.ID)
	if err != nil || len(deliveries) != 0 {
		t.Fatalf("expected no delivery row on canceled send, got %+v (err=%v)", deliveries, err)
	}
	listed, err = svc.ListChannels(t.Context())
	if err != nil || len(listed) != 1 || listed[0].LastErrorCode != "" {
		t.Fatalf("expected empty last_error_code after canceled deliver, got %+v (err=%v)", listed, err)
	}
}
