// Package notifications stores alerts in the inbox and delivers them through
// configured channels (email, ntfy, webhook) with zero relay.
package notifications

import (
	"context"
	"net/url"
	"time"
)

// Severity describes how urgent an alert is.
type Severity string

// Alert severities in increasing urgency.
const (
	SeverityInfo     Severity = "info"
	SeverityWarning  Severity = "warning"
	SeverityCritical Severity = "critical"
)

// Valid reports whether s is a known severity.
func (s Severity) Valid() bool {
	return s == SeverityInfo || s == SeverityWarning || s == SeverityCritical
}

func (s Severity) rank() int {
	switch s {
	case SeverityInfo:
		return 1
	case SeverityWarning:
		return 2
	case SeverityCritical:
		return 3
	default:
		return 0
	}
}

// AtLeast reports whether s is at least as urgent as min.
func (s Severity) AtLeast(minSev Severity) bool {
	return s.rank() > 0 && minSev.rank() > 0 && s.rank() >= minSev.rank()
}

// Kind identifies a built-in notification channel type.
type Kind string

// Supported built-in channel kinds.
const (
	KindEmail   Kind = "email"
	KindNtfy    Kind = "ntfy"
	KindWebhook Kind = "webhook"
)

// Valid reports whether k is a supported channel kind.
func (k Kind) Valid() bool {
	return k == KindEmail || k == KindNtfy || k == KindWebhook
}

// TLSMode controls transport encryption for SMTP connections.
type TLSMode string

// Supported SMTP TLS modes.
const (
	TLSModeStartTLS TLSMode = "starttls"
	TLSModeTLS      TLSMode = "tls"
	TLSModeNone     TLSMode = "none"
)

// Valid reports whether m is a supported SMTP TLS mode.
func (m TLSMode) Valid() bool {
	return m == TLSModeStartTLS || m == TLSModeTLS || m == TLSModeNone
}

// Channel delivers an alert to an external destination.
// It stays an internal interface until real channels prove its shape.
type Channel interface {
	Send(ctx context.Context, alert Alert) error
}

// Alert is one entry in the user's or server's alert inbox.
type Alert struct {
	ID        string
	AccountID string // empty means system/admin-only
	Severity  Severity
	Code      string
	Params    map[string]string // values for translation; never secrets
	ReadAt    time.Time         // zero while unread
	CreatedAt time.Time
}

// Delivery records the outcome of sending an alert to one channel.
type Delivery struct {
	AlertID     string
	ChannelID   string
	State       string // "sent" or "failed"
	ErrorCode   string
	AttemptedAt time.Time
	NextAt      time.Time // zero when nothing more is tried
}

// EmailConfig holds non-secret SMTP settings. The password is stored separately.
type EmailConfig struct {
	Host     string   `json:"host"`
	Port     int      `json:"port"`
	TLSMode  TLSMode  `json:"tls_mode"`
	Username string   `json:"username,omitempty"`
	From     string   `json:"from"`
	To       []string `json:"to"`
}

// NtfyConfig holds non-secret ntfy settings. The bearer token is stored separately.
type NtfyConfig struct {
	Server string `json:"server"`
	Topic  string `json:"topic"`
}

// WebhookConfig holds the address of a webhook, which is often a secret by itself,
// so the API shows only its Host. The HMAC signing secret is stored separately.
type WebhookConfig struct {
	URL string `json:"url"`
}

// Host is the part of the address that everybody may see, such as https://chat.example.
func (c WebhookConfig) Host() string {
	u, err := url.Parse(c.URL)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// ChannelConfig holds non-secret configuration for one channel.
type ChannelConfig struct {
	Language string         `json:"language,omitempty"`
	Email    *EmailConfig   `json:"email,omitempty"`
	Ntfy     *NtfyConfig    `json:"ntfy,omitempty"`
	Webhook  *WebhookConfig `json:"webhook,omitempty"`
}

// AlertRefresh tells live readers to reload the inbox (e.g. after mark-all-read or delete).
type AlertRefresh struct{}

// ChannelRecord is the persisted metadata for a channel, without its secret.
type ChannelRecord struct {
	ID            string
	Kind          Kind
	Name          string
	Enabled       bool
	MinSeverity   Severity
	Config        ChannelConfig
	HasSecret     bool
	LastErrorCode string
	LastSentAt    time.Time // zero if never sent
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// ChannelInput specifies fields to create or update a channel.
// On update, Secret is only changed when SetSecret is true.
type ChannelInput struct {
	Kind        Kind
	Name        string
	Enabled     bool
	MinSeverity Severity
	Config      ChannelConfig
	Secret      string
	SetSecret   bool
}

// Error is a stable error code that clients translate into the user's language.
type Error struct {
	Code string
}

func (e *Error) Error() string { return e.Code }

// Sentinel errors returned by Service.
var (
	ErrInvalidChannel  = &Error{Code: "invalid_notification_channel"}
	ErrChannelNotFound = &Error{Code: "notification_channel_not_found"}
	ErrAlertNotFound   = &Error{Code: "alert_not_found"}
	ErrInvalidAlert    = &Error{Code: "invalid_alert"}
	ErrDeliveryFailed  = &Error{Code: "notification_send_failed"}
)
