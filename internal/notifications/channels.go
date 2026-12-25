package notifications

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	maxRecipients   = 50
	maxTopicLength  = 64
	maxChannelName  = 120
	maxCodeLength   = 120
	maxParamEntries = 32
	maxParamValue   = 512
	maxResponseRead = 4096
)

func sanitizeHeader(s string) string {
	return strings.NewReplacer("\r", "", "\n", "", "\x00", "").Replace(strings.TrimSpace(s))
}

func hasControlChars(s string) bool {
	return strings.ContainsAny(s, "\r\n\x00")
}

func validateURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, ErrInvalidChannel
	}
	if u.User != nil {
		// Credentials must live in the secret field, never in URLs returned by the API.
		return nil, ErrInvalidChannel
	}
	return u, nil
}

func isValidTopic(topic string) bool {
	if topic == "" || len(topic) > maxTopicLength {
		return false
	}
	for _, r := range topic {
		isAlphaNum := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if !isAlphaNum && r != '_' && r != '-' && r != '.' {
			return false
		}
	}
	return topic != "." && topic != ".."
}

func normalizeAndValidateConfig(kind Kind, cfg *ChannelConfig) error {
	switch kind {
	case KindEmail:
		if cfg.Email == nil || cfg.Ntfy != nil || cfg.Webhook != nil {
			return ErrInvalidChannel
		}
		return validateEmailConfig(cfg.Email)
	case KindNtfy:
		if cfg.Ntfy == nil || cfg.Email != nil || cfg.Webhook != nil {
			return ErrInvalidChannel
		}
		return validateNtfyConfig(cfg.Ntfy)
	case KindWebhook:
		if cfg.Webhook == nil || cfg.Email != nil || cfg.Ntfy != nil {
			return ErrInvalidChannel
		}
		return validateWebhookConfig(cfg.Webhook)
	default:
		return ErrInvalidChannel
	}
}

func validateEmailConfig(c *EmailConfig) error {
	c.Host = strings.TrimSpace(c.Host)
	c.Username = strings.TrimSpace(c.Username)
	c.From = strings.TrimSpace(c.From)
	if c.Host == "" || hasControlChars(c.Host) || hasControlChars(c.Username) {
		return ErrInvalidChannel
	}
	if c.Port < 1 || c.Port > 65535 {
		return ErrInvalidChannel
	}
	if c.TLSMode == "" {
		if c.Port == 465 {
			c.TLSMode = TLSModeTLS
		} else {
			c.TLSMode = TLSModeStartTLS
		}
	}
	if !c.TLSMode.Valid() {
		return ErrInvalidChannel
	}
	if c.From == "" || hasControlChars(c.From) {
		return ErrInvalidChannel
	}
	if _, err := mail.ParseAddress(c.From); err != nil {
		return ErrInvalidChannel
	}
	if len(c.To) == 0 || len(c.To) > maxRecipients {
		return ErrInvalidChannel
	}
	seen := make(map[string]struct{}, len(c.To))
	cleaned := make([]string, 0, len(c.To))
	for _, raw := range c.To {
		addr := strings.TrimSpace(raw)
		if addr == "" || hasControlChars(addr) {
			return ErrInvalidChannel
		}
		parsed, err := mail.ParseAddress(addr)
		if err != nil {
			return ErrInvalidChannel
		}
		key := strings.ToLower(parsed.Address)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		cleaned = append(cleaned, addr)
	}
	c.To = cleaned
	return nil
}

func validateNtfyConfig(c *NtfyConfig) error {
	c.Server = strings.TrimRight(strings.TrimSpace(c.Server), "/")
	c.Topic = strings.TrimSpace(c.Topic)
	if _, err := validateURL(c.Server); err != nil {
		return err
	}
	if !isValidTopic(c.Topic) {
		return ErrInvalidChannel
	}
	return nil
}

func validateWebhookConfig(c *WebhookConfig) error {
	c.URL = strings.TrimSpace(c.URL)
	_, err := validateURL(c.URL)
	return err
}

func defaultHTTPClient() *http.Client {
	return &http.Client{
		Timeout: defaultSendTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func buildChannel(kind Kind, cfg ChannelConfig, secret string, client *http.Client) (Channel, error) {
	if client == nil {
		client = defaultHTTPClient()
	}
	switch kind {
	case KindEmail:
		if cfg.Email == nil {
			return nil, ErrInvalidChannel
		}
		return &emailChannel{cfg: *cfg.Email, password: secret}, nil
	case KindNtfy:
		if cfg.Ntfy == nil {
			return nil, ErrInvalidChannel
		}
		return &ntfyChannel{cfg: *cfg.Ntfy, token: secret, client: client}, nil
	case KindWebhook:
		if cfg.Webhook == nil {
			return nil, ErrInvalidChannel
		}
		return &webhookChannel{cfg: *cfg.Webhook, secret: secret, client: client}, nil
	default:
		return nil, ErrInvalidChannel
	}
}

// formatAlertText returns a structured fallback subject and body using the alert
// code and sorted parameters. Localized sentences from acasa-translations are
// not generated for Go yet (docs/architecture/i18n.md).
func formatAlertText(alert Alert) (subject, body string) {
	subject = sanitizeHeader(fmt.Sprintf("acasa alert (%s): %s", alert.Severity, alert.Code))
	var b strings.Builder
	fmt.Fprintf(&b, "severity: %s\n", sanitizeHeader(string(alert.Severity)))
	fmt.Fprintf(&b, "code: %s\n", sanitizeHeader(alert.Code))
	fmt.Fprintf(&b, "time: %s\n", alert.CreatedAt.UTC().Format(time.RFC3339))
	if len(alert.Params) > 0 {
		keys := make([]string, 0, len(alert.Params))
		for k := range alert.Params {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "%s: %s\n", sanitizeHeader(k), sanitizeHeader(alert.Params[k]))
		}
	}
	return subject, b.String()
}

type emailChannel struct {
	cfg      EmailConfig
	password string
}

func (e *emailChannel) Send(ctx context.Context, alert Alert) error {
	addr := net.JoinHostPort(e.cfg.Host, strconv.Itoa(e.cfg.Port))
	var dialer net.Dialer
	tlsCfg := &tls.Config{
		ServerName: e.cfg.Host,
		MinVersion: tls.VersionTLS12,
	}

	var conn net.Conn
	var err error
	if e.cfg.TLSMode == TLSModeTLS {
		td := tls.Dialer{NetDialer: &dialer, Config: tlsCfg}
		conn, err = td.DialContext(ctx, "tcp", addr)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return classifyNetError(err, "tls_failed")
		}
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return classifyNetError(err, "connection_failed")
		}
	}
	defer func() { _ = conn.Close() }()

	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer stopCancel()

	client, err := smtp.NewClient(conn, e.cfg.Host)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return classifySMTPError(err)
	}
	defer func() { _ = client.Close() }()

	encrypted := e.cfg.TLSMode == TLSModeTLS
	if e.cfg.TLSMode == TLSModeStartTLS {
		ok, _ := client.Extension("STARTTLS")
		if !ok {
			return &Error{Code: "tls_failed"}
		}
		if err := client.StartTLS(tlsCfg); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return &Error{Code: "tls_failed"}
		}
		encrypted = true
	}

	if e.cfg.Username != "" {
		if !encrypted && e.cfg.TLSMode != TLSModeNone {
			return &Error{Code: "tls_failed"}
		}
		auth := smtp.PlainAuth("", e.cfg.Username, e.password, e.cfg.Host)
		if err := client.Auth(auth); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if e.cfg.TLSMode == TLSModeNone && strings.Contains(err.Error(), "unencrypted") {
				return &Error{Code: "tls_failed"}
			}
			return &Error{Code: "auth_failed"}
		}
	}

	fromAddr, err := mail.ParseAddress(e.cfg.From)
	if err != nil {
		return ErrInvalidChannel
	}
	if err := client.Mail(fromAddr.Address); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return classifySMTPError(err)
	}
	toHeaders := make([]string, 0, len(e.cfg.To))
	for _, raw := range e.cfg.To {
		toAddr, parseErr := mail.ParseAddress(raw)
		if parseErr != nil {
			return ErrInvalidChannel
		}
		if err := client.Rcpt(toAddr.Address); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return classifySMTPError(err)
		}
		toHeaders = append(toHeaders, sanitizeHeader(raw))
	}

	wc, err := client.Data()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return classifySMTPError(err)
	}
	subject, body := formatAlertText(alert)
	msgDomain := sanitizeHeader(e.cfg.Host)
	if net.ParseIP(msgDomain) != nil {
		msgDomain = "acasa.local"
	}
	msgID := "<" + rand.Text() + "@" + msgDomain + ">"
	var msg strings.Builder
	fmt.Fprintf(&msg, "From: %s\r\n", sanitizeHeader(e.cfg.From))
	fmt.Fprintf(&msg, "To: %s\r\n", strings.Join(toHeaders, ", "))
	fmt.Fprintf(&msg, "Subject: %s\r\n", subject)
	fmt.Fprintf(&msg, "Date: %s\r\n", alert.CreatedAt.UTC().Format(time.RFC1123Z))
	fmt.Fprintf(&msg, "Message-ID: %s\r\n", msgID)
	msg.WriteString("MIME-Version: 1.0\r\n")
	msg.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	msg.WriteString("\r\n")
	msg.WriteString(strings.ReplaceAll(body, "\n", "\r\n"))

	if _, err := io.WriteString(wc, msg.String()); err != nil {
		_ = wc.Close()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return classifySMTPError(err)
	}
	if err := wc.Close(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return classifySMTPError(err)
	}
	_ = client.Quit()
	return nil
}

type ntfyChannel struct {
	cfg    NtfyConfig
	token  string
	client *http.Client
}

func (n *ntfyChannel) Send(ctx context.Context, alert Alert) error {
	base, err := validateURL(n.cfg.Server)
	if err != nil {
		return err
	}
	if !isValidTopic(n.cfg.Topic) {
		return ErrInvalidChannel
	}
	target := base.JoinPath(url.PathEscape(n.cfg.Topic)).String()
	subject, body := formatAlertText(alert)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(body))
	if err != nil {
		return ErrInvalidChannel
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	req.Header.Set("Title", subject)
	req.Header.Set("Priority", ntfyPriority(alert.Severity))
	req.Header.Set("Tags", ntfyTags(alert.Severity))
	req.Header.Set("User-Agent", "acasa")
	if n.token != "" {
		req.Header.Set("Authorization", "Bearer "+sanitizeHeader(n.token))
	}
	return doHTTPPost(n.client, req)
}

func ntfyPriority(s Severity) string {
	switch s {
	case SeverityCritical:
		return "5"
	case SeverityWarning:
		return "4"
	default:
		return "3"
	}
}

func ntfyTags(s Severity) string {
	switch s {
	case SeverityCritical:
		return "rotating_light"
	case SeverityWarning:
		return "warning"
	default:
		return "information_source"
	}
}

type webhookPayload struct {
	ID        string            `json:"id"`
	Severity  Severity          `json:"severity"`
	Code      string            `json:"code"`
	Params    map[string]string `json:"params"`
	CreatedAt string            `json:"created_at"`
}

type webhookChannel struct {
	cfg    WebhookConfig
	secret string
	client *http.Client
}

func (w *webhookChannel) Send(ctx context.Context, alert Alert) error {
	if _, err := validateURL(w.cfg.URL); err != nil {
		return err
	}
	params := alert.Params
	if params == nil {
		params = map[string]string{}
	}
	body, err := json.Marshal(webhookPayload{
		ID:        alert.ID,
		Severity:  alert.Severity,
		Code:      alert.Code,
		Params:    params,
		CreatedAt: alert.CreatedAt.UTC().Format("2006-01-02T15:04:05.000Z"),
	})
	if err != nil {
		return &Error{Code: "send_failed"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.cfg.URL, bytes.NewReader(body))
	if err != nil {
		return ErrInvalidChannel
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "acasa")
	if w.secret != "" {
		mac := hmac.New(sha256.New, []byte(w.secret))
		mac.Write(body)
		req.Header.Set("X-Acasa-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	return doHTTPPost(w.client, req)
}

func doHTTPPost(client *http.Client, req *http.Request) error {
	resp, err := client.Do(req) //nolint:gosec // URL is explicitly configured by an admin and validated
	if err != nil {
		if req.Context().Err() != nil {
			return req.Context().Err()
		}
		return classifyNetError(err, "connection_failed")
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseRead))
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return &Error{Code: "http_error"}
	}
	return nil
}

func classifyNetError(err error, fallback string) error {
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{Code: "timeout"}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return &Error{Code: "timeout"}
	}
	return &Error{Code: fallback}
}

func classifySMTPError(err error) error {
	var tpErr *textproto.Error
	if errors.As(err, &tpErr) {
		if tpErr.Code == 535 || tpErr.Code == 534 || tpErr.Code == 530 {
			return &Error{Code: "auth_failed"}
		}
		return &Error{Code: "smtp_failed"}
	}
	return classifyNetError(err, "smtp_failed")
}

func errorCode(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var known *Error
	if errors.As(err, &known) && known.Code != "" {
		return known.Code
	}
	return "send_failed"
}
