package api

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acasaorg/acasa/internal/notifications"
)

func TestNotificationsAPIRolesSecretsAndSSE(t *testing.T) {
	s, ana, ion, _ := family(t)

	// Member cannot manage channels.
	s.want(s.send(request{method: http.MethodGet, path: "/api/v1/notifications/channels", token: ion}), http.StatusForbidden, "admins_only")
	s.want(s.send(request{
		method: http.MethodPost,
		path:   "/api/v1/notifications/channels",
		token:  ion,
		body:   `{"kind":"webhook","name":"Hook","enabled":true,"config":{"webhook":{"url":"https://hook.example"}}}`,
	}), http.StatusForbidden, "admins_only")

	var hookHits int
	hookStatus := http.StatusOK
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hookHits++
		w.WriteHeader(hookStatus)
	}))
	defer hook.Close()

	secret := rand.Text()
	created := s.send(request{
		method: http.MethodPost,
		path:   "/api/v1/notifications/channels",
		token:  ana,
		body: fields(
			"kind", "webhook",
			"name", "Home hook",
			"enabled", true,
			"min_severity", "warning",
			"config", map[string]any{"webhook": map[string]any{"url": hook.URL}},
			"secret", secret,
		),
	})
	s.want(created, http.StatusOK, "")
	if strings.Contains(created.Body.String(), secret) {
		t.Fatalf("create response leaked secret")
	}
	var ch NotificationChannel
	if err := json.Unmarshal(created.Body.Bytes(), &ch); err != nil {
		t.Fatal(err)
	}
	if !ch.HasSecret {
		t.Fatalf("expected has_secret=true")
	}

	// List never leaks secrets.
	listed := s.send(request{method: http.MethodGet, path: "/api/v1/notifications/channels", token: ana})
	s.want(listed, http.StatusOK, "")
	if strings.Contains(listed.Body.String(), secret) {
		t.Fatalf("list response leaked secret")
	}

	// Test send succeeds then fails with 502 notification_send_failed.
	s.want(s.send(request{method: http.MethodPost, path: "/api/v1/notifications/channels/" + ch.ID + "/test", token: ana}), http.StatusOK, "")
	if hookHits != 1 {
		t.Fatalf("hookHits = %d, want 1", hookHits)
	}
	hookStatus = http.StatusInternalServerError
	s.want(s.send(request{method: http.MethodPost, path: "/api/v1/notifications/channels/" + ch.ID + "/test", token: ana}), http.StatusBadGateway, "notification_send_failed")

	// Update without secret keeps it; clear_secret removes it.
	kept := s.send(request{
		method: http.MethodPut,
		path:   "/api/v1/notifications/channels/" + ch.ID,
		token:  ana,
		body: fields(
			"name", "Home hook 2",
			"enabled", true,
			"min_severity", "warning",
			"config", map[string]any{"webhook": map[string]any{"url": hook.URL}},
		),
	})
	s.want(kept, http.StatusOK, "")
	if err := json.Unmarshal(kept.Body.Bytes(), &ch); err != nil || !ch.HasSecret {
		t.Fatalf("expected secret preserved: %s (err=%v)", kept.Body.String(), err)
	}
	// Conflicting secret and clear_secret is rejected.
	s.want(s.send(request{
		method: http.MethodPut,
		path:   "/api/v1/notifications/channels/" + ch.ID,
		token:  ana,
		body: fields(
			"name", "Home hook 2",
			"enabled", true,
			"min_severity", "warning",
			"config", map[string]any{"webhook": map[string]any{"url": hook.URL}},
			"secret", rand.Text(),
			"clear_secret", true,
		),
	}), http.StatusUnprocessableEntity, "invalid_notification_channel")

	cleared := s.send(request{
		method: http.MethodPut,
		path:   "/api/v1/notifications/channels/" + ch.ID,
		token:  ana,
		body: fields(
			"name", "Home hook 2",
			"enabled", true,
			"min_severity", "warning",
			"config", map[string]any{"webhook": map[string]any{"url": hook.URL}},
			"clear_secret", true,
		),
	})
	s.want(cleared, http.StatusOK, "")
	if err := json.Unmarshal(cleared.Body.Bytes(), &ch); err != nil || ch.HasSecret {
		t.Fatalf("expected secret cleared: %s (err=%v)", cleared.Body.String(), err)
	}

	// Open SSE tabs for admin (ana) and member (ion).
	anaTab := s.open(s.handler, ana)
	ionTab := s.open(s.handler, ion)
	anaTab.want("ready")
	ionTab.want("ready")

	ionAccount, err := s.routes.Accounts.Authenticate(t.Context(), ion)
	if err != nil {
		t.Fatal(err)
	}
	sysAlert, err := s.notifications.Notify(t.Context(), "", notifications.SeverityWarning, "disk_unhealthy", map[string]string{"disk": "sda"})
	if err != nil {
		t.Fatal(err)
	}
	ionAlert, err := s.notifications.Notify(t.Context(), ionAccount.Account.ID, notifications.SeverityInfo, "backup_done", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Admin sees both alerts; member sees only their own.
	first := anaTab.next()
	second := anaTab.next()
	if first["type"] != "alert" || second["type"] != "alert" {
		t.Fatalf("admin SSE events = %v, %v", first, second)
	}
	ionEvent := ionTab.next()
	if ionEvent["type"] != "alert" {
		t.Fatalf("member SSE event = %v", ionEvent)
	}
	if a, _ := ionEvent["alert"].(map[string]any); a["id"] != ionAlert.ID {
		t.Fatalf("member received wrong alert: %v", ionEvent)
	}

	// Member sees only their alert; cannot read deliveries (admin-only) or delete system alert.
	ionInbox := s.send(request{method: http.MethodGet, path: "/api/v1/alerts", token: ion})
	s.want(ionInbox, http.StatusOK, "")
	var list AlertList
	if err := json.Unmarshal(ionInbox.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Unread != 1 || len(list.Alerts) != 1 || list.Alerts[0].ID != ionAlert.ID {
		t.Fatalf("unexpected member inbox: %+v", list)
	}
	s.want(s.send(request{method: http.MethodGet, path: "/api/v1/alerts/" + ionAlert.ID + "/deliveries", token: ion}), http.StatusForbidden, "admins_only")
	adminDeliveries := s.send(request{method: http.MethodGet, path: "/api/v1/alerts/" + ionAlert.ID + "/deliveries", token: ana})
	s.want(adminDeliveries, http.StatusOK, "")
	var deliveries []AlertDelivery
	if err := json.Unmarshal(adminDeliveries.Body.Bytes(), &deliveries); err != nil {
		t.Fatalf("deliveries decode: %v (body=%s)", err, adminDeliveries.Body.String())
	}
	s.want(s.send(request{method: http.MethodDelete, path: "/api/v1/alerts/" + sysAlert.ID, token: ion}), http.StatusNotFound, "alert_not_found")
	readRes := s.send(request{method: http.MethodPost, path: "/api/v1/alerts/" + ionAlert.ID + "/read", token: ion})
	if readRes.Code != http.StatusOK {
		t.Fatalf("mark read status = %d, body = %s", readRes.Code, readRes.Body.String())
	}
	var readAlert Alert
	if err := json.Unmarshal(readRes.Body.Bytes(), &readAlert); err != nil {
		t.Fatal(err)
	}
	if readAlert.Code != "backup_done" || readAlert.ReadAt == nil {
		t.Fatalf("unexpected read alert: %+v", readAlert)
	}
	s.want(s.send(request{method: http.MethodPost, path: "/api/v1/alerts/read-all", token: ana}), http.StatusNoContent, "")
	s.want(s.send(request{method: http.MethodDelete, path: "/api/v1/alerts/" + sysAlert.ID, token: ana}), http.StatusNoContent, "")
	s.want(s.send(request{method: http.MethodDelete, path: "/api/v1/notifications/channels/" + ch.ID, token: ana}), http.StatusNoContent, "")
}
