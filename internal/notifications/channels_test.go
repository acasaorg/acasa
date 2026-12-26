package notifications

import (
	"bufio"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestWebhookChannelSignsPayloadAndRejectsRedirects(t *testing.T) {
	secret := rand.Text()
	var gotBody []byte
	var gotSig string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/target", http.StatusFound)
			return
		}
		if r.URL.Path == "/fail" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		gotSig = r.Header.Get("X-Acasa-Signature-256")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	alert := Alert{
		ID:        "alert-1",
		Severity:  SeverityCritical,
		Code:      "backup_failed",
		Params:    map[string]string{"repo": "nas"},
		CreatedAt: time.Date(2026, 12, 25, 1, 2, 3, 456000000, time.UTC),
	}

	ch := &webhookChannel{cfg: WebhookConfig{URL: srv.URL + "/hook"}, secret: secret, client: defaultHTTPClient()}
	if err := ch.Send(t.Context(), alert); err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(gotBody)
	wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if gotSig != wantSig {
		t.Fatalf("signature = %q, want %q", gotSig, wantSig)
	}
	var payload webhookPayload
	if err := json.Unmarshal(gotBody, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.ID != alert.ID || payload.Code != alert.Code || payload.Params["repo"] != "nas" {
		t.Fatalf("unexpected payload: %+v", payload)
	}

	// Non-2xx and redirects must fail with http_error without following redirect.
	for _, path := range []string{"/fail", "/redirect"} {
		bad := &webhookChannel{cfg: WebhookConfig{URL: srv.URL + path}, secret: secret, client: defaultHTTPClient()}
		var ne *Error
		if err := bad.Send(t.Context(), alert); !errors.As(err, &ne) || ne.Code != "http_error" {
			t.Fatalf("%s: got %v, want http_error", path, err)
		}
	}
}

func TestNtfyChannelHeadersAndAuth(t *testing.T) {
	token := rand.Text()
	var gotPath, gotAuth, gotTitle, gotPriority, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotTitle = r.Header.Get("Title")
		gotPriority = r.Header.Get("Priority")
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ch := &ntfyChannel{
		cfg:    NtfyConfig{Server: srv.URL, Topic: "acasa-home"},
		token:  token,
		client: defaultHTTPClient(),
	}
	err := ch.Send(t.Context(), Alert{
		ID:        "a1",
		Severity:  SeverityWarning,
		Code:      "disk_unhealthy",
		Params:    map[string]string{"disk": "nvme0n1\r\nInjected: bad"},
		CreatedAt: time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/acasa-home" || gotAuth != "Bearer "+token || gotPriority != "4" {
		t.Fatalf("path=%q auth=%q priority=%q", gotPath, gotAuth, gotPriority)
	}
	if !strings.Contains(gotTitle, "disk_unhealthy") || strings.ContainsAny(gotTitle, "\r\n") {
		t.Fatalf("bad title: %q", gotTitle)
	}
	if strings.Contains(gotBody, "\r\nInjected:") {
		t.Fatalf("body kept raw CRLF injection: %q", gotBody)
	}
}

func startFakeSMTP(t *testing.T) (host string, port int, received <-chan string) {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	ch := make(chan string, 4)
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				r := bufio.NewReader(c)
				_, _ = io.WriteString(c, "220 fake ESMTP\r\n")
				var data strings.Builder
				inData := false
				for {
					line, readErr := r.ReadString('\n')
					if readErr != nil {
						return
					}
					if inData {
						if line == ".\r\n" {
							inData = false
							ch <- data.String()
							data.Reset()
							_, _ = io.WriteString(c, "250 ok\r\n")
							continue
						}
						data.WriteString(line)
						continue
					}
					upper := strings.ToUpper(strings.TrimSpace(line))
					switch {
					case strings.HasPrefix(upper, "EHLO"):
						_, _ = io.WriteString(c, "250-fake\r\n250 SIZE 1024000\r\n")
					case strings.HasPrefix(upper, "MAIL FROM:"):
						_, _ = io.WriteString(c, "250 ok\r\n")
					case strings.HasPrefix(upper, "RCPT TO:"):
						_, _ = io.WriteString(c, "250 ok\r\n")
					case upper == "DATA":
						inData = true
						_, _ = io.WriteString(c, "354 end with dot\r\n")
					case upper == "QUIT":
						_, _ = io.WriteString(c, "221 bye\r\n")
						return
					default:
						_, _ = io.WriteString(c, "250 ok\r\n")
					}
				}
			}(conn)
		}
	}()

	host, portStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err = strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	return host, port, ch
}

func TestEmailChannelPlainAndStartTLSRequired(t *testing.T) {
	host, port, received := startFakeSMTP(t)

	alert := Alert{
		ID:        "a-mail",
		Severity:  SeverityCritical,
		Code:      "disk_failed\r\nBcc: evil@example.com",
		Params:    map[string]string{"name": "data"},
		CreatedAt: time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC),
	}

	// STARTTLS mode must refuse a server without STARTTLS.
	tlsCh := &emailChannel{cfg: EmailConfig{Host: host, Port: port, TLSMode: TLSModeStartTLS, From: "acasa@example.com", To: []string{"user@example.com"}}}
	var ne *Error
	if err := tlsCh.Send(t.Context(), alert); !errors.As(err, &ne) || ne.Code != "tls_failed" {
		t.Fatalf("expected tls_failed, got %v", err)
	}

	// Explicit none mode succeeds and strips CRLF header injection.
	plainCh := &emailChannel{cfg: EmailConfig{Host: host, Port: port, TLSMode: TLSModeNone, From: "acasa@example.com", To: []string{"user@example.com"}}}
	if err := plainCh.Send(t.Context(), alert); err != nil {
		t.Fatal(err)
	}
	msg := <-received
	if !strings.Contains(msg, "From: acasa@example.com\r\n") || !strings.Contains(msg, "To: user@example.com\r\n") {
		t.Fatalf("unexpected headers:\n%s", msg)
	}
	if strings.Contains(msg, "\r\nBcc:") {
		t.Fatalf("header injection survived:\n%s", msg)
	}
}

func TestConfigValidation(t *testing.T) {
	cases := []struct {
		name string
		kind Kind
		cfg  ChannelConfig
	}{
		{"url with userinfo", KindWebhook, ChannelConfig{Webhook: &WebhookConfig{URL: "https://user:pass@example.com/hook"}}},
		{"ftp scheme", KindWebhook, ChannelConfig{Webhook: &WebhookConfig{URL: "ftp://example.com/hook"}}},
		{"ntfy traversal topic", KindNtfy, ChannelConfig{Ntfy: &NtfyConfig{Server: "https://ntfy.example", Topic: "../admin"}}},
		{"ntfy query topic", KindNtfy, ChannelConfig{Ntfy: &NtfyConfig{Server: "https://ntfy.example", Topic: "a?b=c"}}},
		{"email bad port", KindEmail, ChannelConfig{Email: &EmailConfig{Host: "smtp.example", Port: 70000, From: "a@b.c", To: []string{"d@e.f"}}}},
		{"email bad from", KindEmail, ChannelConfig{Email: &EmailConfig{Host: "smtp.example", Port: 587, From: "not-an-email", To: []string{"d@e.f"}}}},
		{"email no recipients", KindEmail, ChannelConfig{Email: &EmailConfig{Host: "smtp.example", Port: 587, From: "a@b.c"}}},
		{"email bad tls mode", KindEmail, ChannelConfig{Email: &EmailConfig{Host: "smtp.example", Port: 587, TLSMode: "maybe", From: "a@b.c", To: []string{"d@e.f"}}}},
		{"mismatched kind", KindWebhook, ChannelConfig{Ntfy: &NtfyConfig{Server: "https://ntfy.example", Topic: "ok"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.cfg
			if err := normalizeAndValidateConfig(tc.kind, &cfg); !errors.Is(err, ErrInvalidChannel) {
				t.Fatalf("got %v, want ErrInvalidChannel", err)
			}
		})
	}
}
