// Package notifications delivers alerts directly to user-configured channels
// (email/SMTP, ntfy, webhook) with zero relay and keeps every alert in the
// server's own inbox. docs/architecture/notifications.md explains the rules.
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
	"maps"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/netip"
	"net/smtp"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// Severity levels for alerts. Plain strings for forward compatibility.
const (
	SeverityInfo     = "info"
	SeverityWarning  = "warning"
	SeverityCritical = "critical"
)

const (
	defaultDeliveryTimeout = 10 * time.Second
	defaultMaxInboxAlerts  = 500
	maxAlertTitleBytes     = 512
	maxAlertBodyBytes      = 16 << 10
	maxAlertValues         = 32
	maxAlertValueBytes     = 256
)

var (
	prefixThisNetwork = netip.MustParsePrefix("0.0.0.0/8")
	prefixCGNAT       = netip.MustParsePrefix("100.64.0.0/10")
	prefixBroadcast   = netip.MustParsePrefix("255.255.255.255/32")
	prefixNAT64WellKn = netip.MustParsePrefix("64:ff9b::/96")
	prefixNAT64Local  = netip.MustParsePrefix("64:ff9b:1::/48")
)

// Alert describes one event that needs the user's attention. Every alert uses
// structured codes (translated via acasa-translations) saying what happened,
// what it means for the user's data, and what to do next.
type Alert struct {
	ID             string            `json:"id"`
	Severity       string            `json:"severity"`
	Code           string            `json:"code"`
	DataImpactCode string            `json:"data_impact_code"`
	NextStepCode   string            `json:"next_step_code"`
	Values         map[string]string `json:"values,omitempty"`
	Title          string            `json:"title"` // rendered text for external channels
	Body           string            `json:"body"`  // rendered text for external channels
	CreatedAt      time.Time         `json:"created_at"`
	Read           bool              `json:"read"`
}

func (a Alert) clone() Alert {
	a.Values = maps.Clone(a.Values)
	return a
}

// Validate checks that an alert carries all required fields within safe size bounds.
func (a Alert) Validate() error {
	switch a.Severity {
	case SeverityInfo, SeverityWarning, SeverityCritical:
	default:
		return fmt.Errorf("invalid alert severity %q", a.Severity)
	}
	if strings.TrimSpace(a.Code) == "" {
		return errors.New("alert code is required")
	}
	if strings.TrimSpace(a.DataImpactCode) == "" {
		return errors.New("alert data_impact_code is required")
	}
	if strings.TrimSpace(a.NextStepCode) == "" {
		return errors.New("alert next_step_code is required")
	}
	if strings.TrimSpace(a.Title) == "" || strings.TrimSpace(a.Body) == "" {
		return errors.New("alert title and body are required")
	}
	if len(a.Title) > maxAlertTitleBytes {
		return errors.New("alert title exceeds maximum length")
	}
	if len(a.Body) > maxAlertBodyBytes {
		return errors.New("alert body exceeds maximum length")
	}
	if len(a.Values) > maxAlertValues {
		return errors.New("alert has too many values")
	}
	for k, v := range a.Values {
		if len(k) > maxAlertValueBytes || len(v) > maxAlertValueBytes {
			return errors.New("alert value exceeds maximum length")
		}
	}
	return nil
}

// Channel delivers one alert to an external destination directly (zero relay).
type Channel interface {
	Name() string
	Send(ctx context.Context, alert Alert) error
}

// Inbox stores alerts inside acasa so failed external channels never lose them.
type Inbox interface {
	Add(alert Alert) error
	List(limit int) []Alert
	MarkRead(id string) bool
}

// MemoryInbox is a thread-safe bounded in-memory Inbox implementation.
type MemoryInbox struct {
	max    int
	mu     sync.Mutex
	alerts []Alert
}

// NewMemoryInbox creates a MemoryInbox retaining up to maxAlerts newest alerts.
func NewMemoryInbox(maxAlerts int) *MemoryInbox {
	if maxAlerts <= 0 {
		maxAlerts = defaultMaxInboxAlerts
	}
	return &MemoryInbox{max: maxAlerts}
}

// Add appends a cloned alert to the inbox, evicting the oldest entries without
// pinning evicted references in the backing array.
func (m *MemoryInbox) Add(alert Alert) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.alerts = append(m.alerts, alert.clone())
	if overflow := len(m.alerts) - m.max; overflow > 0 {
		copy(m.alerts, m.alerts[overflow:])
		clear(m.alerts[m.max:])
		m.alerts = m.alerts[:m.max]
	}
	return nil
}

// List returns up to limit alerts (or all stored alerts when limit <= 0), newest first.
func (m *MemoryInbox) List(limit int) []Alert {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(m.alerts)
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]Alert, 0, n)
	for i := len(m.alerts) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, m.alerts[i].clone())
	}
	return out
}

// MarkRead marks every alert matching id as read.
func (m *MemoryInbox) MarkRead(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	found := false
	for i := range m.alerts {
		if m.alerts[i].ID == id {
			m.alerts[i].Read = true
			found = true
		}
	}
	return found
}

// DeliveryResult records the outcome of sending an alert to one channel.
type DeliveryResult struct {
	Channel string
	Err     error
}

// Dispatcher saves every alert to the Inbox first and then fans out to all
// configured channels independently.
type Dispatcher struct {
	inbox    Inbox
	channels []Channel
	timeout  time.Duration
	now      func() time.Time

	dedupMu     sync.Mutex
	dedupWindow time.Duration
	lastSent    map[string]time.Time
}

// NewDispatcher creates a Dispatcher with the given inbox and non-nil delivery channels.
func NewDispatcher(inbox Inbox, channels ...Channel) *Dispatcher {
	if inbox == nil {
		inbox = NewMemoryInbox(defaultMaxInboxAlerts)
	}
	filtered := make([]Channel, 0, len(channels))
	for _, ch := range channels {
		if ch != nil {
			filtered = append(filtered, ch)
		}
	}
	return &Dispatcher{
		inbox:    inbox,
		channels: filtered,
		timeout:  defaultDeliveryTimeout,
		now:      time.Now,
		lastSent: map[string]time.Time{},
	}
}

// SetDedupWindow suppresses duplicate alerts with the same Severity+Code within
// window (0 disables deduplication).
func (d *Dispatcher) SetDedupWindow(window time.Duration) {
	d.dedupMu.Lock()
	defer d.dedupMu.Unlock()
	d.dedupWindow = window
}

// Notify validates alert, stores it in the inbox first, and delivers it to
// every channel. A failing channel never prevents inbox storage or other channels.
func (d *Dispatcher) Notify(ctx context.Context, alert Alert) (Alert, []DeliveryResult, error) {
	if err := alert.Validate(); err != nil {
		return Alert{}, nil, err
	}
	alert = alert.clone()
	now := d.now().UTC()
	if d.isDuplicate(alert.Severity+":"+alert.Code, now) {
		return alert, []DeliveryResult{}, nil
	}
	if alert.ID == "" {
		alert.ID = rand.Text()
	}
	if alert.CreatedAt.IsZero() {
		alert.CreatedAt = now
	}
	if err := d.inbox.Add(alert); err != nil {
		return Alert{}, nil, err
	}

	results := make([]DeliveryResult, len(d.channels))
	var wg sync.WaitGroup
	for i, ch := range d.channels {
		chAlert := alert.clone()
		wg.Go(func() {
			sendCtx, cancel := context.WithTimeout(ctx, d.timeout)
			defer cancel()
			results[i] = DeliveryResult{Channel: ch.Name(), Err: ch.Send(sendCtx, chAlert)}
		})
	}
	wg.Wait()
	return alert.clone(), results, nil
}

func (d *Dispatcher) isDuplicate(key string, now time.Time) bool {
	d.dedupMu.Lock()
	defer d.dedupMu.Unlock()
	if d.dedupWindow <= 0 {
		return false
	}
	if prev, ok := d.lastSent[key]; ok && now.Sub(prev) < d.dedupWindow {
		return true
	}
	d.lastSent[key] = now
	// Prune stale dedup keys to keep memory bounded.
	if len(d.lastSent) > 256 {
		for k, ts := range d.lastSent {
			if now.Sub(ts) >= d.dedupWindow {
				delete(d.lastSent, k)
			}
		}
	}
	return false
}

// NtfyConfig configures direct alert delivery to a user's ntfy server.
type NtfyConfig struct {
	ServerURL     string
	Topic         string
	Token         string // optional Bearer token (requires HTTPS unless AllowLoopback)
	AllowLoopback bool   // for self-hosted ntfy on loopback or tests
	AllowPrivate  bool   // explicit opt-in for RFC1918/ULA LAN ntfy servers
	Timeout       time.Duration
}

// NtfyChannel delivers alerts via HTTP POST to an ntfy server.
type NtfyChannel struct {
	endpoint string
	token    string
	client   *http.Client
}

// NewNtfyChannel validates cfg and returns a ready NtfyChannel.
func NewNtfyChannel(cfg NtfyConfig) (*NtfyChannel, error) {
	if strings.TrimSpace(cfg.Topic) == "" || cfg.Topic == "." || cfg.Topic == ".." || strings.ContainsAny(cfg.Topic, "/\\ \r\n\t?#") {
		return nil, errors.New("invalid ntfy topic")
	}
	base, err := validateEndpointURL(cfg.ServerURL, cfg.AllowLoopback, cfg.AllowPrivate)
	if err != nil {
		return nil, fmt.Errorf("ntfy server url: %w", err)
	}
	if base.RawQuery != "" || base.Fragment != "" {
		return nil, errors.New("ntfy server url must not contain query or fragment")
	}
	if cfg.Token != "" && base.Scheme != "https" && !cfg.AllowLoopback {
		return nil, errors.New("ntfy bearer token requires https")
	}
	endpoint := base.JoinPath(url.PathEscape(cfg.Topic)).String()
	return &NtfyChannel{
		endpoint: endpoint,
		token:    cfg.Token,
		client:   newSafeHTTPClient(cfg.AllowLoopback, cfg.AllowPrivate, cfg.Timeout),
	}, nil
}

// Name returns the channel identifier.
func (c *NtfyChannel) Name() string { return "ntfy" }

// Send posts alert directly to the configured ntfy topic.
func (c *NtfyChannel) Send(ctx context.Context, alert Alert) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, strings.NewReader(alert.Body))
	if err != nil {
		return redactURLError("ntfy", err)
	}
	req.Header.Set("Title", encodeHeaderValue(alert.Title))
	req.Header.Set("Priority", ntfyPriority(alert.Severity))
	req.Header.Set("Tags", "house")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return redactURLError("ntfy", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("ntfy returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func ntfyPriority(sev string) string {
	switch sev {
	case SeverityCritical:
		return "urgent"
	case SeverityWarning:
		return "high"
	default:
		return "default"
	}
}

// WebhookConfig configures direct JSON webhook delivery.
type WebhookConfig struct {
	URL           string
	Secret        string // optional HMAC-SHA256 signing secret
	AllowLoopback bool
	AllowPrivate  bool // explicit opt-in for RFC1918/ULA LAN webhooks
	Timeout       time.Duration
}

// WebhookChannel posts JSON alert payloads directly to a user webhook URL.
type WebhookChannel struct {
	endpoint string
	secret   string
	client   *http.Client
}

// NewWebhookChannel validates cfg and returns a WebhookChannel.
func NewWebhookChannel(cfg WebhookConfig) (*WebhookChannel, error) {
	u, err := validateEndpointURL(cfg.URL, cfg.AllowLoopback, cfg.AllowPrivate)
	if err != nil {
		return nil, fmt.Errorf("webhook url: %w", err)
	}
	return &WebhookChannel{
		endpoint: u.String(),
		secret:   cfg.Secret,
		client:   newSafeHTTPClient(cfg.AllowLoopback, cfg.AllowPrivate, cfg.Timeout),
	}, nil
}

// Name returns the channel identifier.
func (c *WebhookChannel) Name() string { return "webhook" }

// Send posts alert as JSON with an optional X-Acasa-Signature-256 HMAC header.
func (c *WebhookChannel) Send(ctx context.Context, alert Alert) error {
	payload, err := json.Marshal(alert)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return redactURLError("webhook", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.secret != "" {
		mac := hmac.New(sha256.New, []byte(c.secret))
		_, _ = mac.Write(payload)
		// Fixed wire-protocol signature header name shared with webhook receivers.
		req.Header.Set("X-Acasa-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return redactURLError("webhook", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// SMTPConfig configures direct email delivery via an SMTP server.
// TLS (ImplicitTLS or STARTTLS) is required by default; set
// AllowInsecurePlaintext only for explicit local/unencrypted testing.
type SMTPConfig struct {
	Host                   string
	Port                   int
	Username               string
	Password               string
	From                   string
	To                     []string
	ImplicitTLS            bool // e.g. port 465
	AllowInsecurePlaintext bool // default false: fail closed if TLS is unavailable
	AllowLoopback          bool // explicit opt-in for local MTA / tests
	AllowPrivate           bool // explicit opt-in for LAN SMTP relay
	TLSConfig              *tls.Config
}

// SMTPChannel sends alerts directly over SMTP without any relay.
type SMTPChannel struct {
	cfg SMTPConfig
}

// NewSMTPChannel validates cfg and returns an SMTPChannel.
func NewSMTPChannel(cfg SMTPConfig) (*SMTPChannel, error) {
	if err := validateHost(cfg.Host, cfg.AllowLoopback, cfg.AllowPrivate); err != nil {
		return nil, fmt.Errorf("smtp host: %w", err)
	}
	if cfg.Port <= 0 || cfg.Port > 65535 {
		return nil, errors.New("smtp port must be between 1 and 65535")
	}
	if strings.ContainsRune(cfg.Username, '\x00') || strings.ContainsRune(cfg.Password, '\x00') {
		return nil, errors.New("smtp credentials must not contain NUL bytes")
	}
	if err := validateEmailAddr(cfg.From); err != nil {
		return nil, fmt.Errorf("smtp from: %w", err)
	}
	if len(cfg.To) == 0 {
		return nil, errors.New("at least one smtp recipient is required")
	}
	for _, rcpt := range cfg.To {
		if err := validateEmailAddr(rcpt); err != nil {
			return nil, fmt.Errorf("smtp recipient: %w", err)
		}
	}
	cfg.To = slices.Clone(cfg.To)
	if cfg.TLSConfig != nil {
		tlsCopy := cfg.TLSConfig.Clone()
		if tlsCopy.ServerName == "" {
			tlsCopy.ServerName = cfg.Host
		}
		if tlsCopy.MinVersion < tls.VersionTLS12 {
			tlsCopy.MinVersion = tls.VersionTLS12
		}
		cfg.TLSConfig = tlsCopy
	}
	return &SMTPChannel{cfg: cfg}, nil
}

// Name returns the channel identifier.
func (c *SMTPChannel) Name() string { return "email" }

// Send delivers alert via SMTP with CRLF-safe headers, SSRF checks, TLS by
// default, and context-cancellation enforcement.
func (c *SMTPChannel) Send(ctx context.Context, alert Alert) error {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultDeliveryTimeout)
		defer cancel()
	}

	addr := net.JoinHostPort(c.cfg.Host, fmt.Sprintf("%d", c.cfg.Port))
	rawConn, err := safeDialContext(ctx, "tcp", addr, c.cfg.AllowLoopback, c.cfg.AllowPrivate)
	if err != nil {
		return err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = rawConn.SetDeadline(dl)
	}
	stopCancel := context.AfterFunc(ctx, func() {
		_ = rawConn.SetDeadline(time.Now())
	})
	defer stopCancel()

	tlsCfg := c.cfg.TLSConfig
	if tlsCfg == nil {
		tlsCfg = &tls.Config{ServerName: c.cfg.Host, MinVersion: tls.VersionTLS12}
	} else {
		tlsCfg = tlsCfg.Clone()
	}

	conn := rawConn
	tlsActive := false
	if c.cfg.ImplicitTLS {
		tlsConn := tls.Client(rawConn, tlsCfg)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = rawConn.Close()
			return err
		}
		conn = tlsConn
		tlsActive = true
	}

	client, err := smtp.NewClient(conn, c.cfg.Host)
	if err != nil {
		_ = conn.Close()
		return err
	}
	defer func() { _ = client.Close() }()

	if !c.cfg.ImplicitTLS {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(tlsCfg); err != nil {
				return err
			}
			tlsActive = true
		} else if !c.cfg.AllowInsecurePlaintext {
			return errors.New("smtp server does not support STARTTLS")
		}
	}

	if c.cfg.Username != "" {
		if !tlsActive && !c.cfg.AllowInsecurePlaintext {
			return errors.New("refusing smtp authentication without TLS")
		}
		auth := smtp.PlainAuth("", c.cfg.Username, c.cfg.Password, c.cfg.Host)
		if err := client.Auth(auth); err != nil {
			return err
		}
	}

	if err := client.Mail(c.cfg.From); err != nil {
		return err
	}
	for _, rcpt := range c.cfg.To {
		if err := client.Rcpt(rcpt); err != nil {
			return err
		}
	}
	wc, err := client.Data()
	if err != nil {
		return err
	}
	msg := formatEmail(c.cfg.From, c.cfg.To, alert)
	if _, err := wc.Write([]byte(msg)); err != nil {
		_ = wc.Close()
		return err
	}
	if err := wc.Close(); err != nil {
		return err
	}
	return client.Quit()
}

func formatEmail(from string, to []string, alert Alert) string {
	_, domain, _ := strings.Cut(from, "@")
	if domain == "" {
		domain = "localhost"
	}
	ts := alert.CreatedAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\n", from)
	fmt.Fprintf(&b, "To: %s\r\n", strings.Join(to, ", "))
	fmt.Fprintf(&b, "Date: %s\r\n", ts.UTC().Format(time.RFC1123Z))
	fmt.Fprintf(&b, "Message-ID: <%s@%s>\r\n", rand.Text(), domain)
	fmt.Fprintf(&b, "Subject: %s\r\n", encodeHeaderValue(alert.Title))
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	b.WriteString("\r\n")
	// Normalize CRLF and bare CR before converting to CRLF to prevent SMTP smuggling.
	body := strings.ReplaceAll(alert.Body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\r", "\n")
	body = strings.ReplaceAll(body, "\n", "\r\n")
	b.WriteString(body)
	b.WriteString("\r\n")
	return b.String()
}

func validateEmailAddr(addr string) error {
	if addr == "" || strings.ContainsAny(addr, " ,;\"\\()<>\r\n\t") {
		return fmt.Errorf("invalid email address %q", addr)
	}
	for _, r := range addr {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("invalid email address %q", addr)
		}
	}
	parsed, err := mail.ParseAddress(addr)
	if err != nil || parsed.Name != "" || parsed.Address != addr {
		return fmt.Errorf("invalid email address %q", addr)
	}
	local, domain, ok := strings.Cut(addr, "@")
	if !ok || local == "" || domain == "" || !strings.Contains(domain, ".") {
		return fmt.Errorf("invalid email address %q", addr)
	}
	for label := range strings.SplitSeq(domain, ".") {
		if label == "" || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return fmt.Errorf("invalid email domain %q", domain)
		}
	}
	return nil
}

func sanitizeHeaderValue(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\r' || r == '\n' || r == '\t':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f:
			// Strip ASCII control characters.
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func encodeHeaderValue(s string) string {
	clean := sanitizeHeaderValue(s)
	return mime.QEncoding.Encode("utf-8", clean)
}

func redactURLError(channel string, err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s delivery failed: %w", channel, ue.Err)
	}
	return fmt.Errorf("%s delivery failed: %w", channel, err)
}

func isLocalhostName(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	return h == "localhost" || strings.HasSuffix(h, ".localhost")
}

func validateHost(host string, allowLoopback, allowPrivate bool) error {
	host = strings.TrimSpace(host)
	if host == "" {
		return errors.New("host is required")
	}
	for _, r := range host {
		if r <= 0x20 || r == 0x7f {
			return errors.New("host contains whitespace or control characters")
		}
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return checkTargetAddr(addr, allowLoopback, allowPrivate)
	}
	if strings.Contains(host, ":") {
		return errors.New("host must not include port")
	}
	if !allowLoopback && isLocalhostName(host) {
		return errors.New("loopback target is not allowed")
	}
	return nil
}

func validateEndpointURL(raw string, allowLoopback, allowPrivate bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return nil, errors.New("must be a valid http or https URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	if u.User != nil {
		return nil, errors.New("URL must not embed credentials")
	}
	if u.Port() == "0" {
		return nil, errors.New("invalid port 0")
	}
	if err := validateHost(u.Hostname(), allowLoopback, allowPrivate); err != nil {
		return nil, err
	}
	return u, nil
}

func checkTargetAddr(addr netip.Addr, allowLoopback, allowPrivate bool) error {
	addr = addr.Unmap()
	if addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsUnspecified() ||
		addr.IsMulticast() ||
		prefixThisNetwork.Contains(addr) ||
		prefixCGNAT.Contains(addr) ||
		prefixBroadcast.Contains(addr) ||
		prefixNAT64WellKn.Contains(addr) ||
		prefixNAT64Local.Contains(addr) {
		return fmt.Errorf("target address %s is blocked", addr)
	}
	if !allowLoopback && addr.IsLoopback() {
		return fmt.Errorf("loopback target %s is blocked", addr)
	}
	if !allowPrivate && addr.IsPrivate() {
		return fmt.Errorf("private network target %s is blocked", addr)
	}
	return nil
}

func safeDialContext(ctx context.Context, network, addr string, allowLoopback, allowPrivate bool) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no addresses resolved for %s", host)
	}
	// Fail closed if ANY resolved IP violates the SSRF policy.
	unmapped := make([]netip.Addr, 0, len(ips))
	for _, ip := range ips {
		if err := checkTargetAddr(ip, allowLoopback, allowPrivate); err != nil {
			return nil, err
		}
		unmapped = append(unmapped, ip.Unmap())
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	var lastErr error
	for _, ip := range unmapped {
		conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
	}
	return nil, lastErr
}

func newSafeHTTPClient(allowLoopback, allowPrivate bool, timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = defaultDeliveryTimeout
	}
	tr := &http.Transport{
		DisableKeepAlives:     true,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: timeout,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return safeDialContext(ctx, network, addr, allowLoopback, allowPrivate)
		},
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
