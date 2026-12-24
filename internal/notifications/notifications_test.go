package notifications

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDispatcherInboxEvictionCloningAndChannelIsolation(t *testing.T) {
	t.Parallel()

	inbox := NewMemoryInbox(2)
	var mu sync.Mutex
	var received []Alert
	okCh := &fakeChannel{name: "ok", fn: func(_ context.Context, a Alert) error {
		// Mutating Values inside a channel must never race with inbox or caller.
		if a.Values != nil {
			a.Values["mutated"] = "yes"
		}
		mu.Lock()
		received = append(received, a)
		mu.Unlock()
		return nil
	}}
	failCh := &fakeChannel{name: "broken", fn: func(context.Context, Alert) error {
		return errors.New("channel unreachable")
	}}

	// Nil channels must be safely ignored.
	disp := NewDispatcher(inbox, nil, failCh, okCh)
	vals := map[string]string{"free_mb": "800"}
	alert := Alert{
		Severity:       SeverityCritical,
		Code:           "disk_almost_full",
		DataImpactCode: "apps_may_stop_saving",
		NextStepCode:   "free_disk_space",
		Values:         vals,
		Title:          "The disk is almost full",
		Body:           "Only 800 MB left. Delete what you no longer need.",
	}
	saved, results, err := disp.Notify(t.Context(), alert)
	if err != nil {
		t.Fatalf("Notify: %v", err)
	}
	vals["caller_mutated"] = "nope"
	if saved.ID == "" || saved.CreatedAt.IsZero() {
		t.Fatalf("saved alert missing id/timestamp: %+v", saved)
	}
	if len(results) != 2 || results[0].Err == nil || results[1].Err != nil {
		t.Fatalf("unexpected delivery results: %+v", results)
	}
	mu.Lock()
	gotReceived := len(received)
	mu.Unlock()
	if gotReceived != 1 {
		t.Fatalf("healthy channel should still deliver when another fails: %d", gotReceived)
	}
	listed := inbox.List(10)
	if len(listed) != 1 || listed[0].ID != saved.ID || listed[0].Read {
		t.Fatalf("inbox should retain alert even when channel fails: %+v", listed)
	}
	if _, leaked := listed[0].Values["mutated"]; leaked {
		t.Error("channel mutation leaked into inbox Values map")
	}
	if _, leaked := listed[0].Values["caller_mutated"]; leaked {
		t.Error("caller mutation leaked into inbox Values map")
	}
	if !inbox.MarkRead(saved.ID) || !inbox.List(1)[0].Read {
		t.Error("MarkRead failed")
	}

	// Eviction beyond maxAlerts (2) retains only the 2 newest alerts.
	a2 := alert
	a2.Code = "second"
	a3 := alert
	a3.Code = "third"
	if _, _, err := disp.Notify(t.Context(), a2); err != nil {
		t.Fatal(err)
	}
	if _, _, err := disp.Notify(t.Context(), a3); err != nil {
		t.Fatal(err)
	}
	afterEvict := inbox.List(10)
	if len(afterEvict) != 2 || afterEvict[0].Code != "third" || afterEvict[1].Code != "second" {
		t.Fatalf("eviction order = %+v, want [third, second]", afterEvict)
	}

	// Dedup window suppresses immediate repeats.
	disp.SetDedupWindow(time.Minute)
	if _, res, err := disp.Notify(t.Context(), a3); err != nil || len(res) != 2 {
		t.Fatalf("first within dedup window: res=%v err=%v", res, err)
	}
	if _, res, err := disp.Notify(t.Context(), a3); err != nil || len(res) != 0 {
		t.Fatalf("duplicate within dedup window should be suppressed: res=%v err=%v", res, err)
	}
}

func TestNtfyAndWebhookDeliverySSRFAndSecretRedaction(t *testing.T) {
	t.Parallel()

	// SSRF blocked targets (default): metadata, loopback, localhost., RFC1918, CGNAT, 0.0.0.0/8, IPv4-mapped IPv6, NAT64, broadcast.
	blockedURLs := []string{
		"http://169.254.169.254/latest/meta-data",
		"http://127.0.0.1:8080/hook",
		"http://[::1]:8080/hook",
		"http://[::ffff:127.0.0.1]/hook",
		"http://[::ffff:169.254.169.254]/hook",
		"http://[64:ff9b::169.254.169.254]/hook",
		"http://localhost./hook",
		"http://sub.localhost/hook",
		"http://10.0.0.1/hook",
		"http://192.168.1.1/hook",
		"http://100.64.0.1/hook",
		"http://0.0.0.1/hook",
		"http://255.255.255.255/hook",
		"http://example.com:0/hook",
		"ftp://example.com/hook",
	}
	for _, u := range blockedURLs {
		if _, err := NewWebhookChannel(WebhookConfig{URL: u}); err == nil {
			t.Errorf("expected SSRF URL %q to be blocked", u)
		}
	}
	// Explicit AllowPrivate allows RFC1918 LAN endpoints while still blocking metadata/CGNAT.
	if _, err := NewWebhookChannel(WebhookConfig{URL: "http://192.168.1.50:8080/hook", AllowPrivate: true}); err != nil {
		t.Errorf("AllowPrivate should allow RFC1918 LAN target: %v", err)
	}
	if err := checkTargetAddr(netip.MustParseAddr("169.254.169.254"), true, true); err == nil {
		t.Error("metadata link-local must stay blocked even with AllowPrivate+AllowLoopback")
	}
	if _, err := NewNtfyChannel(NtfyConfig{ServerURL: "http://user:pass@ntfy.example.com", Topic: "home"}); err == nil {
		t.Error("expected embedded URL credentials to be rejected")
	}
	if _, err := NewNtfyChannel(NtfyConfig{ServerURL: "https://ntfy.example.com?q=1", Topic: "home"}); err == nil {
		t.Error("expected query string in ntfy ServerURL to be rejected")
	}
	if _, err := NewNtfyChannel(NtfyConfig{ServerURL: "http://ntfy.example.com", Topic: "home", Token: "tok"}); err == nil {
		t.Error("expected plaintext http ntfy with bearer token to be rejected")
	}

	// Redirect blocking: 302 must NOT be followed and returns non-2xx error.
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/", http.StatusFound)
	}))
	t.Cleanup(redirSrv.Close)
	redirHook, err := NewWebhookChannel(WebhookConfig{URL: redirSrv.URL, AllowLoopback: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := redirHook.Send(t.Context(), Alert{Severity: SeverityInfo, Code: "c", DataImpactCode: "d", NextStepCode: "n", Title: "t", Body: "b"}); err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Errorf("redirect should not be followed, got err=%v", err)
	}

	// Transport error MUST redact secret query/path from webhook URL!
	deadHook, err := NewWebhookChannel(WebhookConfig{URL: "http://127.0.0.1:1/hooks/super-secret-path?token=leaked999", AllowLoopback: true, Timeout: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	sendErr := deadHook.Send(t.Context(), Alert{Severity: SeverityInfo, Code: "c", DataImpactCode: "d", NextStepCode: "n", Title: "t", Body: "b"})
	if sendErr == nil || strings.Contains(sendErr.Error(), "super-secret-path") || strings.Contains(sendErr.Error(), "leaked999") {
		t.Errorf("transport error leaked secret URL: %v", sendErr)
	}

	// Synchronized ntfy + webhook delivery with UTF-8 (Romanian) title encoding.
	type ntfyCapture struct {
		title, prio, auth, body string
	}
	ntfyGot := make(chan ntfyCapture, 1)
	ntfySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		ntfyGot <- ntfyCapture{
			title: r.Header.Get("Title"),
			prio:  r.Header.Get("Priority"),
			auth:  r.Header.Get("Authorization"),
			body:  string(b),
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(ntfySrv.Close)

	ntfyCh, err := NewNtfyChannel(NtfyConfig{
		ServerURL:     ntfySrv.URL,
		Topic:         "acasa-alerts",
		Token:         "test-token-value",
		AllowLoopback: true,
	})
	if err != nil {
		t.Fatalf("NewNtfyChannel: %v", err)
	}

	const webhookSecret = "hook-signing-key"
	type hookCapture struct {
		sig  string
		body []byte
	}
	hookGot := make(chan hookCapture, 1)
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		hookGot <- hookCapture{sig: r.Header.Get("X-Acasa-Signature-256"), body: b}
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(hookSrv.Close)

	hookCh, err := NewWebhookChannel(WebhookConfig{
		URL:           hookSrv.URL,
		Secret:        webhookSecret,
		AllowLoopback: true,
	})
	if err != nil {
		t.Fatalf("NewWebhookChannel: %v", err)
	}

	alert := Alert{
		ID:             "a1",
		Severity:       SeverityWarning,
		Code:           "backup_failed",
		DataImpactCode: "last_backup_older",
		NextStepCode:   "check_backup_target",
		Title:          "Copie de siguranță oprită\r\nInjected: yes",
		Body:           "Your data is intact, but tonight's backup could not connect.",
	}
	if err := ntfyCh.Send(t.Context(), alert); err != nil {
		t.Fatalf("ntfy Send: %v", err)
	}
	nc := <-ntfyGot
	if strings.Contains(nc.title, "\r") || strings.Contains(nc.title, "\n") || nc.prio != "high" || nc.auth != "Bearer test-token-value" || !strings.Contains(nc.body, "backup") {
		t.Errorf("unexpected ntfy delivery: %+v", nc)
	}

	if err := hookCh.Send(t.Context(), alert); err != nil {
		t.Fatalf("webhook Send: %v", err)
	}
	hc := <-hookGot
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	_, _ = mac.Write(hc.body)
	wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if hc.sig != wantSig {
		t.Errorf("webhook signature = %q, want %q", hc.sig, wantSig)
	}
	var decoded Alert
	if err := json.Unmarshal(hc.body, &decoded); err != nil || decoded.Code != "backup_failed" {
		t.Errorf("webhook body = %q, err = %v", hc.body, err)
	}
}

func TestSMTPChannelSecurityTLSDowngradeBareCRAndDelivery(t *testing.T) {
	t.Parallel()

	// Bad addresses, SSRF host, and NUL in credentials rejected.
	for _, bad := range []SMTPConfig{
		{Host: "mail.example.com", Port: 587, From: "bad\r\n@x.com", To: []string{"a@b.com"}},
		{Host: "mail.example.com", Port: 587, From: "a@b.com", To: []string{"alice,bob@example.com"}},
		{Host: "169.254.169.254", Port: 25, From: "a@b.com", To: []string{"c@d.com"}},
		{Host: "127.0.0.1", Port: 25, From: "a@b.com", To: []string{"c@d.com"}}, // loopback blocked by default
		{Host: "mail.example.com", Port: 587, Username: "u\x00x", From: "a@b.com", To: []string{"c@d.com"}},
	} {
		if _, err := NewSMTPChannel(bad); err == nil {
			t.Errorf("expected SMTPConfig %+v to be rejected", bad)
		}
	}

	// Start a plaintext fake SMTP server (no STARTTLS advertised).
	startFakeSMTP := func(t *testing.T) (int, <-chan string) {
		t.Helper()
		var lc net.ListenConfig
		ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		received := make(chan string, 1)
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer func() { _ = c.Close() }()
					rw := bufio.NewReadWriter(bufio.NewReader(c), bufio.NewWriter(c))
					writeLine := func(s string) { _, _ = rw.WriteString(s + "\r\n"); _ = rw.Flush() }
					writeLine("220 fake.local ESMTP")
					var dataBuf strings.Builder
					inData := false
					for {
						line, err := rw.ReadString('\n')
						if err != nil {
							return
						}
						if inData {
							if strings.TrimRight(line, "\r\n") == "." {
								inData = false
								writeLine("250 OK")
								continue
							}
							dataBuf.WriteString(line)
							continue
						}
						upper := strings.ToUpper(strings.TrimSpace(line))
						switch {
						case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
							writeLine("250-fake.local")
							writeLine("250 OK")
						case strings.HasPrefix(upper, "MAIL FROM:"), strings.HasPrefix(upper, "RCPT TO:"):
							writeLine("250 OK")
						case upper == "DATA":
							inData = true
							writeLine("354 End data with <CR><LF>.<CR><LF>")
						case upper == "QUIT":
							writeLine("221 Bye")
							select {
							case received <- dataBuf.String():
							default:
							}
							return
						default:
							writeLine("250 OK")
						}
					}
				}(conn)
			}
		}()
		return ln.Addr().(*net.TCPAddr).Port, received
	}

	port, received := startFakeSMTP(t)

	// Default config MUST refuse plaintext downgrade when server lacks STARTTLS.
	strictCh, err := NewSMTPChannel(SMTPConfig{
		Host:          "127.0.0.1",
		Port:          port,
		From:          "acasa@home.example",
		To:            []string{"ana@home.example"},
		AllowLoopback: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := strictCh.Send(t.Context(), Alert{Severity: SeverityInfo, Code: "c", DataImpactCode: "d", NextStepCode: "n", Title: "t", Body: "b"}); err == nil {
		t.Fatal("expected SMTP channel to fail closed without STARTTLS by default")
	}

	// With AllowInsecurePlaintext + AllowLoopback, verify CRLF injection & bare-CR smuggling are neutralized.
	ch, err := NewSMTPChannel(SMTPConfig{
		Host:                   "127.0.0.1",
		Port:                   port,
		From:                   "acasa@home.example",
		To:                     []string{"ana@home.example"},
		AllowLoopback:          true,
		AllowInsecurePlaintext: true,
	})
	if err != nil {
		t.Fatalf("NewSMTPChannel: %v", err)
	}
	err = ch.Send(t.Context(), Alert{
		Severity:       SeverityCritical,
		Code:           "smart_failing",
		DataImpactCode: "disk_may_fail",
		NextStepCode:   "replace_disk",
		Title:          "Avertisment disc\r\nBcc: attacker@evil.example",
		Body:           "Line 1\r.\r\nMAIL FROM:<smuggled@evil.example>\r\nReplace /dev/sdb soon.",
	})
	if err != nil {
		t.Fatalf("SMTP Send: %v", err)
	}
	msg := <-received
	if strings.Contains(msg, "\r\nBcc:") || !strings.Contains(msg, "Replace /dev/sdb soon.") || !strings.Contains(msg, "Date: ") || !strings.Contains(msg, "Message-ID: ") {
		t.Errorf("unexpected SMTP payload:\n%s", msg)
	}
	// Bare CR before dot must have been converted to CRLF and dot-stuffed by net/smtp.
	if strings.Contains(msg, "Line 1\r.") {
		t.Errorf("bare CR smuggling sequence survived in SMTP payload:\n%q", msg)
	}
}

type fakeChannel struct {
	name string
	fn   func(context.Context, Alert) error
}

func (f *fakeChannel) Name() string                            { return f.name }
func (f *fakeChannel) Send(ctx context.Context, a Alert) error { return f.fn(ctx, a) }
