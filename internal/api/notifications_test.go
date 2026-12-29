package api

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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

	// Admin sees only the server alert (never ion's personal alert); member sees only their own.
	first := anaTab.next()
	if first["type"] != "alert" {
		t.Fatalf("admin SSE event = %v", first)
	}
	if a, _ := first["alert"].(map[string]any); a["id"] != sysAlert.ID {
		t.Fatalf("admin received wrong alert: %v", first)
	}
	ionEvent := ionTab.next()
	if ionEvent["type"] != "alert" {
		t.Fatalf("member SSE event = %v", ionEvent)
	}
	if a, _ := ionEvent["alert"].(map[string]any); a["id"] != ionAlert.ID {
		t.Fatalf("member received wrong alert: %v", ionEvent)
	}

	// Admin inbox contains server alert only, never ion's personal alert.
	adminInbox := s.send(request{method: http.MethodGet, path: "/api/v1/alerts", token: ana})
	s.want(adminInbox, http.StatusOK, "")
	var adminList AlertList
	if err := json.Unmarshal(adminInbox.Body.Bytes(), &adminList); err != nil {
		t.Fatal(err)
	}
	if adminList.Unread != 1 || len(adminList.Alerts) != 1 || adminList.Alerts[0].ID != sysAlert.ID {
		t.Fatalf("admin saw member personal alert: %+v", adminList)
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
	// Admin cannot read deliveries, mark read, or delete a member's personal alert.
	s.want(s.send(request{method: http.MethodGet, path: "/api/v1/alerts/" + ionAlert.ID + "/deliveries", token: ana}), http.StatusNotFound, "alert_not_found")
	s.want(s.send(request{method: http.MethodPost, path: "/api/v1/alerts/" + ionAlert.ID + "/read", token: ana}), http.StatusNotFound, "alert_not_found")
	s.want(s.send(request{method: http.MethodDelete, path: "/api/v1/alerts/" + ionAlert.ID, token: ana}), http.StatusNotFound, "alert_not_found")
	adminDeliveries := s.send(request{method: http.MethodGet, path: "/api/v1/alerts/" + sysAlert.ID + "/deliveries", token: ana})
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

// For many services, whoever knows the address can write there.
func TestTheAddressOfAWebhookIsNeverShown(t *testing.T) {
	s, ana, _, _ := family(t)
	status := http.StatusOK
	paths := make(chan string, 10)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.String()
		w.WriteHeader(status)
	}))
	defer hook.Close()

	const channels = "/api/v1/notifications/channels"
	hidden := "/services/" + rand.Text()
	body := func(webhook map[string]any) string {
		return fields("kind", "webhook", "name", "Chat", "enabled", true, "config", map[string]any{"webhook": webhook})
	}
	update := func(webhook map[string]any) string {
		return fields("name", "Chat", "enabled", true, "config", map[string]any{"webhook": webhook})
	}
	created := s.send(request{method: http.MethodPost, path: channels, token: ana, body: body(map[string]any{"url": hook.URL + hidden})})
	s.want(created, http.StatusOK, "")
	var ch NotificationChannel
	if err := json.Unmarshal(created.Body.Bytes(), &ch); err != nil {
		t.Fatal(err)
	}
	if ch.Config.Webhook.URL != "" || ch.Config.Webhook.Host != hook.URL {
		t.Errorf("%+v", ch.Config.Webhook)
	}
	// An app sends back what it got, to switch the channel on or off.
	raw, err := json.Marshal(ch.Config.Webhook)
	if err != nil {
		t.Fatal(err)
	}
	var same map[string]any
	if err := json.Unmarshal(raw, &same); err != nil {
		t.Fatal(err)
	}
	updated := s.send(request{method: http.MethodPut, path: channels + "/" + ch.ID, token: ana, body: update(same)})
	s.want(updated, http.StatusOK, "")
	listed := s.send(request{method: http.MethodGet, path: channels, token: ana})
	s.want(listed, http.StatusOK, "")
	s.want(s.send(request{method: http.MethodPost, path: channels + "/" + ch.ID + "/test", token: ana}), http.StatusOK, "")
	if got := <-paths; got != hidden {
		t.Errorf("sent to %q", got)
	}
	bad := s.send(request{method: http.MethodPut, path: channels + "/" + ch.ID, token: ana, body: update(map[string]any{"url": "ftp://x" + hidden})})
	s.want(bad, http.StatusUnprocessableEntity, "invalid_notification_channel")
	for _, answer := range []string{created.Body.String(), updated.Body.String(), listed.Body.String(), bad.Body.String()} {
		if strings.Contains(answer, hidden) {
			t.Errorf("the address is in %s", answer)
		}
	}
	// A new channel needs one.
	s.want(s.send(request{method: http.MethodPost, path: channels, token: ana, body: body(map[string]any{"url": ""})}), http.StatusUnprocessableEntity, "invalid_notification_channel")

	// Whoever looks sees that another try follows.
	status = http.StatusServiceUnavailable
	alert, err := s.notifications.Notify(t.Context(), "", notifications.SeverityCritical, "x", nil)
	if err != nil {
		t.Fatal(err)
	}
	var deliveries []AlertDelivery
	for range 200 {
		w := s.send(request{method: http.MethodGet, path: "/api/v1/alerts/" + alert.ID + "/deliveries", token: ana})
		s.want(w, http.StatusOK, "")
		if err := json.Unmarshal(w.Body.Bytes(), &deliveries); err != nil {
			t.Fatal(err)
		}
		if len(deliveries) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(deliveries) != 1 || deliveries[0].State != "failed" || deliveries[0].RetryAt == nil || !deliveries[0].RetryAt.After(deliveries[0].AttemptedAt) {
		t.Errorf("%+v", deliveries)
	}
}
