package notifications

import (
	"database/sql"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestEveryKnownAlertFormatsInEnglishAndRomanian(t *testing.T) {
	t.Parallel()

	sampleParams := map[string]string{
		"free":      "1.4 GB",
		"percent":   "7.5",
		"count":     "2",
		"available": "92 MB",
		"year":      "1970",
	}
	for _, code := range KnownAlertCodes() {
		for _, lang := range []string{"en", "ro"} {
			subject, body := formatAlertText(lang, Alert{
				ID:        "a1",
				Severity:  SeverityWarning,
				Code:      code,
				Params:    sampleParams,
				CreatedAt: time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC),
			})
			if subject == "" || body == "" {
				t.Errorf("%s (%s): empty subject=%q or body=%q", code, lang, subject, body)
			}
			if strings.Contains(subject, "{") || strings.Contains(body, "{") {
				t.Errorf("%s (%s): unresolved placeholder in subject=%q body=%q", code, lang, subject, body)
			}
			if strings.Contains(subject, "\r") || strings.Contains(subject, "\n") {
				t.Errorf("%s (%s): newline in subject %q", code, lang, subject)
			}
		}
	}
}

func TestFormatAlertPluralsMissingValuesAndUnknownCode(t *testing.T) {
	t.Parallel()

	// Romanian plurals 1, 2 and 20.
	for _, tc := range []struct {
		count string
		want  string
	}{
		{"1", "1 disc lipsește"},
		{"2", "2 discuri lipsesc"},
		{"20", "20 de discuri lipsesc"},
	} {
		subject, body := formatAlertText("ro", Alert{
			Severity: SeverityCritical,
			Code:     "btrfs_missing_device",
			Params:   map[string]string{"count": tc.count},
		})
		if !strings.Contains(subject, tc.want) {
			t.Errorf("ro count=%s: subject=%q, want substring %q", tc.count, subject, tc.want)
		}
		if !strings.Contains(body, tc.count) {
			t.Errorf("ro count=%s: body=%q missing count", tc.count, body)
		}
	}

	// English plurals 1, 2 and 20.
	for _, tc := range []struct {
		count string
		want  string
	}{
		{"1", "1 disk is missing"},
		{"2", "2 disks are missing"},
		{"20", "20 disks are missing"},
	} {
		subject, _ := formatAlertText("en", Alert{
			Severity: SeverityCritical,
			Code:     "btrfs_missing_device",
			Params:   map[string]string{"count": tc.count},
		})
		if !strings.Contains(subject, tc.want) {
			t.Errorf("en count=%s: subject=%q, want substring %q", tc.count, subject, tc.want)
		}
	}

	// Missing parameter values still produce a useful non-empty message.
	subject, body := formatAlertText("en", Alert{
		Severity: SeverityWarning,
		Code:     "disk_space_low",
		Params:   nil,
	})
	if subject == "" || body == "" || !strings.Contains(body, "?") {
		t.Fatalf("missing params produced subject=%q body=%q", subject, body)
	}

	// Unknown alert code falls back cleanly in both languages without empty message.
	for _, lang := range []string{"en", "ro"} {
		subj, msg := formatAlertText(lang, Alert{
			Severity: SeverityWarning,
			Code:     "future_check_failed",
			Params:   map[string]string{"detail": "fan_1"},
		})
		if !strings.Contains(subj, "future_check_failed") || !strings.Contains(msg, "future_check_failed") || !strings.Contains(msg, "detail: fan_1") {
			t.Errorf("unknown code (%s): subject=%q body=%q", lang, subj, msg)
		}
	}
}

func TestUntrustedValuesCannotInjectHeadersHTMLOrLinks(t *testing.T) {
	t.Parallel()

	// Fake SMTP server on 127.0.0.1 captures raw message bytes.
	host, port, got := startFakeSMTP(t)
	email := &emailChannel{
		cfg: EmailConfig{
			Host:    host,
			Port:    port,
			TLSMode: TLSModeNone,
			From:    "acasa@home.local",
			To:      []string{"owner@home.local"},
		},
		language: "ro",
	}

	hostile := Alert{
		ID:       "a-hostile",
		Severity: SeverityCritical,
		Code:     "disk_space_low",
		Params: map[string]string{
			"free":    "10 MB\r\nBcc: attacker@evil.example\r\n<script>alert(1)</script> https://evil.example/phish",
			"percent": "1.0 <a href=\"mailto:bad@evil.example\">www.evil.example</a>\u202e",
		},
		CreatedAt: time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC),
	}
	if err := email.Send(t.Context(), hostile); err != nil {
		t.Fatalf("email send: %v", err)
	}
	rawEmail := <-got
	headers, body, ok := strings.Cut(rawEmail, "\r\n\r\n")
	if !ok {
		t.Fatalf("missing header/body separator in %q", rawEmail)
	}
	// No injected Bcc header.
	if strings.Contains(strings.ToLower(headers), "\nbcc:") || strings.Contains(strings.ToLower(headers), "\r\nbcc:") {
		t.Fatalf("header injection succeeded: %q", headers)
	}
	// Romanian Subject is RFC 2047 encoded and decodes back cleanly.
	var subjectLine string
	for line := range strings.SplitSeq(headers, "\r\n") {
		if strings.HasPrefix(line, "Subject: ") {
			subjectLine = strings.TrimPrefix(line, "Subject: ")
		}
	}
	decoded, err := (&mime.WordDecoder{}).DecodeHeader(subjectLine)
	if err != nil || !strings.Contains(decoded, "Spațiul pe discul serverului scade") {
		t.Fatalf("Subject = %q (decoded %q, err=%v)", subjectLine, decoded, err)
	}
	// Body must not contain raw HTML tags, active URL schemes, www. links, or bidi overrides.
	for _, forbidden := range []string{"<script>", "<a ", "https://", "mailto:", "www.", "\u202e"} {
		if strings.Contains(strings.ToLower(body), forbidden) {
			t.Errorf("email body contained forbidden %q: %q", forbidden, body)
		}
	}

	// Fake ntfy server on 127.0.0.1 verifies Romanian localization and sanitization.
	var ntfyTitle, ntfyBody string
	ntfySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ntfyTitle = r.Header.Get("Title")
		b, _ := io.ReadAll(r.Body)
		ntfyBody = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer ntfySrv.Close()

	ntfy := &ntfyChannel{
		cfg:      NtfyConfig{Server: ntfySrv.URL, Topic: "alerts"},
		language: "ro",
		client:   defaultHTTPClient(),
	}
	if err := ntfy.Send(t.Context(), hostile); err != nil {
		t.Fatalf("ntfy send: %v", err)
	}
	if !strings.Contains(ntfyTitle, "Spațiul pe discul serverului scade") {
		t.Errorf("ntfy Title = %q, want Romanian title", ntfyTitle)
	}
	for _, forbidden := range []string{"<script>", "<a ", "https://", "mailto:", "www.", "\u202e"} {
		if strings.Contains(strings.ToLower(ntfyBody), forbidden) {
			t.Errorf("ntfy body contained forbidden %q: %q", forbidden, ntfyBody)
		}
	}

	// Webhook keeps sending raw code and params (no translated sentences).
	var hookBody []byte
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hookBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hookSrv.Close()

	hook := &webhookChannel{
		cfg:    WebhookConfig{URL: hookSrv.URL},
		client: defaultHTTPClient(),
	}
	if err := hook.Send(t.Context(), Alert{
		ID:        "a-hook",
		Severity:  SeverityWarning,
		Code:      "disk_space_low",
		Params:    map[string]string{"free": "1.2 GB", "percent": "6.0"},
		CreatedAt: time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("webhook send: %v", err)
	}
	var payload webhookPayload
	if err := json.Unmarshal(hookBody, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Code != "disk_space_low" || payload.Params["free"] != "1.2 GB" || strings.Contains(string(hookBody), "Server disk space") {
		t.Fatalf("webhook must send code and params only, got %s", string(hookBody))
	}
}

func TestLegacyChannelWithoutLanguageDefaultsToEnglishAndUpdatesKeepSecret(t *testing.T) {
	t.Parallel()

	svc, db, _ := openTestService(t)
	var gotTitle, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTitle = r.Header.Get("Title")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// Insert a pre-existing channel row whose JSON config has no "language" key.
	legacyCfg, err := json.Marshal(map[string]any{
		"ntfy": map[string]any{"server": srv.URL, "topic": "legacy"},
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if err := db.Write(t.Context(), func(tx *sql.Tx) error {
		_, execErr := tx.ExecContext(t.Context(),
			`INSERT INTO notification_channels (id, kind, name, enabled, min_severity, config, secret, created_at, updated_at)
			 VALUES ('legacy-ch', 'ntfy', 'Legacy ntfy', 1, 'info', ?, 'kept-secret', ?, ?)`,
			string(legacyCfg), now, now)
		return execErr
	}); err != nil {
		t.Fatal(err)
	}

	// Test send works and defaults to English.
	if err := svc.TestChannel(t.Context(), "legacy-ch"); err != nil {
		t.Fatalf("TestChannel legacy: %v", err)
	}
	if gotTitle != "Test alert from acasa" || !strings.Contains(gotBody, "This is a test alert.") {
		t.Fatalf("legacy channel did not default to English: title=%q body=%q", gotTitle, gotBody)
	}

	// Updating language to Romanian keeps the stored secret without requiring re-entry.
	updated, err := svc.UpdateChannel(t.Context(), "legacy-ch", ChannelInput{
		Name:        "Legacy ntfy",
		Enabled:     true,
		MinSeverity: SeverityInfo,
		Config: ChannelConfig{
			Language: "ro",
			Ntfy:     &NtfyConfig{Server: srv.URL, Topic: "legacy"},
		},
	})
	if err != nil {
		t.Fatalf("UpdateChannel language: %v", err)
	}
	if !updated.HasSecret || updated.Config.Language != "ro" {
		t.Fatalf("updated = %+v, want HasSecret=true Language=ro", updated)
	}
	if err := svc.TestChannel(t.Context(), "legacy-ch"); err != nil {
		t.Fatalf("TestChannel ro: %v", err)
	}
	if gotTitle != "Alertă de test de la acasa" || !strings.Contains(gotBody, "Aceasta este o alertă de test.") {
		t.Fatalf("Romanian channel sent title=%q body=%q", gotTitle, gotBody)
	}

	// Unsupported language is rejected cleanly.
	if _, err := svc.CreateChannel(t.Context(), ChannelInput{
		Kind:        KindNtfy,
		Name:        "Bad lang",
		Enabled:     true,
		MinSeverity: SeverityInfo,
		Config: ChannelConfig{
			Language: "xx",
			Ntfy:     &NtfyConfig{Server: srv.URL, Topic: "bad"},
		},
	}); err == nil {
		t.Fatalf("expected invalid language to be rejected")
	}
}
